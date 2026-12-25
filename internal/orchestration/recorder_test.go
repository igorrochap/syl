package orchestration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	gitadapter "github.com/igorrochap/syl/internal/adapters/git"
	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/harness"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/sylhome"
	"github.com/igorrochap/syl/internal/tracker"
	"github.com/igorrochap/syl/internal/usage"
	"github.com/igorrochap/syl/internal/verdict"
)

const (
	metadataArtifact            = runrecord.MetadataFile
	implementFeedArtifact       = runrecord.ImplementFeed
	implementTranscriptArtifact = runrecord.ImplementTranscript
	implementHandoffArtifact    = runrecord.ImplementHandoff
	reviewDiffArtifact          = runrecord.ReviewDiff
	reviewFeedArtifact          = runrecord.ReviewFeed
	reviewTranscriptArtifact    = runrecord.ReviewTranscript
	verdictArtifact             = runrecord.VerdictFile
	summaryArtifact             = runrecord.SummaryFile
	sessionsArtifact            = runrecord.SessionsFile
)

type sessionKey struct {
	iteration int
	role      string
	sessionID string
}

func artifactFilename(kind runrecord.ArtifactKind, iteration int) string {
	return runrecord.ArtifactName(kind, iteration)
}

func recordSessions(sessions *[]string, keys map[sessionKey]struct{}, iteration int, role string, sessionIDs []string) {
	for _, recordedID := range sessionIDs {
		sessionID, ok := normalizeSessionID(recordedID)
		if !ok {
			continue
		}
		key := sessionKey{iteration: iteration, role: role, sessionID: sessionID}
		if _, exists := keys[key]; exists {
			continue
		}
		keys[key] = struct{}{}
		*sessions = append(*sessions, fmt.Sprintf("iteration %d %s: %s", iteration, role, sessionID))
	}
}

func writeArtifact(path, contents string) error {
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		return fmt.Errorf("write run artifact %s: %w", path, err)
	}
	return nil
}

type memoryRunRecorder struct {
	dir         string
	files       map[string]string
	states      []runrecord.State
	activities  []runrecord.ActivityEvent
	usage       []usage.Entry
	sessions    []string
	sessionKeys map[sessionKey]struct{}
}

var _ RunRecorder = (*memoryRunRecorder)(nil)

type activityLogRunRecorder struct {
	*memoryRunRecorder
	writer *runrecord.Writer
}

var _ RunRecorder = (*activityLogRunRecorder)(nil)

func (r *activityLogRunRecorder) RecordActivityStart(start runrecord.ActivitySpanStart) error {
	if err := r.writer.AppendActivityStart(start); err != nil {
		return err
	}
	return r.memoryRunRecorder.RecordActivityStart(start)
}

func (r *activityLogRunRecorder) RecordActivityEnd(end runrecord.ActivitySpanEnd) error {
	if err := r.writer.AppendActivityEnd(end); err != nil {
		return err
	}
	return r.memoryRunRecorder.RecordActivityEnd(end)
}

func (r *activityLogRunRecorder) AppendSpanTranscript(spanID string, contents []byte) error {
	if err := r.writer.AppendSpanTranscript(spanID, contents); err != nil {
		return err
	}
	return r.memoryRunRecorder.AppendSpanTranscript(spanID, contents)
}

func openDiskRecorder(originRoot string, spec RunSpec) (*diskRunRecorder, error) {
	return openDiskRun(originRoot, sylhome.Dir{}, nil, spec)
}

func newMemoryRunRecorder() *memoryRunRecorder {
	return &memoryRunRecorder{
		dir:         "/memory/run",
		files:       make(map[string]string),
		sessionKeys: make(map[sessionKey]struct{}),
	}
}

func (r *memoryRunRecorder) ImplementHandoffPath(iteration int) string {
	return filepath.Join(r.dir, artifactFilename(implementHandoffArtifact, iteration))
}

func (r *memoryRunRecorder) EvidenceDirectory(iteration int) string {
	return filepath.Join(r.dir, runrecord.ArtifactName(runrecord.EvidenceDirectory, iteration))
}

func (r *memoryRunRecorder) RecordGateScript(contents []byte, executable bool) (string, error) {
	name := "branch-point-quality.sh"
	r.files[name] = string(contents)
	path := filepath.Join(r.dir, name)
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		return "", err
	}
	mode := os.FileMode(0o644)
	if executable {
		mode = 0o755
	}
	if err := os.WriteFile(path, contents, mode); err != nil {
		return "", err
	}
	return path, nil
}

func (r *memoryRunRecorder) RecordGateAttempt(iteration int, attempt runrecord.GateAttempt) (runrecord.GateAttemptPaths, error) {
	resultName := fmt.Sprintf("iteration-%02d-gate-attempt-%02d.txt", iteration, attempt.Number)
	outputName := fmt.Sprintf("iteration-%02d-gate-attempt-%02d.output.txt", iteration, attempt.Number)
	outcome := "red"
	if attempt.Green {
		outcome = "green"
	}
	var result strings.Builder
	fmt.Fprintf(&result, "Gate attempt: %d\nOutcome: %s\nExit status: %d\n", attempt.Number, outcome, attempt.ExitStatus)
	if attempt.PerGateResultsAvailable {
		result.WriteString("Per-Gate results: available\n")
		for _, gate := range attempt.Results {
			fmt.Fprintf(&result, "  %s: %s\n", gate.Name, gate.Result)
		}
	} else {
		result.WriteString("Per-Gate results: unavailable\n")
	}
	fmt.Fprintf(&result, "Full output: %s\n", outputName)
	r.files[resultName] = result.String()
	r.files[outputName] = attempt.Output
	return runrecord.GateAttemptPaths{
		Result: filepath.Join(r.dir, resultName),
		Output: filepath.Join(r.dir, outputName),
	}, nil
}

func (r *memoryRunRecorder) RecordNoGate(iteration int) (string, error) {
	name := fmt.Sprintf("iteration-%02d-gate.txt", iteration)
	contents := "Gate: no gate\nBranch point has no scripts/quality.sh\n"
	r.files[name] = contents
	return filepath.Join(r.dir, name), nil
}

func (r *memoryRunRecorder) RecordWorktreeSetupOutput(contents []byte) error {
	r.files[runrecord.WorktreeSetupOutputFile] = string(contents)
	return nil
}

func (r *memoryRunRecorder) RecordState(state runrecord.State) {
	r.states = append(r.states, state)
}

func (r *memoryRunRecorder) RecordActivityStart(start runrecord.ActivitySpanStart) error {
	if start.TranscriptPath != "" {
		r.files[start.TranscriptPath] = ""
	}
	r.activities = append(r.activities, runrecord.ActivityEvent{Type: runrecord.ActivityStart, Start: &start})
	return nil
}

func (r *memoryRunRecorder) RecordActivityEnd(end runrecord.ActivitySpanEnd) error {
	r.activities = append(r.activities, runrecord.ActivityEvent{Type: runrecord.ActivityEnd, End: &end})
	return nil
}

func (r *memoryRunRecorder) AppendSpanTranscript(spanID string, contents []byte) error {
	path := runrecord.SpanTranscriptPath(spanID)
	r.files[path] += string(contents)
	return nil
}

func (r *memoryRunRecorder) RecordUsage(entry usage.Entry) error {
	r.usage = append(r.usage, entry)
	return nil
}

func (r *memoryRunRecorder) RecordImplementTurn(iteration int, feed, transcript string) error {
	r.files[artifactFilename(implementFeedArtifact, iteration)] = feed
	r.files[artifactFilename(implementTranscriptArtifact, iteration)] = transcript
	return nil
}

func (r *memoryRunRecorder) RecordImplementContinuationTurn(iteration, turn int, feed, transcript string) error {
	base := fmt.Sprintf("iteration-%02d-implement-continuation-%02d", iteration, turn)
	r.files[base+".feed"] = feed
	r.files[base+".transcript"] = transcript
	return nil
}

func (r *memoryRunRecorder) RecordImplementReviewFeed(iteration, turn int, feed string) (string, error) {
	name := fmt.Sprintf("iteration-%02d-implement-turn-%02d.feed", iteration, turn)
	r.files[name] = feed
	return filepath.Join(r.dir, name), nil
}

func (r *memoryRunRecorder) RecordFailure(iteration int, role, summary string) error {
	r.files[runrecord.FailureArtifactName(iteration, role)] = summary
	return nil
}

func (r *memoryRunRecorder) RecordReviewDiff(iteration int, diff string) (string, error) {
	name := artifactFilename(reviewDiffArtifact, iteration)
	r.files[name] = diff
	return filepath.Join(r.dir, name), nil
}

func (r *memoryRunRecorder) RecordReviewOutput(iteration int, review ReviewExecution) error {
	r.files[artifactFilename(reviewFeedArtifact, iteration)] = review.Feed
	r.files[artifactFilename(reviewTranscriptArtifact, iteration)] = review.Transcript
	return nil
}

func (r *memoryRunRecorder) RecordVerdict(iteration int, reviewVerdict verdict.Verdict) error {
	r.files[artifactFilename(verdictArtifact, iteration)] = formatVerdict(reviewVerdict)
	return nil
}

func (r *memoryRunRecorder) RecordSessions(iteration int, role string, sessionIDs []string) error {
	recordSessions(&r.sessions, r.sessionKeys, iteration, role, sessionIDs)
	return r.WriteSessions()
}

func (r *memoryRunRecorder) WriteSummary(summary implementSummary) error {
	r.files[artifactFilename(summaryArtifact, 0)] = formatImplementSummary(summary)
	return nil
}

func (r *memoryRunRecorder) WriteSessions() error {
	sessions := append([]string(nil), r.sessions...)
	sort.Strings(sessions)
	r.files[artifactFilename(sessionsArtifact, 0)] = strings.Join(sessions, "\n") + "\n"
	return nil
}

type failingUsageRunRecorder struct {
	*memoryRunRecorder
	usageCalls int
}

func (r *failingUsageRunRecorder) RecordUsage(usage.Entry) error {
	r.usageCalls++
	return errors.New("usage artifact is unavailable")
}

type failingSessionsRecorder struct {
	*memoryRunRecorder
	role string
	err  error
}

func (r *failingSessionsRecorder) RecordSessions(iteration int, role string, sessionIDs []string) error {
	recordSessions(&r.sessions, r.sessionKeys, iteration, role, sessionIDs)
	if role == r.role {
		return r.err
	}
	return r.WriteSessions()
}

type failingRoleArtifactRecorder struct {
	*memoryRunRecorder
	failAt string
	err    error
}

func (r *failingRoleArtifactRecorder) RecordImplementTurn(iteration int, feed, transcript string) error {
	if r.failAt == "implement-turn" {
		return r.err
	}
	return r.memoryRunRecorder.RecordImplementTurn(iteration, feed, transcript)
}

func (r *failingRoleArtifactRecorder) RecordImplementContinuationTurn(iteration, turn int, feed, transcript string) error {
	return r.memoryRunRecorder.RecordImplementContinuationTurn(iteration, turn, feed, transcript)
}

func (r *failingRoleArtifactRecorder) RecordReviewOutput(iteration int, review ReviewExecution) error {
	if r.failAt == "review-output" {
		return r.err
	}
	return r.memoryRunRecorder.RecordReviewOutput(iteration, review)
}

func (r *failingRoleArtifactRecorder) RecordFailure(iteration int, role, summary string) error {
	if r.failAt == "failure" {
		return r.err
	}
	return r.memoryRunRecorder.RecordFailure(iteration, role, summary)
}

func (r *failingRoleArtifactRecorder) RecordSessions(iteration int, role string, sessionIDs []string) error {
	if r.failAt == "sessions" {
		return r.err
	}
	return r.memoryRunRecorder.RecordSessions(iteration, role, sessionIDs)
}

func TestFailedRoleTurnReturnsArtifactWriteErrors(t *testing.T) {
	failure := errors.New("artifact write failed")
	tests := []struct {
		name   string
		failAt string
		record func(RunRecorder) error
	}{
		{
			name:   "implement feed and transcript",
			failAt: "implement-turn",
			record: func(recorder RunRecorder) error {
				return recordFailedImplementTurn(recorder, 1, implementExecution{}, failure)
			},
		},
		{
			name:   "implement failure summary",
			failAt: "failure",
			record: func(recorder RunRecorder) error {
				return recordFailedImplementTurn(recorder, 1, implementExecution{}, failure)
			},
		},
		{
			name:   "implement sessions",
			failAt: "sessions",
			record: func(recorder RunRecorder) error {
				return recordFailedImplementTurn(recorder, 1, implementExecution{}, failure)
			},
		},
		{
			name:   "review feed and transcript",
			failAt: "review-output",
			record: func(recorder RunRecorder) error {
				return recordFailedReviewTurn(recorder, 1, ReviewExecution{}, failure)
			},
		},
		{
			name:   "review failure summary",
			failAt: "failure",
			record: func(recorder RunRecorder) error {
				return recordFailedReviewTurn(recorder, 1, ReviewExecution{}, failure)
			},
		},
		{
			name:   "review sessions",
			failAt: "sessions",
			record: func(recorder RunRecorder) error {
				return recordFailedReviewTurn(recorder, 1, ReviewExecution{}, failure)
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := &failingRoleArtifactRecorder{
				memoryRunRecorder: newMemoryRunRecorder(),
				failAt:            test.failAt,
				err:               failure,
			}
			if err := test.record(recorder); !errors.Is(err, failure) {
				t.Fatalf("record failed Role turn error = %v, want %v", err, failure)
			}
		})
	}
}

func TestRunImplementRecordsReviseThenApproveInMemory(t *testing.T) {
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	implementer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "implement-1"},
			{Type: harness.EventAssistantText, Text: "first implementation"},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "implement-2"},
			{Type: harness.EventAssistantText, Text: "revised implementation"},
		}},
	}
	reviewer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: "VERDICT: revise\nSUMMARY: Fix required\nFINDINGS:\n- [blocking] worker.go:10 — handle the error\n"},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"},
		}},
	}

	iterations, final, err := runImplementForTest(context.Background(), t, implementLoopTestCase{
		git:           staticImplementGit{branchPoint: "branch-point", diff: "diff --git a/a b/a\n"},
		implementer:   implementer,
		reviewer:      reviewer,
		projectConfig: config.Config{Loop: config.LoopConfig{MaxIterations: 2}},
		ticket:        tracker.Ticket{Number: 42, Title: "Deepen recorder", Body: "Keep artifacts stable."},
		branchPoint:   "branch-point",
		recorder:      recorder,
		output:        io.Discard,
	})
	if err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}
	if iterations != 2 || final.Status != verdict.Approve {
		t.Fatalf("result = (%d, %q), want (2, approve)", iterations, final.Status)
	}
	for _, name := range []string{
		artifactFilename(implementTranscriptArtifact, 1),
		artifactFilename(reviewDiffArtifact, 1),
		artifactFilename(verdictArtifact, 1),
		artifactFilename(implementTranscriptArtifact, 2),
		artifactFilename(reviewDiffArtifact, 2),
		artifactFilename(verdictArtifact, 2),
	} {
		if _, ok := recorder.files[name]; !ok {
			t.Errorf("recorded files missing %q: %v", name, recorder.files)
		}
	}
	if len(reviewer.resumeCalls) != 1 {
		t.Fatalf("review resume calls = %d, want 1", len(reviewer.resumeCalls))
	}
	if implementer.runCalls != 1 {
		t.Fatalf("implement run calls = %d, want iteration 1 to be the only fresh run", implementer.runCalls)
	}
	if len(implementer.resumeCalls) != 1 {
		t.Fatalf("implement resume calls = %d, want 1", len(implementer.resumeCalls))
	}
	if got := implementer.resumeCalls[0].sessionID; got != "implement-1" {
		t.Fatalf("implement resume session = %q, want %q", got, "implement-1")
	}
	if got := implementer.resumeCalls[0].prompt; !strings.Contains(got, "worker.go (location unverified)") || !strings.Contains(got, "handle the error") {
		t.Fatalf("implement resume prompt = %q, want iteration blocking finding", got)
	}
	wantSessions := "iteration 1 implement: implement-1\n" +
		"iteration 1 review: review-1\n" +
		"iteration 2 implement: implement-1\n" +
		"iteration 2 implement: implement-2\n" +
		"iteration 2 review: review-1\n"
	if got := recorder.files[artifactFilename(sessionsArtifact, 0)]; got != wantSessions {
		t.Fatalf("recorded sessions = %q, want %q", got, wantSessions)
	}
}

func TestRunImplementUsesWorktreeHandoffToStartFreshSeededSession(t *testing.T) {
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	worktreeRoot := t.TempDir()
	handoffPath := filepath.Join(
		worktreeRoot,
		".syl",
		"runs",
		filepath.Base(recorder.dir),
		"handoff-01.md",
	)
	ticket := tracker.Ticket{Number: 42, Title: "Preserve context", Body: "Keep the session decisions."}
	implementer := &scriptedConversationAdapter{
		runs: [][]harness.Event{
			{{Type: harness.EventSession, SessionID: "implement-1"}},
			{{Type: harness.EventSession, SessionID: "implement-2"}},
		},
		writeHandoff: true,
	}
	reviewer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: "VERDICT: revise\nSUMMARY: Fix required\nFINDINGS:\n- [blocking] worker.go:10 — handle the error\n"},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"},
		}},
	}

	iterations, final, err := runImplementForTest(context.Background(), t, implementLoopTestCase{
		git:                  staticImplementGit{branchPoint: "branch-point", diff: "diff --git a/a b/a\n"},
		implementer:          implementer,
		reviewer:             reviewer,
		projectConfig:        config.Config{Loop: config.LoopConfig{MaxIterations: 2, Rollover: config.RolloverIterationBoundary}},
		ticket:               ticket,
		branchPoint:          "branch-point",
		worktreeArtifactRoot: worktreeRoot,
		recorder:             recorder,
		output:               io.Discard,
	})
	if err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}
	if iterations != 2 || final.Status != verdict.Approve {
		t.Fatalf("result = (%d, %q), want (2, approve)", iterations, final.Status)
	}
	if implementer.runCalls != 2 || len(implementer.resumeCalls) != 0 {
		t.Fatalf("implement calls = (%d runs, %d resumes), want (2, 0)", implementer.runCalls, len(implementer.resumeCalls))
	}
	seededPrompt := implementer.runRequests[1].Prompt
	for _, expected := range []string{handoffPath, ticket.Title, ticket.Body, "worker.go (location unverified)", "handle the error"} {
		if !strings.Contains(seededPrompt, expected) {
			t.Errorf("seeded prompt = %q, want %q", seededPrompt, expected)
		}
	}
	contents, err := os.ReadFile(handoffPath)
	if err != nil {
		t.Fatalf("read handoff artifact: %v", err)
	}
	if string(contents) != "handoff for the next iteration" {
		t.Fatalf("handoff artifact = %q", contents)
	}
}

func TestRunImplementRollsOverAfterRecoveredImplementTurn(t *testing.T) {
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	handoffPath := recorder.ImplementHandoffPath(1)
	ticket := tracker.Ticket{Number: 248, Title: "Recover implementation", Body: "Preserve the recovered decisions."}
	implementer := &scriptedConversationAdapter{
		runs: [][]harness.Event{
			{
				{Type: harness.EventSession, SessionID: "implement-stalled"},
				{Type: harness.EventAssistantText, Text: "Partial implementation."},
			},
			{
				{Type: harness.EventSession, SessionID: "implement-after-rollover"},
				{Type: harness.EventAssistantText, Text: "Implementation continues."},
			},
		},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "implement-stalled"},
			{Type: harness.EventAssistantText, Text: "Recovered implementation."},
		}},
		runWaitErrors: []error{&harness.SessionStalledError{
			SessionID:    "implement-stalled",
			Limit:        harness.StallWindowLimit,
			StateSummary: "finished implementation subagent report is queued",
		}},
		writeHandoff: true,
	}
	reviewer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: "VERDICT: revise\nSUMMARY: Complete one finding\nFINDINGS:\n- [blocking] worker.go:10 — finish recovery handling\n"},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"},
		}},
	}

	iterations, final, err := runImplementForTest(context.Background(), t, implementLoopTestCase{
		git:           staticImplementGit{branchPoint: "branch-point", diff: "diff --git a/worker.go b/worker.go\n"},
		implementer:   implementer,
		reviewer:      reviewer,
		projectConfig: config.Config{Loop: config.LoopConfig{MaxIterations: 2, Rollover: config.RolloverIterationBoundary}},
		ticket:        ticket,
		branchPoint:   "branch-point",
		recorder:      recorder,
		output:        io.Discard,
	})
	if err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}
	if iterations != 2 || final.Status != verdict.Approve {
		t.Fatalf("result = (%d, %q), want two iterations ending in approve", iterations, final.Status)
	}
	if implementer.runCalls != 2 || len(implementer.resumeCalls) != 1 ||
		implementer.resumeCalls[0].sessionID != "implement-stalled" {
		t.Fatalf("implementer calls = (%d runs, %#v resumes), want initial run, one same-session recovery, and fresh rollover run", implementer.runCalls, implementer.resumeCalls)
	}
	seededPrompt := implementer.runRequests[1].Prompt
	for _, want := range []string{
		handoffPath,
		ticket.Title,
		ticket.Body,
		"worker.go (location unverified)",
		"finish recovery handling",
	} {
		if !strings.Contains(seededPrompt, want) {
			t.Errorf("rollover prompt = %q, want %q", seededPrompt, want)
		}
	}
	wantSessions := "iteration 1 implement: implement-stalled\n" +
		"iteration 1 review: review-session\n" +
		"iteration 2 implement: implement-after-rollover\n" +
		"iteration 2 review: review-session\n"
	if got := recorder.files[artifactFilename(sessionsArtifact, 0)]; got != wantSessions {
		t.Fatalf("recorded sessions = %q, want %q", got, wantSessions)
	}
	if got := recorder.files[artifactFilename(implementTranscriptArtifact, 1)]; !strings.Contains(got, "Partial implementation.") || !strings.Contains(got, "Recovered implementation.") {
		t.Fatalf("iteration 1 implement transcript = %q, want stalled and recovered turns", got)
	}
}

func TestRunImplementFallsBackToFreshRunWhenImplementResumeFails(t *testing.T) {
	recorder := newMemoryRunRecorder()
	ticket := tracker.Ticket{Number: 42, Title: "Resume implementation", Body: "Keep context between iterations."}
	implementer := &scriptedConversationAdapter{runs: [][]harness.Event{
		{
			{Type: harness.EventSession, SessionID: "implement-1"},
			{Type: harness.EventAssistantText, Text: "first implementation"},
		},
		{
			{Type: harness.EventSession, SessionID: "implement-fallback"},
			{Type: harness.EventAssistantText, Text: "fresh revised implementation"},
		},
	}}
	reviewer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: "VERDICT: revise\nSUMMARY: Fix required\nFINDINGS:\n- [blocking] worker.go:10 — handle the error\n"},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"},
		}},
	}

	iterations, final, err := runImplementForTest(context.Background(), t, implementLoopTestCase{
		git:           staticImplementGit{branchPoint: "branch-point", diff: "diff --git a/a b/a\n"},
		implementer:   implementer,
		reviewer:      reviewer,
		projectConfig: config.Config{Loop: config.LoopConfig{MaxIterations: 2}},
		ticket:        ticket,
		branchPoint:   "branch-point",
		recorder:      recorder,
		output:        io.Discard,
	})
	if err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}
	if iterations != 2 || final.Status != verdict.Approve {
		t.Fatalf("result = (%d, %q), want (2, approve)", iterations, final.Status)
	}
	if len(implementer.resumeCalls) != 1 || implementer.resumeCalls[0].sessionID != "implement-1" {
		t.Fatalf("implement resume calls = %#v, want one attempt for implement-1", implementer.resumeCalls)
	}
	if implementer.runCalls != 2 {
		t.Fatalf("implement run calls = %d, want initial run and fallback run", implementer.runCalls)
	}
	wantPrompt := composeImplementPrompt(ticket, []verdict.Finding{{
		Kind: verdict.Blocking, Location: "worker.go (location unverified)", Issue: "handle the error",
	}}, 2, implementPromptOptions{
		evidenceDirectory: recorder.EvidenceDirectory(2),
	})
	if got := implementer.resumeCalls[0].prompt; got != wantPrompt {
		t.Fatalf("implement resume prompt = %q, want %q", got, wantPrompt)
	}
	if got := implementer.runRequests[1].Prompt; got != wantPrompt {
		t.Fatalf("implement fallback prompt = %q, want %q", got, wantPrompt)
	}
}

func TestRunImplementStopsFailedResumeBeforeFreshRun(t *testing.T) {
	implementer := &contextCapturingAdapter{scriptedConversationAdapter: &scriptedConversationAdapter{
		runs: [][]harness.Event{
			{
				{Type: harness.EventSession, SessionID: "implement-1"},
				{Type: harness.EventAssistantText, Text: "first implementation"},
			},
			{
				{Type: harness.EventSession, SessionID: "implement-fallback"},
				{Type: harness.EventAssistantText, Text: "fresh revised implementation"},
			},
		},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "implement-1"},
			{Type: harness.EventResult, Text: "resume failed mid-stream", IsError: true},
		}},
	}}
	var resumeStoppedBeforeFallback bool
	implementer.runHooks = []func(harness.Request){nil, func(harness.Request) {
		resumeStoppedBeforeFallback = len(implementer.resumeContexts) == 1 && implementer.resumeContexts[0].Err() != nil
	}}
	reviewer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: "VERDICT: revise\nSUMMARY: Fix required\nFINDINGS:\n- [blocking] worker.go:10 — handle the error\n"},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"},
		}},
	}

	_, final, err := runImplementForTest(context.Background(), t, implementLoopTestCase{
		git:           staticImplementGit{branchPoint: "branch-point", diff: "diff --git a/a b/a\n"},
		implementer:   implementer,
		reviewer:      reviewer,
		projectConfig: config.Config{Loop: config.LoopConfig{MaxIterations: 2}},
		ticket:        tracker.Ticket{Number: 42, Title: "Resume implementation"},
		branchPoint:   "branch-point",
		recorder:      newMemoryRunRecorder(),
		output:        io.Discard,
	})
	if err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}
	if final.Status != verdict.Approve || implementer.runCalls != 2 {
		t.Fatalf("result = (%q, %d run calls), want approve after the fallback run", final.Status, implementer.runCalls)
	}
	if !resumeStoppedBeforeFallback {
		t.Fatal("failed resume harness was still running when the fallback run started")
	}
}

func TestRunImplementReviewerResumeFallbackDistinguishesWorkspaceTrust(t *testing.T) {
	trustError := harness.NewWorkspaceTrustRequiredError("Claude Code", "claude", t.TempDir())
	for _, test := range []struct {
		name          string
		resumeError   error
		wantTrustErr  bool
		wantFreshRuns int
	}{
		{name: "workspace trust", resumeError: trustError, wantTrustErr: true, wantFreshRuns: 1},
		{name: "other resume failure", resumeError: errors.New("session unavailable"), wantFreshRuns: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			implementer := &scriptedConversationAdapter{
				runs: [][]harness.Event{{
					{Type: harness.EventSession, SessionID: "implement-1"},
					{Type: harness.EventAssistantText, Text: "implementation"},
				}},
				resumes: [][]harness.Event{{
					{Type: harness.EventSession, SessionID: "implement-1"},
					{Type: harness.EventAssistantText, Text: "revised implementation"},
				}},
			}
			reviewer := &scriptedConversationAdapter{
				runs: [][]harness.Event{
					{
						{Type: harness.EventSession, SessionID: "review-1"},
						{Type: harness.EventAssistantText, Text: "VERDICT: revise\nSUMMARY: Fix required\nFINDINGS:\n- [blocking] worker.go:10 — handle the error\n"},
					},
					{
						{Type: harness.EventSession, SessionID: "review-fresh"},
						{Type: harness.EventAssistantText, Text: approveVerdict},
					},
				},
				resumes: [][]harness.Event{{
					{Type: harness.EventSession, SessionID: "review-1"},
				}},
				resumeWaitErrors: []error{test.resumeError},
			}

			_, final, err := runImplementForTest(context.Background(), t, implementLoopTestCase{
				git:           staticImplementGit{branchPoint: "branch-point", diff: "diff --git a/a b/a\n"},
				implementer:   implementer,
				reviewer:      reviewer,
				projectConfig: config.Config{Loop: config.LoopConfig{MaxIterations: 2}},
				ticket:        tracker.Ticket{Number: 42, Title: "Resume review"},
				branchPoint:   "branch-point",
				recorder:      newMemoryRunRecorder(),
				output:        io.Discard,
			})

			if test.wantTrustErr {
				if !errors.Is(err, harness.ErrWorkspaceTrustRequired) {
					t.Fatalf("RunImplement() error = %v, want workspace trust error", err)
				}
			} else if err != nil || final.Status != verdict.Approve {
				t.Fatalf("RunImplement() result = (%q, %v), want fresh-session approval", final.Status, err)
			}
			if reviewer.runCalls != test.wantFreshRuns {
				t.Fatalf("reviewer Run calls = %d, want %d", reviewer.runCalls, test.wantFreshRuns)
			}
			if len(reviewer.resumeCalls) != 1 {
				t.Fatalf("reviewer Resume calls = %d, want 1", len(reviewer.resumeCalls))
			}
		})
	}
}

// contextCapturingAdapter records the context each resumed harness runs under,
// so tests can observe whether syl stopped it.
type contextCapturingAdapter struct {
	*scriptedConversationAdapter
	resumeContexts []context.Context
}

func (a *contextCapturingAdapter) Resume(ctx context.Context, sessionID string, request harness.Request) (harness.Stream, error) {
	a.resumeContexts = append(a.resumeContexts, ctx)
	return a.scriptedConversationAdapter.Resume(ctx, sessionID, request)
}

func TestRunImplementStartsVerdictOnANewLineAfterReviewProse(t *testing.T) {
	recorder := newMemoryRunRecorder()
	implementer := &scriptedConversationAdapter{runs: [][]harness.Event{{
		{Type: harness.EventSession, SessionID: "implement-1"},
		{Type: harness.EventAssistantText, Text: "implementation"},
	}}}
	reviewer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: "Review prose"},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:"},
		}},
	}
	var output strings.Builder

	_, _, err := runImplementForTest(context.Background(), t, implementLoopTestCase{
		git:           staticImplementGit{branchPoint: "branch-point", diff: "diff --git a/a b/a\n"},
		implementer:   implementer,
		reviewer:      reviewer,
		projectConfig: config.Config{Loop: config.LoopConfig{MaxIterations: 1}},
		ticket:        tracker.Ticket{Number: 42, Title: "Separate verdict"},
		branchPoint:   "branch-point",
		recorder:      recorder,
		output:        &output,
	})
	if err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}

	verdictIndex := strings.Index(output.String(), "VERDICT:")
	if verdictIndex == 0 || output.String()[verdictIndex-1] != '\n' {
		t.Fatalf("output = %q, want VERDICT at the start of a line", output.String())
	}
}

func TestRunImplementReportsReviewSeparatorWriteError(t *testing.T) {
	recorder := newMemoryRunRecorder()
	implementer := &scriptedConversationAdapter{runs: [][]harness.Event{{
		{Type: harness.EventAssistantText, Text: "implementation"},
	}}}
	reviewer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: "Review prose"},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:"},
		}},
	}

	_, _, err := runImplementForTest(context.Background(), t, implementLoopTestCase{
		git:           staticImplementGit{branchPoint: "branch-point", diff: "diff --git a/a b/a\n"},
		implementer:   implementer,
		reviewer:      reviewer,
		projectConfig: config.Config{Loop: config.LoopConfig{MaxIterations: 1}},
		ticket:        tracker.Ticket{Number: 42, Title: "Separate verdict"},
		branchPoint:   "branch-point",
		recorder:      recorder,
		output:        &separatorFailingWriter{failOnVerdict: true},
	})
	if err == nil || !strings.Contains(err.Error(), "write review verdict") {
		t.Fatalf("RunImplement() error = %v, want rendered verdict write failure", err)
	}
}

func TestFormatImplementSummaryPreservesDiffStatIndentation(t *testing.T) {
	got := formatImplementSummary(implementSummary{
		final:    verdict.Verdict{Status: verdict.Approve, Summary: "Ready"},
		diffStat: " change.go | 1 +\n other.go  | 2 ++\n",
	})

	want := "Diff stat:\n change.go | 1 +\n other.go  | 2 ++\n"
	if !strings.Contains(got, want) {
		t.Fatalf("formatImplementSummary() = %q, want diff stat rows with leading spaces", got)
	}
}

func TestRunImplementContinuesWhenUsageRecordingFails(t *testing.T) {
	recorder := &failingUsageRunRecorder{memoryRunRecorder: newMemoryRunRecorder()}
	implementer := &scriptedConversationAdapter{runs: [][]harness.Event{{
		{Type: harness.EventSession, SessionID: "implement-1"},
		{Type: harness.EventAssistantText, Text: "implementation"},
	}}}
	reviewer := &scriptedConversationAdapter{runs: [][]harness.Event{{
		{Type: harness.EventSession, SessionID: "review-1"},
		{Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"},
	}}}

	iterations, final, err := runImplementForTest(context.Background(), t, implementLoopTestCase{
		git:           staticImplementGit{branchPoint: "branch-point", diff: "diff --git a/a b/a\n"},
		implementer:   implementer,
		reviewer:      reviewer,
		projectConfig: config.Config{Loop: config.LoopConfig{MaxIterations: 1}},
		ticket:        tracker.Ticket{Number: 42, Title: "Record usage", Body: "Keep the run alive."},
		branchPoint:   "branch-point",
		recorder:      recorder,
		output:        io.Discard,
	})
	if err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}
	if iterations != 1 || final.Status != verdict.Approve {
		t.Fatalf("result = (%d, %q), want (1, approve)", iterations, final.Status)
	}
	if recorder.usageCalls != 2 {
		t.Fatalf("usage recording calls = %d, want implement and review", recorder.usageCalls)
	}
}

func TestRunImplementReportsImplementSessionWriteError(t *testing.T) {
	sessionWriteError := errors.New("sessions artifact is unavailable")
	recorder := &failingSessionsRecorder{
		memoryRunRecorder: newMemoryRunRecorder(),
		role:              "implement",
		err:               sessionWriteError,
	}
	implementer := &scriptedConversationAdapter{runs: [][]harness.Event{{
		{Type: harness.EventSession, SessionID: "implement-1"},
		{Type: harness.EventAssistantText, Text: "implementation"},
	}}}
	reviewer := &scriptedConversationAdapter{runs: [][]harness.Event{{
		{Type: harness.EventSession, SessionID: "review-1"},
		{Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"},
	}}}

	_, _, err := runImplementForTest(context.Background(), t, implementLoopTestCase{
		git:           staticImplementGit{branchPoint: "branch-point", diff: "diff --git a/a b/a\n"},
		implementer:   implementer,
		reviewer:      reviewer,
		projectConfig: config.Config{Loop: config.LoopConfig{MaxIterations: 1}},
		ticket:        tracker.Ticket{Number: 42, Title: "Record implement sessions"},
		branchPoint:   "branch-point",
		recorder:      recorder,
		output:        io.Discard,
	})
	if err == nil || !strings.Contains(err.Error(), "record implement sessions") || !errors.Is(err, sessionWriteError) {
		t.Fatalf("RunImplement() error = %v, want implement session write failure", err)
	}
}

func TestRunImplementReportsReviewSessionWriteError(t *testing.T) {
	sessionWriteError := errors.New("sessions artifact is unavailable")
	recorder := &failingSessionsRecorder{
		memoryRunRecorder: newMemoryRunRecorder(),
		role:              "review",
		err:               sessionWriteError,
	}
	implementer := &scriptedConversationAdapter{runs: [][]harness.Event{{
		{Type: harness.EventSession, SessionID: "implement-1"},
		{Type: harness.EventAssistantText, Text: "implementation"},
	}}}
	reviewer := &scriptedConversationAdapter{runs: [][]harness.Event{{
		{Type: harness.EventSession, SessionID: "review-1"},
		{Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"},
	}}}

	_, _, err := runImplementForTest(context.Background(), t, implementLoopTestCase{
		git:           staticImplementGit{branchPoint: "branch-point", diff: "diff --git a/a b/a\n"},
		implementer:   implementer,
		reviewer:      reviewer,
		projectConfig: config.Config{Loop: config.LoopConfig{MaxIterations: 1}},
		ticket:        tracker.Ticket{Number: 42, Title: "Record review sessions"},
		branchPoint:   "branch-point",
		recorder:      recorder,
		output:        io.Discard,
	})
	if err == nil || !strings.Contains(err.Error(), "record review sessions") || !errors.Is(err, sessionWriteError) {
		t.Fatalf("RunImplement() error = %v, want review session write failure", err)
	}
}

func TestRunImplementPassesContextToImplementer(t *testing.T) {
	const additionalContext = "Use the existing GitRunner seam.\nDo not add a new adapter."

	git := &implementRunGit{}
	implementer := &capturingImplementAdapter{response: "Implemented the ticket."}
	reviewer := &capturingImplementAdapter{response: conversationTestVerdict}
	var output strings.Builder
	err := RunImplement(context.Background(), ImplementOptions{
		OriginRoot: t.TempDir(),
		WorkRoot:   t.TempDir(),
		OpenRun:    func(RunSpec) (RunRecorder, error) { return newMemoryRunRecorder(), nil },
		ProjectConfig: config.Config{
			Roles: config.RolesConfig{
				Implement: config.RoleConfig{Harness: config.HarnessCodex},
				Review:    config.RoleConfig{Harness: config.HarnessClaude},
			},
			Loop: config.LoopConfig{MaxIterations: 1},
		},
		IssueTracker: branchSetupTracker{},
		Ticket:       tracker.Ticket{Number: 42, Title: "Implement context"},
		Implementer:  implementer,
		Reviewer:     reviewer,
		Git:          git,
		OriginGit:    git,
		Input:        strings.NewReader(""),
		Output:       &output,
		Context:      additionalContext,
	})
	if err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}
	if !strings.Contains(implementer.request.Prompt, additionalContext) {
		t.Fatalf("implementer prompt = %q, want context %q", implementer.request.Prompt, additionalContext)
	}
	if strings.Contains(reviewer.request.Prompt, additionalContext) {
		t.Fatalf("reviewer prompt = %q, want no implementer context %q", reviewer.request.Prompt, additionalContext)
	}
}

func TestRunImplementPublishesApprovedDiffAndSkipsEmptyDiff(t *testing.T) {
	for _, test := range []struct {
		name      string
		changed   bool
		wantCalls []string
	}{
		{
			name:    "non-empty diff",
			changed: true,
			wantCalls: []string{
				"add -A", "diff --cached --name-only branch-point", "commit -m feat: Add resilient workflow (#42)",
				"push -u origin feat/add-resilient-workflow",
			},
		},
		{
			name:      "empty diff",
			wantCalls: []string{"add -A", "diff --cached --name-only branch-point"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			git := &publishingTestGit{branchPoint: "branch-point", changed: test.changed}
			publisher := &recordingPullRequestTracker{}
			notifier := &recordingImplementNotifier{}
			recorder := newMemoryRunRecorder()
			workRoot := t.TempDir()
			filePath := filepath.Join(workRoot, "internal", "example.go")
			if err := os.MkdirAll(filepath.Dir(filePath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filePath, []byte("package example\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			var spec RunSpec
			var output strings.Builder
			err := RunImplement(context.Background(), ImplementOptions{
				OriginRoot: t.TempDir(), WorkRoot: workRoot,
				OpenRun: func(value RunSpec) (RunRecorder, error) {
					spec = value
					return recorder, nil
				},
				ProjectConfig: config.Config{
					Tracker: config.TrackerConfig{Issues: config.TrackerGitHub},
					Roles: config.RolesConfig{
						Implement: config.RoleConfig{Harness: config.HarnessCodex},
						Review:    config.RoleConfig{Harness: config.HarnessClaude},
					},
					Loop:          config.LoopConfig{MaxIterations: 1, NitBudget: 5},
					Notifications: config.NotificationsConfig{Enabled: true},
				},
				IssueTracker: publisher,
				Ticket:       tracker.Ticket{Number: 42, Title: "Add resilient workflow"},
				Implementer:  &capturingImplementAdapter{response: "Implemented the ticket."},
				Reviewer: &capturingImplementAdapter{response: "VERDICT: approve\nSUMMARY: Reviewed implementation. Closes #42\n" +
					"FINDINGS:\n- [nit] internal/example.go:9 — Rename this helper.\n"},
				Git: git, OriginGit: git, Notifier: notifier, Input: strings.NewReader(""),
				Output: &output, PublishOnApprove: true,
			})
			if err != nil {
				t.Fatalf("RunImplement() error = %v", err)
			}
			if !spec.PublishOnApprove {
				t.Fatal("RunSpec.PublishOnApprove = false, want true")
			}
			if test.changed {
				publication := runrecord.ParseSummary([]byte(recorder.files[artifactFilename(summaryArtifact, 0)])).Publication
				if publication.Status != runrecord.PublicationPublished || publication.URL != "https://github.com/example/project/pull/23" {
					t.Fatalf("recorded publication = %#v, want published with pull request URL", publication)
				}
				if publisher.request == nil || publisher.request.Head != "feat/add-resilient-workflow" || publisher.request.Base != "main" {
					t.Fatalf("pull request = %#v, want branch head and start branch base", publisher.request)
				}
				if publisher.request.Body != "Closes #42\n\nReviewed implementation.\n\n## Verification\n\nGates: none (no Gate ran).\n\nEvidence: none (no evidence.md was recorded).\n\n### Non-blocking findings (accepted)\n\n- `internal/example.go (location unverified)` — Rename this helper." {
					t.Fatalf("pull request body = %q, want summary, verification section, and accepted nit", publisher.request.Body)
				}
				if !strings.Contains(recorder.files[artifactFilename(verdictArtifact, 1)], "internal/example.go (location unverified)") {
					t.Fatalf("verdict artifact = %q, want checked location", recorder.files[artifactFilename(verdictArtifact, 1)])
				}
				if !strings.Contains(output.String(), "internal/example.go (location unverified)") {
					t.Fatalf("terminal output = %q, want checked location", output.String())
				}
				if strings.Count(publisher.request.Body, "Closes #42") != 1 {
					t.Fatalf("pull request body = %q, want one close reference", publisher.request.Body)
				}
				if !strings.Contains(output.String(), "Pull request: https://github.com/example/project/pull/23") {
					t.Fatalf("summary output = %q, want pull request URL", output.String())
				}
				if !strings.Contains(recorder.files[artifactFilename(summaryArtifact, 0)], "Pull request: https://github.com/example/project/pull/23") {
					t.Fatalf("summary artifact = %q, want pull request URL", recorder.files[artifactFilename(summaryArtifact, 0)])
				}
				if len(notifier.messages) != 1 || !strings.Contains(notifier.messages[0], "https://github.com/example/project/pull/23") {
					t.Fatalf("notifications = %v, want pull request URL", notifier.messages)
				}
				assertPublicationActivityOrder(t, recorder.activities,
					"approved — committing", "approved — pushing", "approved — opening PR",
				)
				assertActivitySpanDetails(t, recorder.activities, "approved — committing",
					"Commit SHA: 123456789\nCommit message:\nfeat: Add resilient workflow (#42)")
				assertActivitySpanDetails(t, recorder.activities, "approved — opening PR",
					"https://github.com/example/project/pull/23")
				assertActivityOutputOrder(t, output.String(),
					"finished approved — committing — completed (", "finished approved — pushing — completed (", "finished approved — opening PR — completed (",
				)
			} else {
				publication := runrecord.ParseSummary([]byte(recorder.files[artifactFilename(summaryArtifact, 0)])).Publication
				if publication.Status != runrecord.PublicationSkipped {
					t.Fatalf("recorded publication = %#v, want skipped", publication)
				}
				if publisher.request != nil {
					t.Fatalf("pull request = %#v, want none for an empty diff", publisher.request)
				}
				if !strings.Contains(output.String(), "No changes to publish") {
					t.Fatalf("summary output = %q, want empty-diff notice", output.String())
				}
				assertPublicationActivityOrder(t, recorder.activities, "approved — committing")
			}
			for _, expected := range test.wantCalls {
				if !slices.Contains(git.calls, expected) {
					t.Errorf("git calls = %v, want %q", git.calls, expected)
				}
			}
			if !test.changed && (slices.Contains(git.calls, "commit -m feat: Add resilient workflow (#42)") || slices.Contains(git.calls, "push -u origin feat/add-resilient-workflow")) {
				t.Fatalf("git calls = %v, want no commit or push for an empty diff", git.calls)
			}
		})
	}
}

func TestDiskRunRecorderWritesWorktreeSetupOutput(t *testing.T) {
	originRoot := t.TempDir()
	recorder, err := openDiskRecorder(originRoot, RunSpec{
		Kind: runrecord.Implement, TicketRef: "#305", WorkRoot: originRoot, MaxIterations: 1,
	})
	if err != nil {
		t.Fatalf("openDiskRecorder() error = %v", err)
	}
	contents := []byte("setup stdout\n[stderr]\nsetup stderr\n")
	if err := recorder.RecordWorktreeSetupOutput(contents); err != nil {
		t.Fatalf("RecordWorktreeSetupOutput() error = %v", err)
	}
	got, err := os.ReadFile(filepath.Join(recorder.dir, runrecord.WorktreeSetupOutputFile))
	if err != nil || !bytes.Equal(got, contents) {
		t.Fatalf("recorded setup output = %q, error = %v, want %q", got, err, contents)
	}
}

func TestRunImplementUsesCommitgenForPublication(t *testing.T) {
	root, branchPoint, git := newPublicationTestRepository(t)
	branchPoint = addPublicationGate(t, root, git)
	addPublicationBareOrigin(t, git)

	commitgen := &recordingCommitgenRunner{
		available: true,
		prOutput:  "Title: feat: generated PR\n\nGenerated details.\n\n## Verification\n\nStale commitgen verification.",
		commit: func(ctx context.Context, workRoot string) error {
			_, err := (gitadapter.ExecGitRunner{Dir: workRoot}).Run(ctx, "commit", "-m", "feat: generated by commitgen")
			return err
		},
	}

	publisher := &recordingPullRequestTracker{}
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	writePublicationEvidence(t, recorder, "# Evidence\n\n## Exercise: publication\n"+
		"- What was exercised: the published body includes its Gate results.\n"+
		"- How it was exercised: RunImplement used fake commitgen and Tracker adapters.\n"+
		"- What was observed: the body included all seven Gate results.\n"+
		"- Outcome: pass.\n\n![PR-worthy screenshot](./screen.png)\n<img src=\"screen.html\">\n")
	options := publicationImplementOptions(root, git, publisher, recorder, commitgen)
	options.Reviewer = &capturingImplementAdapter{response: "VERDICT: approve\nSUMMARY: Reviewed implementation.\n" +
		"FINDINGS:\n- [nit] internal/example.go:9 — Rename this helper.\n"}
	options.GateRunner = &staticPublicationGateRunner{results: []GateExecution{
		{ExitStatus: 0, Output: qualitySummary("FAIL")},
		{ExitStatus: 0, Output: qualitySummary("PASS")},
	}}
	if err := RunImplement(context.Background(), options); err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}
	if got := gitOutput(t, git, "rev-list", "--count", branchPoint+"..HEAD"); got != "1" {
		t.Fatalf("commits since branch point = %q, want exactly one commitgen commit", got)
	}
	if got := gitOutput(t, git, "log", "-1", "--format=%s"); got != "feat: generated by commitgen" {
		t.Fatalf("commit message = %q, want commitgen-created message", got)
	}
	if publisher.request == nil || publisher.request.Title != "feat: generated PR" || publisher.request.Base != "main" {
		t.Fatalf("pull request = %#v, want generated title and branch base", publisher.request)
	}
	assertContainsAll(t, publisher.request.Body,
		"Generated details.", "Closes #42", "## Verification", "format: PASS", "vet: PASS",
		"style: PASS", "complexity: PASS", "coverage: PASS", "tests: PASS", "architecture: PASS",
		"Evidence summary:", "Exercised: the published body includes its Gate results.",
		"How: RunImplement used fake commitgen and Tracker adapters.",
		"Outcome: pass.", "Stale commitgen verification.",
		"### Non-blocking findings (accepted)",
		"- `internal/example.go (location unverified)` — Rename this helper.")
	if strings.Count(publisher.request.Body, "## Verification") != 1 ||
		!strings.Contains(publisher.request.Body, "Stale commitgen verification") ||
		strings.Contains(publisher.request.Body, "tests: FAIL") ||
		strings.Contains(publisher.request.Body, "![") || strings.Contains(publisher.request.Body, "<img") {
		t.Fatalf("pull request body = %q, want generated content preserved and verification appended using the last Gate attempt", publisher.request.Body)
	}
	if strings.Count(publisher.request.Body, "Closes #42") != 1 {
		t.Fatalf("pull request body = %q, want one closing reference", publisher.request.Body)
	}
	if len(commitgen.calls) != 2 || commitgen.calls[0].workRoot != root || commitgen.calls[1].workRoot != root {
		t.Fatalf("commitgen calls = %#v, want commit and PR in the work root", commitgen.calls)
	}
	assertPublicationActivityOrder(
		t, recorder.activities,
		"approved — committing", "approved — pushing", "approved — opening PR",
	)
	assertActivitySpanOutcome(t, recorder.activities, "approved — committing", string(activitySpanCompleted))
	assertActivitySpanOutcome(t, recorder.activities, "approved — pushing", string(activitySpanCompleted))
	assertActivitySpanOutcome(t, recorder.activities, "approved — opening PR", string(activitySpanCompleted))
	if !slices.Equal(commitgen.calls[0].args, []string{"--agent", "--context", "Ticket #42: Add resilient workflow"}) {
		t.Fatalf("commitgen commit arguments = %#v", commitgen.calls[0].args)
	}
	if !slices.Equal(commitgen.calls[1].args, []string{"pr", "--agent", "--base", "main", "--head", "feat/add-resilient-workflow"}) {
		t.Fatalf("commitgen PR arguments = %#v", commitgen.calls[1].args)
	}
	for _, forbidden := range []string{"--provider", "--model", "--language"} {
		if slices.Contains(commitgen.calls[0].args, forbidden) || slices.Contains(commitgen.calls[1].args, forbidden) {
			t.Fatalf("commitgen arguments contain %q: %#v", forbidden, commitgen.calls)
		}
	}
}

func TestRunImplementPublishesEvidenceLinksAsPlainText(t *testing.T) {
	root, _, git := newPublicationTestRepository(t)
	addPublicationGate(t, root, git)
	addPublicationBareOrigin(t, git)

	publisher := &recordingPullRequestTracker{}
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	writePublicationEvidence(t, recorder, "Full output: [integration.log](integration.log).\n"+
		"Docs: [docs](https://example.com/docs).\n")

	options := publicationImplementOptions(root, git, publisher, recorder, nil)
	options.GateRunner = &staticPublicationGateRunner{}
	if err := RunImplement(context.Background(), options); err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}
	if publisher.request == nil {
		t.Fatal("pull request = nil, want a recorded pull request")
	}
	body := publisher.request.Body
	if !strings.Contains(body, "Full output: integration.log.") ||
		!strings.Contains(body, "[docs](https://example.com/docs)") {
		t.Fatalf("pull request body = %q, want local link label and unchanged remote link", body)
	}
	if strings.Contains(body, "[integration.log]") || strings.Contains(body, "](integration.log)") {
		t.Fatalf("pull request body = %q, want no local Evidence link", body)
	}
}

func TestRunImplementAttachesOnlyPRWorthyEvidenceImages(t *testing.T) {
	tests := []struct {
		name          string
		evidence      string
		wantImagePath bool
	}{
		{
			name: "marked image is attached after pull request creation",
			evidence: "# Evidence\n\n" +
				"![Dashboard](./screens/dashboard.png) — PR-worthy\n" +
				"![Console](./screens/console.png)\n",
			wantImagePath: true,
		},
		{
			name: "unmarked image does not run attachment command",
			evidence: "# Evidence\n\n" +
				"![Dashboard](./screens/dashboard.png)\n",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root, _, git := newPublicationTestRepository(t)
			addPublicationBareOrigin(t, git)
			publisher := &recordingPullRequestTracker{}
			recorder := newMemoryRunRecorder()
			recorder.dir = t.TempDir()
			writePublicationEvidence(t, recorder, test.evidence)
			imagePath := filepath.Join(recorder.EvidenceDirectory(1), "screens", "dashboard.png")
			writeEvidenceImage(t, imagePath)

			if err := RunImplement(context.Background(), publicationImplementOptions(root, git, publisher, recorder, nil)); err != nil {
				t.Fatalf("RunImplement() error = %v", err)
			}
			if publisher.createCalls != 1 {
				t.Fatalf("pull request creation calls = %d, want exactly one", publisher.createCalls)
			}
			if !test.wantImagePath {
				if len(publisher.attachments) != 0 {
					t.Fatalf("attachment calls = %#v, want none", publisher.attachments)
				}
				return
			}
			if len(publisher.attachments) != 1 || publisher.attachments[0] != (tracker.PullRequestEvidenceImage{
				Path: imagePath, Alt: "Dashboard",
			}) {
				t.Fatalf("attachment calls = %#v, want only the marked Dashboard image", publisher.attachments)
			}
			if !slices.Equal(publisher.events, []string{"create", "attach"}) {
				t.Fatalf("publication calls = %v, want attachment after pull request creation", publisher.events)
			}
		})
	}
}

func TestRunImplementKeepsPublicationWhenEvidenceAttachmentFails(t *testing.T) {
	root, _, git := newPublicationTestRepository(t)
	addPublicationBareOrigin(t, git)
	attachmentError := errors.New("gh pr edit failed: unknown flag: --attach")
	publisher := &recordingPullRequestTracker{attachmentError: attachmentError}
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	writePublicationEvidence(t, recorder, "# Evidence\n\n![Dashboard](./dashboard.png) PR-worthy\n")
	writeEvidenceImage(t, filepath.Join(recorder.EvidenceDirectory(1), "dashboard.png"))
	var output strings.Builder
	options := publicationImplementOptions(root, git, publisher, recorder, nil)
	options.Output = &output

	if err := RunImplement(context.Background(), options); err != nil {
		t.Fatalf("RunImplement() error = %v, want publication to remain successful", err)
	}
	summary := runrecord.ParseSummary([]byte(recorder.files[artifactFilename(summaryArtifact, 0)]))
	if summary.Publication.Status != runrecord.PublicationPublished ||
		summary.Publication.URL != "https://github.com/example/project/pull/23" {
		t.Fatalf("recorded publication = %#v, want published pull request after attachment failure", summary.Publication)
	}
	if !strings.Contains(summary.PublicationNotice, "Dashboard") ||
		!strings.Contains(summary.PublicationNotice, "dashboard.png") ||
		!strings.Contains(summary.PublicationNotice, attachmentError.Error()) {
		t.Fatalf("recorded publication notice = %q, want image name and command error", summary.PublicationNotice)
	}
	if publisher.createCalls != 1 || len(publisher.attachments) != 1 {
		t.Fatalf("publication calls = %#v, want one creation and one attachment attempt", publisher)
	}
	if !strings.Contains(output.String(), attachmentError.Error()) {
		t.Fatalf("implement output = %q, want the attachment failure notice", output.String())
	}
}

func TestRunImplementRecordsNoticeWhenTrackerCannotAttachEvidence(t *testing.T) {
	root, _, git := newPublicationTestRepository(t)
	addPublicationBareOrigin(t, git)
	publisher := &recordingPullRequestTracker{}
	issueTracker := &existingPullRequestTracker{creator: publisher}
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	writePublicationEvidence(t, recorder, "# Evidence\n\n![Dashboard](./dashboard.png) PR-worthy\n")
	writeEvidenceImage(t, filepath.Join(recorder.EvidenceDirectory(1), "dashboard.png"))
	var output strings.Builder
	options := publicationImplementOptions(root, git, issueTracker, recorder, nil)
	options.Output = &output

	if err := RunImplement(context.Background(), options); err != nil {
		t.Fatalf("RunImplement() error = %v, want publication to remain successful", err)
	}
	summary := runrecord.ParseSummary([]byte(recorder.files[artifactFilename(summaryArtifact, 0)]))
	if summary.Publication.Status != runrecord.PublicationPublished || publisher.createCalls != 1 {
		t.Fatalf("publication = %#v, create calls = %d; want one published pull request", summary.Publication, publisher.createCalls)
	}
	if !strings.Contains(summary.PublicationNotice, "Dashboard") ||
		!strings.Contains(summary.PublicationNotice, "dashboard.png") ||
		!strings.Contains(summary.PublicationNotice, "tracker does not support") {
		t.Fatalf("publication notice = %q, want image name and unsupported Tracker reason", summary.PublicationNotice)
	}
	if strings.Contains(summary.PublicationNotice, "commitgen unavailable") || len(publisher.attachments) != 0 {
		t.Fatalf("publication notice = %q, attachments = %#v; want only attachment notices and no attachment command", summary.PublicationNotice, publisher.attachments)
	}
	if !strings.Contains(output.String(), "tracker does not support") {
		t.Fatalf("implement output = %q, want unsupported Tracker notice", output.String())
	}
}

func TestRunImplementRecordsNoticeForMarkedRemoteEvidenceImage(t *testing.T) {
	root, _, git := newPublicationTestRepository(t)
	addPublicationBareOrigin(t, git)
	publisher := &recordingPullRequestTracker{}
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	writePublicationEvidence(t, recorder, "# Evidence\n\n![Hosted dashboard](https://cdn.example.test/dashboard.png) PR-worthy\n")
	options := publicationImplementOptions(root, git, publisher, recorder, nil)

	if err := RunImplement(context.Background(), options); err != nil {
		t.Fatalf("RunImplement() error = %v, want publication to remain successful", err)
	}
	summary := runrecord.ParseSummary([]byte(recorder.files[artifactFilename(summaryArtifact, 0)]))
	if summary.Publication.Status != runrecord.PublicationPublished || publisher.createCalls != 1 {
		t.Fatalf("publication = %#v, create calls = %d; want one published pull request", summary.Publication, publisher.createCalls)
	}
	if !strings.Contains(summary.PublicationNotice, "Hosted dashboard") ||
		!strings.Contains(summary.PublicationNotice, "https://cdn.example.test/dashboard.png") ||
		!strings.Contains(summary.PublicationNotice, "not a local Evidence file") {
		t.Fatalf("publication notice = %q, want remote image name, path, and reason", summary.PublicationNotice)
	}
	if len(publisher.attachments) != 0 {
		t.Fatalf("attachment calls = %#v, want no command for remote Evidence images", publisher.attachments)
	}
}

func TestRunImplementPublishesOverallGateResultWhenPerGateResultsAreUnavailable(t *testing.T) {
	root, _, git := newPublicationTestRepository(t)
	addPublicationGate(t, root, git)
	addPublicationBareOrigin(t, git)
	publisher := &recordingPullRequestTracker{}
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	writePublicationEvidence(t, recorder, "# Evidence\n\n- What was exercised: the review Evidence behavior.\n"+
		"- How it was exercised: checked the prepared pull request body.\n"+
		"- What was observed: the runtime service was unavailable.\n"+
		"- Outcome: not exercised — local runtime service is unavailable.\n")
	options := publicationImplementOptions(root, git, publisher, recorder, nil)
	options.GateRunner = &staticPublicationGateRunner{results: []GateExecution{{
		ExitStatus: 0, Output: "legacy Gate output without summary",
	}}}
	if err := RunImplement(context.Background(), options); err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}
	assertContainsAll(t, publisher.request.Body,
		"## Verification", "Gate: overall PASS (per-Gate results unavailable).",
		"Outcome: not exercised — local runtime service is unavailable.",
		"Reviewed implementation.", "Closes #42")
	if strings.Contains(publisher.request.Body, "![") || strings.Contains(publisher.request.Body, "<img") {
		t.Fatalf("pull request body = %q, want no Evidence images", publisher.request.Body)
	}
}

func TestRunImplementFallbackBodyIncludesPerGateResultsAndEvidence(t *testing.T) {
	root, _, git := newPublicationTestRepository(t)
	addPublicationGate(t, root, git)
	addPublicationBareOrigin(t, git)
	publisher := &recordingPullRequestTracker{}
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	writePublicationEvidence(t, recorder, "# Evidence\n\n- **What was exercised:** fallback publication.\n"+
		"- **How it was exercised:** called RunImplement with a fake Tracker.\n"+
		"- **What was observed:** each Gate result appeared in the body.\n"+
		"- **Outcome:** pass.\n")
	options := publicationImplementOptions(root, git, publisher, recorder, nil)
	options.GateRunner = &staticPublicationGateRunner{results: []GateExecution{{
		ExitStatus: 0, Output: qualitySummary("PASS"),
	}}}
	if err := RunImplement(context.Background(), options); err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}
	assertContainsAll(t, publisher.request.Body,
		"## Verification", "format: PASS", "vet: PASS", "style: PASS", "complexity: PASS",
		"coverage: PASS", "tests: PASS", "architecture: PASS",
		"- Outcome: pass.\n  - Exercised: fallback publication.\n"+
			"  - How: called RunImplement with a fake Tracker.\n"+
			"  - Observed: each Gate result appeared in the body.",
		"Closes #42")
}

func TestRunImplementPublishesEvidenceReadErrorInNotice(t *testing.T) {
	root, _, git := newPublicationTestRepository(t)
	addPublicationBareOrigin(t, git)
	publisher := &recordingPullRequestTracker{}
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	evidencePath := recorder.EvidenceDirectory(1)
	if err := os.WriteFile(evidencePath, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	options := publicationImplementOptions(root, git, publisher, recorder, nil)
	options.Output = &output
	if err := RunImplement(context.Background(), options); err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}
	if publisher.request == nil {
		t.Fatal("pull request was not published")
	}
	body := publisher.request.Body
	if !strings.Contains(body, "Evidence: unavailable (evidence.md could not be read).") ||
		strings.Contains(body, evidencePath) {
		t.Fatalf("pull request body = %q, want safe unavailable message without local path", body)
	}
	if !strings.Contains(output.String(), "Evidence could not be included in the pull request: read evidence.md:") ||
		!strings.Contains(output.String(), evidencePath) {
		t.Fatalf("RunImplement output = %q, want the wrapped Evidence read error in the publish notice", output.String())
	}
}

func addPublicationBareOrigin(t *testing.T, git GitRunner) {
	t.Helper()
	bareRemote := filepath.Join(t.TempDir(), "origin.git")
	if _, err := git.Run(context.Background(), "init", "--bare", bareRemote); err != nil {
		t.Fatalf("create bare origin: %v", err)
	}
	if _, err := git.Run(context.Background(), "remote", "add", "origin", bareRemote); err != nil {
		t.Fatalf("add origin: %v", err)
	}
}

func addPublicationGate(t *testing.T, root string, git gitadapter.ExecGitRunner) string {
	t.Helper()
	path := filepath.Join(root, "scripts", "quality.sh")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	contents := "#!/bin/sh\nexit 0\n"
	if err := os.WriteFile(path, []byte(contents), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(context.Background(), "add", "scripts/quality.sh"); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(context.Background(), "commit", "-m", "add Gate script"); err != nil {
		t.Fatal(err)
	}
	return gitOutput(t, git, "rev-parse", "HEAD")
}

func writePublicationEvidence(t *testing.T, recorder *memoryRunRecorder, contents string) {
	t.Helper()
	directory := recorder.EvidenceDirectory(1)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "evidence.md"), []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func publicationImplementOptions(
	root string,
	git gitadapter.ExecGitRunner,
	publisher tracker.Tracker,
	recorder *memoryRunRecorder,
	commitgen CommitgenRunner,
) ImplementOptions {
	return ImplementOptions{
		OriginRoot: root, WorkRoot: root,
		OpenRun: func(RunSpec) (RunRecorder, error) { return recorder, nil },
		ProjectConfig: config.Config{
			Tracker: config.TrackerConfig{Issues: config.TrackerGitHub},
			Roles: config.RolesConfig{
				Implement: config.RoleConfig{Harness: config.HarnessCodex},
				Review:    config.RoleConfig{Harness: config.HarnessClaude},
			},
			Loop: config.LoopConfig{MaxIterations: 1, MaxGateAttempts: 2, NitBudget: 5},
		},
		IssueTracker: publisher,
		Ticket:       tracker.Ticket{Number: 42, Title: "Add resilient workflow"},
		Implementer: &writingImplementAdapter{
			capturingImplementAdapter: &capturingImplementAdapter{response: "Implemented the ticket."},
			root:                      root,
		},
		Reviewer: &capturingImplementAdapter{response: "VERDICT: approve\nSUMMARY: Reviewed implementation.\nFINDINGS:\n"},
		Git:      git, OriginGit: git, Commitgen: commitgen,
		Input: strings.NewReader(""), Output: io.Discard, PublishOnApprove: true,
	}
}

type staticPublicationGateRunner struct {
	results []GateExecution
}

func (runner *staticPublicationGateRunner) Run(context.Context, string, string, string) GateExecution {
	if len(runner.results) == 0 {
		return GateExecution{ExitStatus: 0, Output: qualitySummary("PASS")}
	}
	result := runner.results[0]
	runner.results = runner.results[1:]
	return result
}

type recordingCommitgenCall struct {
	workRoot string
	args     []string
}

type recordingCommitgenRunner struct {
	available bool
	calls     []recordingCommitgenCall
	commit    func(context.Context, string) error
	commitErr error
	prOutput  string
	prErr     error
}

func (r *recordingCommitgenRunner) Available() bool { return r.available }

func (r *recordingCommitgenRunner) Run(ctx context.Context, workRoot string, args ...string) (string, error) {
	r.calls = append(r.calls, recordingCommitgenCall{workRoot: workRoot, args: append([]string(nil), args...)})
	if len(args) > 0 && args[0] == "pr" {
		return r.prOutput, r.prErr
	}
	if r.commit != nil {
		if err := r.commit(ctx, workRoot); err != nil {
			return "", err
		}
	}
	return "", r.commitErr
}

func TestRunImplementFallsBackWhenCommitgenDoesNotCreateACommit(t *testing.T) {
	for _, test := range []struct {
		name   string
		mode   string
		notice string
	}{
		{name: "exits non-zero", mode: "fail", notice: "commitgen failed; used fallback commit message"},
		{name: "exits successfully without moving HEAD", mode: "noop", notice: "commitgen left HEAD unchanged; used fallback commit message"},
		{name: "commits then exits non-zero", mode: "fail-after-commit", notice: "commitgen failed; used fallback commit message"},
		{name: "creates multiple commits", mode: "multiple", notice: "commitgen did not create one complete commit; used fallback commit message"},
		{name: "commits partial staged tree", mode: "partial", notice: "commitgen did not create one complete commit; used fallback commit message"},
		{name: "amends previous commit", mode: "amend", notice: "commitgen did not create one complete commit; used fallback commit message"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, branchPoint, git := newPublicationTestRepository(t)
			addPublicationBareOrigin(t, git)

			commitgen := &recordingCommitgenRunner{available: true, prOutput: "Title: feat: generated PR\n\nGenerated description."}
			switch test.mode {
			case "fail":
				commitgen.commitErr = errors.New("simulated commitgen failure")
			case "fail-after-commit":
				commitgen.commit = func(ctx context.Context, workRoot string) error {
					if _, err := (gitadapter.ExecGitRunner{Dir: workRoot}).Run(ctx, "commit", "-m", "feat: generated by commitgen"); err != nil {
						return err
					}
					return errors.New("simulated commitgen failure after commit")
				}
			case "multiple":
				commitgen.commit = func(ctx context.Context, workRoot string) error {
					git := gitadapter.ExecGitRunner{Dir: workRoot}
					if _, err := git.Run(ctx, "commit", "-m", "first commitgen commit"); err != nil {
						return err
					}
					if err := os.WriteFile(filepath.Join(workRoot, "second.txt"), []byte("second\n"), 0o600); err != nil {
						return err
					}
					if _, err := git.Run(ctx, "add", "second.txt"); err != nil {
						return err
					}
					_, err := git.Run(ctx, "commit", "-m", "second commitgen commit")
					return err
				}
			case "partial":
				commitgen.commit = func(ctx context.Context, workRoot string) error {
					git := gitadapter.ExecGitRunner{Dir: workRoot}
					if _, err := git.Run(ctx, "reset", "-q", "--", "change.txt"); err != nil {
						return err
					}
					if err := os.WriteFile(filepath.Join(workRoot, "partial.txt"), []byte("partial\n"), 0o600); err != nil {
						return err
					}
					if _, err := git.Run(ctx, "add", "partial.txt"); err != nil {
						return err
					}
					_, err := git.Run(ctx, "commit", "-m", "partial commitgen commit")
					return err
				}
			case "amend":
				commitgen.commit = func(ctx context.Context, workRoot string) error {
					_, err := (gitadapter.ExecGitRunner{Dir: workRoot}).Run(ctx, "commit", "--amend", "-m", "amended prior commit")
					return err
				}
			}

			var output strings.Builder
			recorder := newMemoryRunRecorder()
			options := ImplementOptions{
				OriginRoot: root, WorkRoot: root,
				OpenRun: func(RunSpec) (RunRecorder, error) { return recorder, nil },
				ProjectConfig: config.Config{
					Tracker: config.TrackerConfig{Issues: config.TrackerGitHub},
					Roles: config.RolesConfig{
						Implement: config.RoleConfig{Harness: config.HarnessCodex},
						Review:    config.RoleConfig{Harness: config.HarnessClaude},
					},
					Loop: config.LoopConfig{MaxIterations: 1},
				},
				IssueTracker: &recordingPullRequestTracker{},
				Ticket:       tracker.Ticket{Number: 42, Title: "Add resilient workflow"},
				Implementer: &writingImplementAdapter{
					capturingImplementAdapter: &capturingImplementAdapter{response: "Implemented the ticket."},
					root:                      root,
				},
				Reviewer: &capturingImplementAdapter{response: "VERDICT: approve\nSUMMARY: Reviewed implementation.\nFINDINGS:\n"},
				Git:      git, OriginGit: git, Commitgen: commitgen, Input: strings.NewReader(""), Output: &output, PublishOnApprove: true,
			}
			if err := RunImplement(context.Background(), options); err != nil {
				t.Fatalf("RunImplement() error = %v", err)
			}
			if got := gitOutput(t, git, "rev-list", "--count", branchPoint+"..HEAD"); got != "1" {
				t.Fatalf("commits since branch point = %q, want one fallback commit", got)
			}
			if got := gitOutput(t, git, "log", "-1", "--format=%s"); got != "feat: Add resilient workflow (#42)" {
				t.Fatalf("commit message = %q, want fallback message", got)
			}
			if got := gitOutput(t, git, "show", "HEAD:change.txt"); got != "implementation" {
				t.Fatalf("published implementation = %q, want the complete staged implementation", got)
			}
			committedFiles := strings.Fields(gitOutput(t, git, "ls-tree", "-r", "--name-only", "HEAD"))
			for _, unexpected := range []string{"partial.txt", "second.txt"} {
				if slices.Contains(committedFiles, unexpected) {
					t.Fatalf("committed files = %v, want no commitgen-only file %q", committedFiles, unexpected)
				}
			}
			if !strings.Contains(output.String(), test.notice) {
				t.Fatalf("implement output = %q, want fallback notice %q", output.String(), test.notice)
			}
			if len(commitgen.calls) != 2 {
				t.Fatalf("commitgen calls = %#v, want commit and pull request calls", commitgen.calls)
			}
		})
	}
}

func TestRunImplementRecordsPublicationNotRequested(t *testing.T) {
	git := &publishingTestGit{branchPoint: "branch-point", changed: true}
	recorder := newMemoryRunRecorder()
	options := approvedPublicationOptions(t, git, &recordingPullRequestTracker{}, recorder, io.Discard)
	options.PublishOnApprove = false
	if err := RunImplement(context.Background(), options); err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}
	publication := runrecord.ParseSummary([]byte(recorder.files[artifactFilename(summaryArtifact, 0)])).Publication
	if publication.Status != runrecord.PublicationNotRequested {
		t.Fatalf("recorded publication = %#v, want not requested", publication)
	}
	if slices.Contains(git.calls, "add -A") || slices.Contains(git.calls, "push -u origin feat/add-resilient-workflow") {
		t.Fatalf("git calls = %v, want no publication steps", git.calls)
	}
}

func TestRunImplementTreatsExistingPullRequestAsPublished(t *testing.T) {
	const existingURL = "https://github.com/example/project/pull/23"
	ghRunner := &existingPullRequestGitHubRunner{output: `[{"url":"` + existingURL + `"}]`}
	githubTracker, err := tracker.NewGitHub(ghRunner)
	if err != nil {
		t.Fatalf("NewGitHub() error = %v", err)
	}
	git := &publishingTestGit{branchPoint: "branch-point", changed: true}
	recorder := newMemoryRunRecorder()
	var output strings.Builder
	options := approvedPublicationOptions(t, git, &existingPullRequestTracker{creator: githubTracker}, recorder, &output)
	if err := RunImplement(context.Background(), options); err != nil {
		t.Fatalf("RunImplement() error = %v, want existing pull request to count as success", err)
	}
	if !strings.Contains(output.String(), existingURL) {
		t.Fatalf("implement output = %q, want existing pull request URL", output.String())
	}
	publication := runrecord.ParseSummary([]byte(recorder.files[artifactFilename(summaryArtifact, 0)])).Publication
	if publication.Status != runrecord.PublicationPublished || publication.URL != existingURL {
		t.Fatalf("recorded publication = %#v, want published with existing URL", publication)
	}
	if len(ghRunner.calls) != 1 || ghRunner.calls[0] != "pr list --head feat/add-resilient-workflow --state open --json url --limit 1" {
		t.Fatalf("gh calls = %v, want existing pull request lookup only", ghRunner.calls)
	}
}

type publicationRecoveryScenario struct {
	name       string
	activity   runrecord.Activity
	head       string
	remoteHead string
	existingPR bool
	wantCommit bool
	wantPush   bool
}

func TestRunImplementRecoversPublicationWithoutRepeatingCompletedSteps(t *testing.T) {
	const branch = "feat/add-resilient-workflow"
	const head = "123456789"
	const existingURL = "https://github.com/example/project/pull/23"
	for _, test := range []publicationRecoveryScenario{
		{name: "stopped committing", activity: runrecord.Committing, wantCommit: true, wantPush: true},
		{name: "stopped pushing after commit", activity: runrecord.Pushing, head: head, wantPush: true},
		{name: "stopped publishing after push", activity: runrecord.Publishing, head: head, remoteHead: head},
		{name: "pull request already open", activity: runrecord.Publishing, head: head, remoteHead: head, existingPR: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			git := &publishingTestGit{branchPoint: "branch-point", changed: true, head: test.head, remoteHead: test.remoteHead}
			publisher := &recordingPullRequestTracker{}
			var issueTracker tracker.Tracker = publisher
			var ghRunner *existingPullRequestGitHubRunner
			if test.existingPR {
				ghRunner = &existingPullRequestGitHubRunner{output: `[{"url":"` + existingURL + `"}]`}
				githubTracker, err := tracker.NewGitHub(ghRunner)
				if err != nil {
					t.Fatal(err)
				}
				issueTracker = &existingPullRequestTracker{creator: githubTracker}
			}
			recorder := newMemoryRunRecorder()
			options := approvedPublicationOptions(t, git, issueTracker, recorder, io.Discard)
			configurePublicationRecovery(&options, test.activity)
			if test.activity == runrecord.Publishing && !test.existingPR {
				evidenceDirectory := filepath.Join(t.TempDir(), "predecessor-evidence")
				if err := os.MkdirAll(evidenceDirectory, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(evidenceDirectory, "evidence.md"), []byte(
					"# Evidence\n\n- Outcome: pass.\n\n![Dashboard](./dashboard.png) PR-worthy\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				writeEvidenceImage(t, filepath.Join(evidenceDirectory, "dashboard.png"))
				options.Recovery.EvidenceDirectory = evidenceDirectory
				options.Recovery.GateVerification = PublicationGateVerification{
					Ran: true, ResultsAvailable: true,
					Results: []runrecord.GateResult{{Name: "tests", Result: "PASS"}},
				}
			}
			if err := RunImplement(context.Background(), options); err != nil {
				t.Fatalf("RunImplement() error = %v", err)
			}
			wantURL := "https://github.com/example/project/pull/23"
			if test.existingPR {
				wantURL = existingURL
				if len(ghRunner.calls) != 1 || ghRunner.calls[0] != "pr list --head "+branch+" --state open --json url --limit 1" {
					t.Fatalf("pull request lookup calls = %v", ghRunner.calls)
				}
			} else if publisher.createCalls != 1 {
				t.Fatalf("pull request create calls = %d, want 1", publisher.createCalls)
			}
			assertPublicationRecoveryResult(t, git, recorder, options, test, wantURL)
			if options.Recovery.EvidenceDirectory != "" {
				if publisher.request == nil || !strings.Contains(publisher.request.Body, "## Verification") ||
					!strings.Contains(publisher.request.Body, "Evidence summary:") ||
					!strings.Contains(publisher.request.Body, "- tests: PASS") || len(publisher.attachments) != 1 {
					t.Fatalf("Recovery PR body/attachments = %#v/%#v; want predecessor Verification, Evidence and one attachment", publisher.request, publisher.attachments)
				}
			}
		})
	}
}

func TestRunImplementPublicationRecoveryRequiresApproveVerdict(t *testing.T) {
	git := &publishingTestGit{branchPoint: "branch-point", changed: true}
	publisher := &recordingPullRequestTracker{}
	recorder := newMemoryRunRecorder()
	options := approvedPublicationOptions(t, git, publisher, recorder, io.Discard)
	configurePublicationRecovery(&options, runrecord.Publishing)
	options.Recovery.ApprovedVerdict.Status = verdict.Revise
	err := RunImplement(context.Background(), options)
	if err == nil || !strings.Contains(err.Error(), "publication Recovery requires the Predecessor's approve Verdict") {
		t.Fatalf("RunImplement() error = %v, want reject non-approve Predecessor Verdict", err)
	}
	if publisher.createCalls != 0 || slices.Contains(git.calls, "commit -m feat: Add resilient workflow (#42)") ||
		slices.Contains(git.calls, "push -u origin feat/add-resilient-workflow") {
		t.Fatalf("publication effects after non-approve Verdict: calls=%v PR creates=%d", git.calls, publisher.createCalls)
	}
}

func configurePublicationRecovery(options *ImplementOptions, activity runrecord.Activity) {
	options.Recovery = &RecoveryOptions{
		Predecessor: "predecessor", Iteration: 1, Activity: activity, Branch: "feat/add-resilient-workflow",
		BranchPoint: "branch-point", ApprovedVerdict: verdict.Verdict{Status: verdict.Approve, Summary: "Approved implementation."},
	}
}

func TestRunImplementRecoveryReportsRepeatedPushFailure(t *testing.T) {
	git := &publishingTestGit{
		branchPoint: "branch-point", head: "approved-commit", failCommand: "push -u origin feat/add-resilient-workflow",
		failureOutput: "remote unavailable", failure: errors.New("connection reset"),
	}
	recorder := newMemoryRunRecorder()
	options := approvedPublicationOptions(t, git, &recordingPullRequestTracker{}, recorder, io.Discard)
	configurePublicationRecovery(&options, runrecord.Pushing)
	err := RunImplement(context.Background(), options)
	if err == nil || !strings.Contains(err.Error(), "publication failed during push:") || !strings.Contains(err.Error(), "connection reset") {
		t.Fatalf("RunImplement() error = %v, want normal publication push failure", err)
	}
	assertPublicationFailureRun(t, recorder, runrecord.PublicationStepPush)
}

func assertPublicationRecoveryResult(
	t *testing.T,
	git *publishingTestGit,
	recorder *memoryRunRecorder,
	options ImplementOptions,
	test publicationRecoveryScenario,
	wantURL string,
) {
	t.Helper()
	contains := func(command string) bool { return slices.Contains(git.calls, command) }
	if contains("commit -m feat: Add resilient workflow (#42)") != test.wantCommit {
		t.Fatalf("commit calls = %v, want commit=%t", git.calls, test.wantCommit)
	}
	if contains("push -u origin feat/add-resilient-workflow") != test.wantPush {
		t.Fatalf("push calls = %v, want push=%t", git.calls, test.wantPush)
	}
	for _, adapter := range []harness.Adapter{options.Implementer, options.Reviewer} {
		if capturing, ok := adapter.(*capturingImplementAdapter); ok && (capturing.runCalls != 0 || capturing.resumeCalls != 0) {
			t.Fatalf("Harness calls = (%d runs, %d resumes), want no Harness turn", capturing.runCalls, capturing.resumeCalls)
		}
	}
	publication := runrecord.ParseSummary([]byte(recorder.files[artifactFilename(summaryArtifact, 0)])).Publication
	if publication.Status != runrecord.PublicationPublished || publication.URL != wantURL {
		t.Fatalf("Recovery publication = %#v, want published URL %q", publication, wantURL)
	}
}

func TestRunImplementReportsCommitFailureAndRemainingCommands(t *testing.T) {
	git := &publishingTestGit{
		branchPoint: "branch-point", changed: true,
		failCommand: "commit -m feat: Add resilient workflow (#42)", failure: errors.New("hook rejected commit"),
	}
	recorder := newMemoryRunRecorder()
	var output strings.Builder
	err := RunImplement(context.Background(), approvedPublicationOptions(t, git, &recordingPullRequestTracker{}, recorder, &output))
	if err == nil || !strings.Contains(err.Error(), "publication failed during commit:") || !strings.Contains(err.Error(), "hook rejected commit") {
		t.Fatalf("RunImplement() error = %v, want named commit failure", err)
	}
	for _, command := range []string{
		"git add -A", "git commit -m 'feat: Add resilient workflow (#42)'",
		"git push -u origin feat/add-resilient-workflow", "gh pr create --draft",
	} {
		if !strings.Contains(output.String(), command) {
			t.Errorf("publication output = %q, want command %q", output.String(), command)
		}
	}
	assertPublicationFailureRun(t, recorder, runrecord.PublicationStepCommit)
	assertActivitySpanOutcome(t, recorder.activities, "approved — committing", "failed")
}

func TestRunImplementReportsPullRequestFailureCommandOnly(t *testing.T) {
	git := &publishingTestGit{branchPoint: "branch-point", changed: true}
	trackerFailure := &failingPullRequestTracker{err: errors.New("GitHub is unavailable")}
	recorder := newMemoryRunRecorder()
	var output strings.Builder
	err := RunImplement(context.Background(), approvedPublicationOptions(t, git, trackerFailure, recorder, &output))
	if err == nil || !strings.Contains(err.Error(), "publication failed during pull request:") || !strings.Contains(err.Error(), "GitHub is unavailable") {
		t.Fatalf("RunImplement() error = %v, want named pull request failure", err)
	}
	for _, command := range []string{"gh pr create --draft", "--head feat/add-resilient-workflow", "--base main"} {
		if !strings.Contains(output.String(), command) {
			t.Errorf("publication output = %q, want pull request command fragment %q", output.String(), command)
		}
	}
	if strings.Contains(output.String(), "git push -u origin") || strings.Contains(output.String(), "git commit -m") {
		t.Fatalf("publication output = %q, want only the failed pull request command", output.String())
	}
	assertPublicationFailureRun(t, recorder, runrecord.PublicationStepPullRequest)
	assertActivitySpanOutcome(t, recorder.activities, "approved — committing", "completed")
	assertActivitySpanOutcome(t, recorder.activities, "approved — pushing", "completed")
	assertActivitySpanOutcome(t, recorder.activities, "approved — opening PR", "failed")
	assertActivitySpanDetails(t, recorder.activities, "approved — opening PR", "create draft pull request: GitHub is unavailable")
}

func TestRunImplementPushFailureKeepsApprovedCommitAndPrintsRemainingCommands(t *testing.T) {
	root, branchPoint, git := newPublicationTestRepository(t)
	implementation := &writingImplementAdapter{
		capturingImplementAdapter: &capturingImplementAdapter{response: "Implemented the ticket."},
		root:                      root,
	}
	var output strings.Builder
	err := RunImplement(context.Background(), ImplementOptions{
		OriginRoot: root, WorkRoot: root, OpenRun: NewDiskRunOpener(root, sylhome.Dir{}, io.Discard),
		ProjectConfig: config.Config{
			Tracker: config.TrackerConfig{Issues: config.TrackerGitHub},
			Roles: config.RolesConfig{
				Implement: config.RoleConfig{Harness: config.HarnessCodex},
				Review:    config.RoleConfig{Harness: config.HarnessClaude},
			},
			Loop: config.LoopConfig{MaxIterations: 1},
		},
		IssueTracker: &recordingPullRequestTracker{},
		Ticket:       tracker.Ticket{Number: 42, Title: "Add resilient workflow"},
		Implementer:  implementation,
		Reviewer:     &capturingImplementAdapter{response: "VERDICT: approve\nSUMMARY: Reviewed implementation.\nFINDINGS:\n"},
		Git:          git, OriginGit: git, Input: strings.NewReader(""), Output: &output, PublishOnApprove: true,
	})
	if err == nil || !strings.Contains(err.Error(), "publication failed during push:") {
		t.Fatalf("RunImplement() error = %v, want push publication failure", err)
	}
	if !strings.Contains(output.String(), "finished approved — pushing — failed (") {
		t.Fatalf("publication output = %q, want failed push Activity span", output.String())
	}
	for _, want := range []string{"git push -u origin feat/add-resilient-workflow", "gh pr create --draft"} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("publication output = %q, want %q", output.String(), want)
		}
	}
	if strings.Contains(output.String(), "git commit -m") {
		t.Fatalf("publication output = %q, want only push and pull request commands", output.String())
	}

	commits := gitOutput(t, git, "rev-list", "--count", branchPoint+"..HEAD")
	if commits != "1" {
		t.Fatalf("commits after branch point = %q, want 1; push failure must keep the commit", commits)
	}
	runDirs, err := runrecord.NewReader(nil).Directories(root)
	if err != nil || len(runDirs) != 1 {
		t.Fatalf("Run directories = %v, error = %v, want one recorded Run", runDirs, err)
	}
	state, err := runrecord.Read(runrecord.Path(runDirs[0]))
	if err != nil || state.Status != runrecord.Approved {
		t.Fatalf("Run state = %#v, error = %v, want approved after push failure", state, err)
	}
	summary, err := runrecord.NewReader(nil).ReadSummary(runDirs[0])
	if err != nil || summary.Publication.Status != runrecord.PublicationFailed ||
		summary.Publication.Step != runrecord.PublicationStepPush || !strings.Contains(summary.Publication.Error, "push implementation branch") {
		t.Fatalf("recorded publication = %#v, error = %v, want push failure details", summary.Publication, err)
	}
	activities, err := runrecord.ReadActivities(runDirs[0], nil)
	if err != nil {
		t.Fatalf("ReadActivities() error = %v", err)
	}
	assertPublicationActivityOrder(t, activities, "approved — committing", "approved — pushing")
	assertActivitySpanOutcome(t, activities, "approved — committing", "completed")
	assertActivitySpanOutcome(t, activities, "approved — pushing", "failed")
	pushDetails := activitySpanDetails(t, activities, "approved — pushing")
	if strings.TrimSpace(pushDetails) == "" || !strings.Contains(pushDetails, "fatal: 'origin' does not appear to be a git repository") {
		t.Fatalf("push Activity details = %q, want the command failure output", pushDetails)
	}
}

func TestRunImplementRecordsPushFailureOutput(t *testing.T) {
	git := &publishingTestGit{
		branchPoint: "branch-point", changed: true,
		failCommand:   "push -u origin feat/add-resilient-workflow",
		failureOutput: "remote rejected the update", failure: errors.New("exit status 1"),
	}
	recorder := newMemoryRunRecorder()
	err := RunImplement(context.Background(), approvedPublicationOptions(
		t, git, &recordingPullRequestTracker{}, recorder, io.Discard,
	))
	if err == nil || !strings.Contains(err.Error(), "publication failed during push:") {
		t.Fatalf("RunImplement() error = %v, want push publication failure", err)
	}
	assertActivitySpanDetails(t, recorder.activities, "approved — pushing", "remote rejected the update\nexit status 1")
}

func assertPublicationActivityOrder(t *testing.T, events []runrecord.ActivityEvent, labels ...string) {
	t.Helper()
	var gotLabels []string
	var gotActivities []runrecord.Activity
	for _, event := range events {
		if event.Start == nil || !strings.HasPrefix(event.Start.Label, "approved — ") {
			continue
		}
		gotLabels = append(gotLabels, event.Start.Label)
		gotActivities = append(gotActivities, event.Start.Activity)
	}
	if strings.Join(gotLabels, "|") != strings.Join(labels, "|") {
		t.Fatalf("publication Activity labels = %q, want %q", strings.Join(gotLabels, "|"), strings.Join(labels, "|"))
	}
	wantActivities := []runrecord.Activity{runrecord.Committing, runrecord.Pushing, runrecord.Publishing}[:len(labels)]
	if !slices.Equal(gotActivities, wantActivities) {
		t.Fatalf("publication Activity values = %v, want %v", gotActivities, wantActivities)
	}
}

func assertActivityOutputOrder(t *testing.T, output string, fragments ...string) {
	t.Helper()
	previousIndex := -1
	for _, fragment := range fragments {
		index := strings.Index(output, fragment)
		if index <= previousIndex {
			t.Fatalf("Activity output = %q, want %q after index %d", output, fragment, previousIndex)
		}
		previousIndex = index
	}
}

func assertActivitySpanOutcome(t *testing.T, events []runrecord.ActivityEvent, label, want string) {
	t.Helper()
	for _, event := range events {
		if event.Start == nil || event.Start.Label != label {
			continue
		}
		for _, end := range events {
			if end.End == nil || end.End.SpanID != event.Start.SpanID {
				continue
			}
			if end.End.Outcome != want {
				t.Fatalf("Activity span %q outcome = %q, want %q", label, end.End.Outcome, want)
			}
			return
		}
		t.Fatalf("Activity span %q has no end event", label)
	}
	t.Fatalf("Activity span %q was not recorded", label)
}

func assertActivitySpanDetails(t *testing.T, events []runrecord.ActivityEvent, label, want string) {
	t.Helper()
	if got := activitySpanDetails(t, events, label); got != want {
		t.Fatalf("Activity span %q details = %q, want %q", label, got, want)
	}
}

func activitySpanDetails(t *testing.T, events []runrecord.ActivityEvent, label string) string {
	t.Helper()
	for _, event := range events {
		if event.Start == nil || event.Start.Label != label {
			continue
		}
		for _, end := range events {
			if end.End != nil && end.End.SpanID == event.Start.SpanID {
				return end.End.Details
			}
		}
		t.Fatalf("Activity span %q has no end event", label)
	}
	t.Fatalf("Activity span %q was not recorded", label)
	return ""
}

func newPublicationTestRepository(t *testing.T) (string, string, gitadapter.ExecGitRunner) {
	t.Helper()
	root := t.TempDir()
	git := gitadapter.ExecGitRunner{Dir: root}
	for _, args := range [][]string{
		{"init"}, {"config", "user.email", "test@example.com"}, {"config", "user.name", "Syl Test"},
	} {
		if _, err := git.Run(context.Background(), args...); err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "base.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "base.txt"}, {"commit", "-m", "base"}, {"branch", "-M", "main"}} {
		if _, err := git.Run(context.Background(), args...); err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
	}
	branchPoint := strings.TrimSpace(gitOutput(t, git, "rev-parse", "HEAD"))
	return root, branchPoint, git
}

func gitOutput(t *testing.T, git GitRunner, args ...string) string {
	t.Helper()
	output, err := git.Run(context.Background(), args...)
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(output)
}

type writingImplementAdapter struct {
	*capturingImplementAdapter
	root string
}

func (adapter *writingImplementAdapter) Run(ctx context.Context, request harness.Request) (harness.Stream, error) {
	if err := os.WriteFile(filepath.Join(adapter.root, "change.txt"), []byte("implementation\n"), 0o600); err != nil {
		return nil, err
	}
	return adapter.capturingImplementAdapter.Run(ctx, request)
}

// Resume continues the session: Gate attempt turns never start a fresh one.
func (adapter *writingImplementAdapter) Resume(ctx context.Context, _ string, request harness.Request) (harness.Stream, error) {
	return adapter.Run(ctx, request)
}

func approvedPublicationOptions(
	t *testing.T,
	git *publishingTestGit,
	issueTracker tracker.Tracker,
	recorder *memoryRunRecorder,
	output io.Writer,
) ImplementOptions {
	t.Helper()
	return ImplementOptions{
		OriginRoot: t.TempDir(), WorkRoot: t.TempDir(),
		OpenRun: func(RunSpec) (RunRecorder, error) { return recorder, nil },
		ProjectConfig: config.Config{
			Tracker: config.TrackerConfig{Issues: config.TrackerGitHub},
			Roles: config.RolesConfig{
				Implement: config.RoleConfig{Harness: config.HarnessCodex},
				Review:    config.RoleConfig{Harness: config.HarnessClaude},
			},
			Loop: config.LoopConfig{MaxIterations: 1},
		},
		IssueTracker: issueTracker, Ticket: tracker.Ticket{Number: 42, Title: "Add resilient workflow"},
		Implementer: &capturingImplementAdapter{response: "Implemented the ticket."},
		Reviewer:    &capturingImplementAdapter{response: "VERDICT: approve\nSUMMARY: Reviewed implementation.\nFINDINGS:\n"},
		Git:         git, OriginGit: git, Input: strings.NewReader(""), Output: output, PublishOnApprove: true,
	}
}

func assertPublicationFailureRun(t *testing.T, recorder *memoryRunRecorder, step runrecord.PublicationStep) {
	t.Helper()
	if len(recorder.states) == 0 || recorder.states[len(recorder.states)-1].Status != runrecord.Approved {
		t.Fatalf("final Run state = %#v, want approved after publication failure", recorder.states)
	}
	publication := runrecord.ParseSummary([]byte(recorder.files[artifactFilename(summaryArtifact, 0)])).Publication
	if publication.Status != runrecord.PublicationFailed || publication.Step != step || publication.Error == "" {
		t.Fatalf("recorded publication = %#v, want failed at %q with an error", publication, step)
	}
}

type publishingTestGit struct {
	branchPoint   string
	changed       bool
	head          string
	remoteHead    string
	mergeBase     string
	calls         []string
	failCommand   string
	failure       error
	failureOutput string
}

type gitExitError int

func (err gitExitError) Error() string { return fmt.Sprintf("git exited with status %d", err) }
func (err gitExitError) ExitCode() int { return int(err) }

func (g *publishingTestGit) Run(_ context.Context, args ...string) (string, error) {
	command := strings.Join(args, " ")
	if strings.HasPrefix(command, "ls-tree ") && strings.HasSuffix(command, " -- scripts/quality.sh") {
		return "", nil
	}
	g.calls = append(g.calls, command)
	if command == g.failCommand {
		return g.failureOutput, g.failure
	}
	switch command {
	case "status --porcelain --untracked-files=all":
		return "", nil
	case "rev-parse HEAD":
		if g.head != "" {
			return g.head + "\n", nil
		}
		if slices.Contains(g.calls, "commit -m feat: Add resilient workflow (#42)") {
			return "123456789\n", nil
		}
		return g.branchPoint, nil
	case "rev-list --max-count=1 " + g.branchPoint + "..HEAD":
		if g.head != "" && g.head != g.branchPoint {
			return g.head + "\n", nil
		}
		if slices.Contains(g.calls, "commit -m feat: Add resilient workflow (#42)") {
			return "123456789\n", nil
		}
		return "", nil
	case "ls-remote --heads origin feat/add-resilient-workflow":
		if g.remoteHead == "" {
			return "", nil
		}
		return g.remoteHead + "\trefs/heads/feat/add-resilient-workflow\n", nil
	case "fetch origin feat/add-resilient-workflow":
		return "", nil
	case "merge-base --is-ancestor HEAD FETCH_HEAD":
		if g.mergeBase == "" {
			return "", gitExitError(1)
		}
		return "", nil
	case "show -s --format=%B HEAD":
		return "feat: Add resilient workflow (#42)\n", nil
	case "symbolic-ref --quiet --short HEAD":
		return "main\n", nil
	case "diff " + g.branchPoint:
		if g.changed {
			return "diff --git a/change.go b/change.go\n+implemented\n", nil
		}
		return "", nil
	case "ls-files --others --exclude-standard -z":
		return "", nil
	case "diff --stat " + g.branchPoint:
		return " change.go | 1 +\n", nil
	case "add -A", "diff --cached --name-only " + g.branchPoint,
		"commit -m feat: Add resilient workflow (#42)", "push -u origin feat/add-resilient-workflow":
		if command == "commit -m feat: Add resilient workflow (#42)" {
			g.head = "123456789"
		}
		if strings.HasPrefix(command, "diff --cached") && g.changed {
			return "change.go\n", nil
		}
		return "", nil
	default:
		if strings.HasPrefix(command, "switch -c ") {
			return "", nil
		}
		return "", fmt.Errorf("unexpected git command %q", command)
	}
}

type recordingPullRequestTracker struct {
	branchSetupTracker
	request         *tracker.PullRequest
	createCalls     int
	attachments     []tracker.PullRequestEvidenceImage
	attachmentError error
	events          []string
}

func (tracker *recordingPullRequestTracker) CreatePullRequest(_ context.Context, request tracker.PullRequest) (string, error) {
	tracker.request = &request
	tracker.createCalls++
	tracker.events = append(tracker.events, "create")
	return "https://github.com/example/project/pull/23", nil
}

func (*recordingPullRequestTracker) CreatePullRequestCommand(request tracker.PullRequest) []string {
	return githubPullRequestTestCommand(request)
}

func (tracker *recordingPullRequestTracker) AttachPullRequestEvidence(
	_ context.Context,
	_ string,
	image tracker.PullRequestEvidenceImage,
) error {
	tracker.attachments = append(tracker.attachments, image)
	tracker.events = append(tracker.events, "attach")
	return tracker.attachmentError
}

type failingPullRequestTracker struct {
	branchSetupTracker
	err error
}

func (publisher *failingPullRequestTracker) CreatePullRequest(context.Context, tracker.PullRequest) (string, error) {
	return "", publisher.err
}

func (*failingPullRequestTracker) CreatePullRequestCommand(request tracker.PullRequest) []string {
	return githubPullRequestTestCommand(request)
}

type existingPullRequestTracker struct {
	branchSetupTracker
	creator tracker.PullRequestCreator
}

func (publisher *existingPullRequestTracker) CreatePullRequest(ctx context.Context, request tracker.PullRequest) (string, error) {
	return publisher.creator.CreatePullRequest(ctx, request)
}

func (publisher *existingPullRequestTracker) CreatePullRequestCommand(request tracker.PullRequest) []string {
	return publisher.creator.CreatePullRequestCommand(request)
}

func githubPullRequestTestCommand(request tracker.PullRequest) []string {
	args := []string{"gh", "pr", "create", "--draft", "--title", request.Title, "--body", request.Body, "--head", request.Head}
	if request.Base != "" {
		args = append(args, "--base", request.Base)
	}
	return args
}

type existingPullRequestGitHubRunner struct {
	calls  []string
	output string
}

func (runner *existingPullRequestGitHubRunner) Run(_ context.Context, args ...string) (string, error) {
	command := strings.Join(args, " ")
	runner.calls = append(runner.calls, command)
	if command == "pr list --head feat/add-resilient-workflow --state open --json url --limit 1" {
		return runner.output, nil
	}
	return "", fmt.Errorf("unexpected gh command %q", command)
}

type recordingImplementNotifier struct {
	messages []string
}

func (notifier *recordingImplementNotifier) Notify(_ context.Context, message string) error {
	notifier.messages = append(notifier.messages, message)
	return nil
}

func TestImplementRunRecorderRecordsRoleContexts(t *testing.T) {
	originRoot := t.TempDir()
	workRoot := t.TempDir()
	implementContext := "Keep the existing recorder.\nPreserve metadata ordering."
	reviewContext := "Check the metadata output."
	recorder, err := openDiskRecorder(originRoot, RunSpec{
		Kind:               runrecord.Implement,
		TicketRef:          "#42",
		Branch:             "feat/record-role-context",
		BranchPoint:        "abc123",
		WorkRoot:           workRoot,
		ImplementerHarness: "codex",
		ReviewerHarness:    "claude",
		ImplementContext:   implementContext,
		ReviewContext:      reviewContext,
	})
	if err != nil {
		t.Fatalf("newImplementRunRecorder() error = %v", err)
	}

	metadata := readRunMetadataArtifact(t, recorder.dir)
	want := "Branch: feat/record-role-context\n" +
		"Branch point: abc123\n" +
		"Work root: " + workRoot + "\n" +
		"Implementer harness: codex\n" +
		"Reviewer harness: claude\n" +
		"Implementer context:\n" +
		"  Keep the existing recorder.\n" +
		"  Preserve metadata ordering.\n" +
		"Reviewer context:\n" +
		"  Check the metadata output.\n"
	if metadata != want {
		t.Fatalf("metadata = %q, want %q", metadata, want)
	}
}

func TestImplementRunRecorderPreservesMetadataWithoutContexts(t *testing.T) {
	workRoot := t.TempDir()
	recorder, err := openDiskRecorder(t.TempDir(), RunSpec{
		Kind:               runrecord.Implement,
		TicketRef:          "#42",
		Branch:             "feat/record-role-context",
		BranchPoint:        "abc123",
		WorkRoot:           workRoot,
		ImplementerHarness: "codex",
		ReviewerHarness:    "claude",
	})
	if err != nil {
		t.Fatalf("newImplementRunRecorder() error = %v", err)
	}

	want := "Branch: feat/record-role-context\n" +
		"Branch point: abc123\n" +
		"Work root: " + workRoot + "\n" +
		"Implementer harness: codex\n" +
		"Reviewer harness: claude\n"
	if metadata := readRunMetadataArtifact(t, recorder.dir); metadata != want {
		t.Fatalf("metadata = %q, want %q", metadata, want)
	}
}

func TestReviewRunRecorderRecordsReviewerContext(t *testing.T) {
	originRoot := t.TempDir()
	workRoot := t.TempDir()
	reviewContext := "Review only the parser.\nDo not modify files."
	recorder, err := openDiskRecorder(originRoot, RunSpec{
		Kind:            runrecord.Review,
		TicketRef:       "#42",
		MaxIterations:   1,
		BranchPoint:     "abc123",
		WorkRoot:        workRoot,
		ReviewerHarness: "claude",
		ReviewContext:   reviewContext,
	})
	if err != nil {
		t.Fatalf("newReviewRunRecorder() error = %v", err)
	}

	metadata := readRunMetadataArtifact(t, recorder.dir)
	want := "Ticket: #42\n" +
		"Branch point: abc123\n" +
		"Work root: " + workRoot + "\n" +
		"Reviewer harness: claude\n" +
		"Reviewer context:\n" +
		"  Review only the parser.\n" +
		"  Do not modify files.\n"
	if metadata != want {
		t.Fatalf("metadata = %q, want %q", metadata, want)
	}
}

func TestRunRecorderKeepsMetadataKeysOutsideMultilineContext(t *testing.T) {
	implementContext := "first line\nBranch: something\nthird line"
	recorder, err := openDiskRecorder(t.TempDir(), RunSpec{
		Kind:               runrecord.Implement,
		TicketRef:          "#42",
		Branch:             "feat/record-role-context",
		BranchPoint:        "abc123",
		WorkRoot:           t.TempDir(),
		ImplementerHarness: "codex",
		ReviewerHarness:    "claude",
		ImplementContext:   implementContext,
	})
	if err != nil {
		t.Fatalf("newImplementRunRecorder() error = %v", err)
	}

	metadata := readRunMetadataArtifact(t, recorder.dir)
	for _, expected := range []string{
		"Implementer context:\n",
		"  first line\n",
		"  Branch: something\n",
		"  third line\n",
	} {
		if !strings.Contains(metadata, expected) {
			t.Errorf("metadata = %q, want %q", metadata, expected)
		}
	}
	if got := countUnindentedMetadataKey(metadata, "Branch"); got != 1 {
		t.Errorf("unindented Branch keys = %d, want 1", got)
	}
}

func TestDiskRunRecorderFlushesSessionsAfterEachRole(t *testing.T) {
	runDir := t.TempDir()
	recorder := &diskRunRecorder{
		dir:    runDir,
		writer: runrecord.NewWriter(runDir),
	}

	if err := recorder.RecordSessions(1, "implement", []string{"implement-1"}); err != nil {
		t.Fatalf("record iteration 1 implement sessions: %v", err)
	}
	assertSessionsArtifact(t, recorder.dir, "iteration 1 implement: implement-1\n")

	if err := recorder.RecordSessions(1, "review", []string{"review-1"}); err != nil {
		t.Fatalf("record iteration 1 review sessions: %v", err)
	}
	assertSessionsArtifact(t, recorder.dir,
		"iteration 1 implement: implement-1\n"+
			"iteration 1 review: review-1\n",
	)

	if err := recorder.RecordSessions(2, "implement", []string{"implement-2"}); err != nil {
		t.Fatalf("record iteration 2 implement sessions: %v", err)
	}
	assertSessionsArtifact(t, recorder.dir,
		"iteration 1 implement: implement-1\n"+
			"iteration 1 review: review-1\n"+
			"iteration 2 implement: implement-2\n",
	)
}

func TestDiskRunRecorderPreservesImplementContinuationTurn(t *testing.T) {
	runDir := t.TempDir()
	recorder := &diskRunRecorder{dir: runDir, writer: runrecord.NewWriter(runDir)}
	if err := recorder.RecordImplementContinuationTurn(1, 1, "feed", "transcript"); err != nil {
		t.Fatalf("RecordImplementContinuationTurn() error = %v", err)
	}
	for path, want := range map[string]string{
		"iteration-01-implement-continuation-01.feed":       "feed",
		"iteration-01-implement-continuation-01.transcript": "transcript",
	} {
		contents, err := os.ReadFile(filepath.Join(runDir, path))
		if err != nil || string(contents) != want {
			t.Errorf("%s = %q, error = %v; want %q", path, contents, err, want)
		}
	}
}

func assertSessionsArtifact(t *testing.T, runDir, want string) {
	t.Helper()
	contents, err := os.ReadFile(filepath.Join(runDir, artifactFilename(sessionsArtifact, 0)))
	if err != nil {
		t.Fatalf("read sessions artifact: %v", err)
	}
	if string(contents) != want {
		t.Fatalf("sessions artifact = %q, want %q", contents, want)
	}
}

func readRunMetadataArtifact(t *testing.T, runDir string) string {
	t.Helper()
	contents, err := os.ReadFile(filepath.Join(runDir, artifactFilename(metadataArtifact, 0)))
	if err != nil {
		t.Fatalf("read metadata artifact: %v", err)
	}
	return string(contents)
}

func countUnindentedMetadataKey(metadata, wantedKey string) int {
	count := 0
	for _, line := range strings.Split(metadata, "\n") {
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		key, _, ok := strings.Cut(line, ":")
		if ok && strings.TrimSpace(key) == wantedKey {
			count++
		}
	}
	return count
}

func TestDiskRunRecorderDeduplicatesSessionIDs(t *testing.T) {
	runDir := t.TempDir()
	recorder := &diskRunRecorder{
		dir:    runDir,
		writer: runrecord.NewWriter(runDir),
	}
	if err := recorder.RecordSessions(2, "review", []string{"review-session", "review-session"}); err != nil {
		t.Fatalf("record iteration 2 review sessions: %v", err)
	}
	if err := recorder.RecordSessions(1, "implement", []string{"review-session"}); err != nil {
		t.Fatalf("record iteration 1 implement sessions: %v", err)
	}
	if err := recorder.RecordSessions(1, "review", []string{"review-session", "review-session-2"}); err != nil {
		t.Fatalf("record iteration 1 review sessions: %v", err)
	}
	if err := recorder.RecordSessions(2, "review", []string{"review-session", "review-session-2", ""}); err != nil {
		t.Fatalf("record iteration 2 review sessions: %v", err)
	}

	recorded, err := runrecord.NewReader(nil).ReadSessions(recorder.dir)
	if err != nil {
		t.Fatalf("read recorded sessions: %v", err)
	}
	if got, want := len(recorded), 5; got != want {
		t.Fatalf("recorded sessions = %d, want %d: %v", got, want, recorded)
	}
	if err := recorder.WriteSessions(); err != nil {
		t.Fatalf("WriteSessions() error = %v", err)
	}
	got, err := os.ReadFile(filepath.Join(recorder.dir, artifactFilename(sessionsArtifact, 0)))
	if err != nil {
		t.Fatalf("read sessions artifact: %v", err)
	}
	want := "iteration 1 implement: review-session\n" +
		"iteration 1 review: review-session\n" +
		"iteration 1 review: review-session-2\n" +
		"iteration 2 review: review-session\n" +
		"iteration 2 review: review-session-2\n"
	if string(got) != want {
		t.Fatalf("sessions artifact = %q, want %q", got, want)
	}
}

func TestDiskRunRecorderReportsSessionWriteFailure(t *testing.T) {
	runDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(runDir, artifactFilename(sessionsArtifact, 0)), 0o755); err != nil {
		t.Fatalf("create sessions artifact directory: %v", err)
	}
	recorder := &diskRunRecorder{
		dir:    runDir,
		writer: runrecord.NewWriter(runDir),
	}

	err := recorder.RecordSessions(1, "review", []string{"review-session"})
	if err == nil || !strings.Contains(err.Error(), "write run artifact") {
		t.Fatalf("RecordSessions() error = %v, want sessions artifact write failure", err)
	}
}

func TestDiskRunRecorderFailOpenRecordsFailedStateAndRemovesMarker(t *testing.T) {
	projectRoot := t.TempDir()
	runDir := filepath.Join(projectRoot, ".syl", "runs", "run-203")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatalf("create run directory: %v", err)
	}
	metadataPath := filepath.Join(runDir, artifactFilename(metadataArtifact, 0))
	if err := os.Mkdir(metadataPath, 0o755); err != nil {
		t.Fatalf("create metadata artifact directory: %v", err)
	}
	metadataErr := writeArtifact(metadataPath, "metadata")
	if metadataErr == nil {
		t.Fatal("writeArtifact() succeeded for metadata directory")
	}

	spec := RunSpec{
		Kind:          runrecord.Implement,
		TicketRef:     "#203",
		MaxIterations: 1,
	}
	sylHome := testSylHome(t, t.TempDir())
	marker, err := sylHome.MarkLive(sylhome.LiveRun{
		ProjectPath: projectRoot,
		RunDir:      runDir,
		TicketRef:   spec.TicketRef,
	})
	if err != nil {
		t.Fatalf("MarkLive() error = %v", err)
	}
	recorder := &diskRunRecorder{
		dir:      runDir,
		writer:   runrecord.NewWriter(runDir),
		runState: newRunState(spec),
		marker:   &marker,
	}

	if got := recorder.failOpen(metadataErr); !errors.Is(got, metadataErr) {
		t.Fatalf("failOpen() error = %v, want %v", got, metadataErr)
	}
	state, err := runrecord.Read(runrecord.Path(runDir))
	if err != nil {
		t.Fatalf("read failed run state: %v", err)
	}
	if state.Status != runrecord.Failed || state.Activity != "" || state.Question != "" || state.EndedAt == nil {
		t.Fatalf("failed run state = %+v, want failed with no activity/question and an end time", state)
	}
	runs, err := sylHome.LiveRuns()
	if err != nil {
		t.Fatalf("LiveRuns() error = %v", err)
	}
	if len(runs) != 0 {
		t.Fatalf("live runs after failOpen() = %d, want 0", len(runs))
	}
}

type staticImplementGit struct {
	branchPoint string
	diff        string
}

type implementRunGit struct {
	branchSetupGit
}

func (g *implementRunGit) Run(ctx context.Context, args ...string) (string, error) {
	switch strings.Join(args, " ") {
	case "diff abc123":
		return "diff --git a/change.txt b/change.txt\n+implemented\n", nil
	case "diff --stat abc123":
		return " change.txt | 1 +\n", nil
	default:
		return g.branchSetupGit.Run(ctx, args...)
	}
}

type capturingImplementAdapter struct {
	request     harness.Request
	response    string
	runCalls    int
	resumeCalls int
}

func (a *capturingImplementAdapter) Run(_ context.Context, request harness.Request) (harness.Stream, error) {
	a.runCalls++
	a.request = request
	return scriptedConversationStream{events: []harness.Event{
		{Type: harness.EventSession, SessionID: "implement-session"},
		{Type: harness.EventAssistantText, Text: a.response},
	}}, nil
}

func (a *capturingImplementAdapter) Resume(context.Context, string, harness.Request) (harness.Stream, error) {
	a.resumeCalls++
	return nil, errors.New("unexpected harness resume")
}

func (*capturingImplementAdapter) Attach(context.Context, harness.Request) error {
	return errors.New("unexpected harness attach")
}

func (*capturingImplementAdapter) AttachSession(context.Context, string, harness.Request) error {
	return errors.New("unexpected harness session attach")
}

func (g staticImplementGit) Run(_ context.Context, args ...string) (string, error) {
	if len(args) == 4 && args[0] == "ls-tree" && args[2] == "--" && args[3] == "scripts/quality.sh" {
		return "", nil
	}
	switch strings.Join(args, " ") {
	case "rev-parse HEAD":
		return g.branchPoint, nil
	case "diff " + g.branchPoint:
		return g.diff, nil
	case "ls-files --others --exclude-standard -z":
		return "", nil
	default:
		return "", fmt.Errorf("unexpected git command %q", strings.Join(args, " "))
	}
}

func TestRecordImplementReviewFeedKeepsRunRecordAndWorktreeCopy(t *testing.T) {
	origin := t.TempDir()
	worktree := t.TempDir()
	recorder, err := openDiskRecorder(origin, RunSpec{Kind: runrecord.Implement, TicketRef: "#278", WorkRoot: worktree})
	if err != nil {
		t.Fatal(err)
	}
	path, err := recordImplementReviewFeedAt(recorder, worktree, 2, 1, "Declined nit: documented reason.")
	if err != nil {
		t.Fatal(err)
	}
	originPath := filepath.Join(recorder.dir, "iteration-02-implement-turn-01.feed")
	if !strings.HasPrefix(path, worktree+string(filepath.Separator)) {
		t.Fatalf("review feed path = %q, want path under Worktree %q", path, worktree)
	}
	for _, feedPath := range []string{originPath, path} {
		contents, err := os.ReadFile(feedPath)
		if err != nil || string(contents) != "Declined nit: documented reason." {
			t.Fatalf("read feed %q = (%q, %v)", feedPath, contents, err)
		}
	}
}
