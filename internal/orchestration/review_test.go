package orchestration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/harness"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/sylhome"
	"github.com/igorrochap/syl/internal/testutil"
	"github.com/igorrochap/syl/internal/tracker"
	"github.com/igorrochap/syl/internal/verdict"
)

func TestFormatVerdictRoundTripsWithAndWithoutFindings(t *testing.T) {
	tests := []struct {
		name         string
		verdict      verdict.Verdict
		wantSentinel bool
	}{
		{
			name:         "without findings",
			wantSentinel: true,
			verdict: verdict.Verdict{
				Status:  verdict.Approve,
				Summary: "Ready",
			},
		},
		{
			name: "with findings",
			verdict: verdict.Verdict{
				Status:  verdict.Revise,
				Summary: "Fix the remaining issue",
				Findings: []verdict.Finding{
					{Kind: verdict.Blocking, Location: "review.go:42", Issue: "Handle the error."},
					{Kind: verdict.Nit, Location: "review_test.go:10", Issue: "Keep the test focused."},
				},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			formatted := formatVerdict(test.verdict)
			if test.wantSentinel && !strings.Contains(formatted, "- (none)") {
				t.Fatalf("formatVerdict() = %q, want the no-findings sentinel", formatted)
			}
			parsed, err := verdict.Parse(formatted)
			if err != nil {
				t.Fatalf("verdict.Parse() error = %v", err)
			}
			if !reflect.DeepEqual(parsed, test.verdict) {
				t.Fatalf("parsed verdict = %#v, want %#v", parsed, test.verdict)
			}
		})
	}
}

func TestWriteParsedEventReportsToolSeparatorErrors(t *testing.T) {
	output := &separatorFailingWriter{}
	if err := writeParsedEvent(output, harness.Event{Type: harness.EventAssistantText, Text: "prose"}); err != nil {
		t.Fatalf("writeParsedEvent(assistant) error = %v", err)
	}

	err := writeParsedEvent(output, harness.Event{Type: harness.EventToolUse, ToolName: "Bash"})
	if err == nil || !strings.Contains(err.Error(), "separate tool output") {
		t.Fatalf("writeParsedEvent(tool) error = %v, want separator failure", err)
	}
}

func TestOutputAtLineStartHandlesWriterShapes(t *testing.T) {
	var buffer bytes.Buffer
	if !outputAtLineStart(&buffer) {
		t.Fatal("outputAtLineStart(empty bytes.Buffer) = false, want true")
	}
	if !outputAtLineStart(io.Discard) {
		t.Fatal("outputAtLineStart(io.Discard) = false, want true")
	}
	if !bytesAtLineStart(nil) {
		t.Fatal("bytesAtLineStart(nil) = false, want true")
	}
}

func TestCompleteStandaloneReviewSeparatesRenderedVerdictFromStreamedProse(t *testing.T) {
	var output strings.Builder
	recorder := newMemoryRunRecorder()
	output.WriteString("Reviewer prose.")

	err := completeStandaloneReview(context.Background(), ReviewOptions{
		OriginRoot: t.TempDir(),
		ProjectConfig: config.Config{
			Tracker: config.TrackerConfig{Reviews: config.TrackerLocal},
		},
		Output: &output,
	}, reviewPreparation{
		branchPoint: "HEAD",
		recorder:    recorder,
		runState:    newRunStateTracker(recorder, newRunState(RunSpec{Kind: runrecord.Review, MaxIterations: 1})),
	}, standaloneReviewRun{
		review: ReviewExecution{
			Verdict: verdict.Verdict{Status: verdict.Approve, Summary: "Ready"},
		},
	})
	if err != nil {
		t.Fatalf("completeStandaloneReview() error = %v", err)
	}

	want := "Reviewer prose.\nVERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n- (none)\n"
	if output.String() != want {
		t.Fatalf("standalone review output = %q, want %q", output.String(), want)
	}
}

func TestRunReviewSeparatesRenderedVerdictForOpaqueOutputWriter(t *testing.T) {
	root := t.TempDir()
	git := &reviewDiffGit{responses: map[string]reviewDiffResponse{
		"rev-parse HEAD":                          {output: "branch-point\n"},
		"diff branch-point":                       {output: "diff --git a/change.txt b/change.txt\n+reviewed\n"},
		"ls-files --others --exclude-standard -z": {},
	}}
	output := &opaqueReviewWriter{}

	err := RunReview(context.Background(), ReviewOptions{
		OriginRoot: root,
		WorkRoot:   root,
		OpenRun:    NewDiskRunOpener(root, sylhome.Dir{}, io.Discard),
		ProjectConfig: config.Config{
			Tracker: config.TrackerConfig{Reviews: config.TrackerLocal},
			Roles: config.RolesConfig{Review: config.RoleConfig{
				Harness: config.HarnessClaude,
			}},
		},
		Adapter: &capturingReviewAdapter{events: []harness.Event{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: "Reviewer prose.\nVERDICT: approve\nSUMMARY: Ready\nFINDINGS:"},
		}},
		Input:   strings.NewReader(""),
		Output:  output,
		Verbose: true,
		Git:     git,
	})
	if err != nil {
		t.Fatalf("RunReview() error = %v, want nil", err)
	}

	got := output.value.String()
	for _, want := range []string{"starting reviewing", "Reviewer prose.", "finished reviewing — completed (", "VERDICT: approve", "SUMMARY: Ready"} {
		if !strings.Contains(got, want) {
			t.Fatalf("standalone review output = %q, want %q", got, want)
		}
	}
	if strings.Contains(got, "1/1 — reviewing") {
		t.Fatalf("standalone review output = %q, want no iteration prefix", got)
	}
}

type opaqueReviewWriter struct {
	value bytes.Buffer
}

func (w *opaqueReviewWriter) Write(p []byte) (int, error) {
	return w.value.Write(p)
}

type separatorFailingWriter struct {
	value         bytes.Buffer
	failOnVerdict bool
}

func (w *separatorFailingWriter) Write(p []byte) (int, error) {
	if (!w.failOnVerdict && string(p) == "\n") || (w.failOnVerdict && strings.Contains(string(p), "VERDICT:")) {
		return 0, errors.New("separator write failed")
	}
	return w.value.Write(p)
}

func (w *separatorFailingWriter) String() string {
	return w.value.String()
}

func TestFormatRemoteReviewCommentPreservesBody(t *testing.T) {
	got := formatRemoteReviewComment(verdict.Verdict{
		Status:  verdict.Approve,
		Summary: "Ready",
		Findings: []verdict.Finding{
			{Kind: verdict.Blocking, Location: "internal/config/config.go:42", Issue: "Use the remote predicate."},
		},
	})
	want := "## Review verdict\n\n```text\nVERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n- [blocking] internal/config/config.go:42 — Use the remote predicate.\n```\n"
	if got != want {
		t.Fatalf("formatRemoteReviewComment() = %q, want %q", got, want)
	}
}

func TestRunReviewPostsRemoteReviewComment(t *testing.T) {
	root := t.TempDir()
	git := &reviewDiffGit{responses: map[string]reviewDiffResponse{
		"rev-parse HEAD":                          {output: "branch-point\n"},
		"diff branch-point":                       {output: "diff --git a/change.txt b/change.txt\n+reviewed\n"},
		"ls-files --others --exclude-standard -z": {},
	}}
	reviewTracker := &recordingReviewTracker{}
	ticket := tracker.Ticket{Number: 42}

	err := RunReview(context.Background(), ReviewOptions{
		OriginRoot: root,
		OpenRun:    NewDiskRunOpener(root, sylhome.Dir{}, io.Discard),
		ProjectConfig: config.Config{
			Tracker: config.TrackerConfig{Issues: config.TrackerGitHub, Reviews: config.TrackerGitHub},
			Roles:   config.RolesConfig{Review: config.RoleConfig{Harness: config.HarnessClaude}},
		},
		ReviewTracker: reviewTracker,
		Ticket:        &ticket,
		TicketRef:     "#42",
		Adapter:       &capturingReviewAdapter{},
		Input:         strings.NewReader(""),
		Output:        &strings.Builder{},
		Git:           git,
	})
	if err != nil {
		t.Fatalf("RunReview() error = %v, want nil", err)
	}
	want := "## Review verdict\n\n```text\nVERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n- (none)\n```\n"
	if reviewTracker.comment != want {
		t.Fatalf("review Tracker comment = %q, want %q", reviewTracker.comment, want)
	}
}

func TestRunReviewRejectsMismatchedRemoteReviewTrackerBeforeReviewerRuns(t *testing.T) {
	adapterRan := false
	adapter := &capturingReviewAdapter{runHook: func() { adapterRan = true }}
	ticket := tracker.Ticket{Number: 1}
	err := RunReview(context.Background(), ReviewOptions{
		ProjectConfig: config.Config{
			Tracker: config.TrackerConfig{Issues: config.TrackerLocal, Reviews: config.TrackerGitHub},
		},
		ReviewTracker: &recordingReviewTracker{},
		Ticket:        &ticket,
		Adapter:       adapter,
	})
	if err == nil || !strings.Contains(err.Error(), "must match Issues Tracker") {
		t.Fatalf("RunReview() error = %v, want mismatched Tracker rejection", err)
	}
	if adapterRan {
		t.Fatal("reviewer ran with mismatched issue and Review log Trackers")
	}
}

func TestRunReviewChecksFindingLocationBeforeShowingAndRecordingVerdict(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "example.go"), []byte("package example\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git := &reviewDiffGit{responses: map[string]reviewDiffResponse{
		"rev-parse HEAD":                          {output: "branch-point\n"},
		"diff branch-point":                       {output: "diff --git a/example.go b/example.go\n+package example\n"},
		"ls-files --others --exclude-standard -z": {},
	}}
	remote := &recordingReviewTracker{}
	ticket := tracker.Ticket{Number: 42}
	var output strings.Builder
	adapter := &capturingReviewAdapter{events: []harness.Event{
		{Type: harness.EventSession, SessionID: "review-session"},
		{Type: harness.EventAssistantText, Text: "VERDICT: revise\nSUMMARY: Fix the issue.\nFINDINGS:\n- [blocking] example.go:2 — Fix this line.\n"},
	}}

	err := RunReview(context.Background(), ReviewOptions{
		OriginRoot: root,
		WorkRoot:   root,
		OpenRun:    NewDiskRunOpener(root, sylhome.Dir{}, io.Discard),
		ProjectConfig: config.Config{
			Tracker: config.TrackerConfig{Issues: config.TrackerGitHub, Reviews: config.TrackerGitHub},
			Roles:   config.RolesConfig{Review: config.RoleConfig{Harness: config.HarnessClaude}},
		},
		ReviewTracker: remote,
		Ticket:        &ticket,
		TicketRef:     "#42",
		Adapter:       adapter,
		Input:         strings.NewReader(""),
		Output:        &output,
		Git:           git,
	})
	if !errors.Is(err, ErrReviewNeedsRevision) {
		t.Fatalf("RunReview() error = %v, want revise verdict", err)
	}
	const checkedLocation = "example.go (location unverified)"
	if strings.Contains(remote.comment, "example.go:2") || !strings.Contains(remote.comment, checkedLocation) {
		t.Fatalf("remote verdict = %q, want checked finding location", remote.comment)
	}
	if strings.Contains(output.String(), "example.go:2") || !strings.Contains(output.String(), checkedLocation) {
		t.Fatalf("terminal review output = %q, want checked finding location", output.String())
	}
	runDirs, err := runrecord.NewReader(nil).Directories(root)
	if err != nil || len(runDirs) != 1 {
		t.Fatalf("Run directories = %v, error = %v, want one Run", runDirs, err)
	}
	verdictContents, err := os.ReadFile(filepath.Join(runDirs[0], "verdict.txt"))
	if err != nil {
		t.Fatalf("read verdict.txt: %v", err)
	}
	if strings.Contains(string(verdictContents), "example.go:2") || !strings.Contains(string(verdictContents), checkedLocation) {
		t.Fatalf("verdict.txt = %q, want checked finding location", verdictContents)
	}
}

func TestRunReviewPassesAdditionalContextToHarness(t *testing.T) {
	root := t.TempDir()
	adapter := &capturingReviewAdapter{}
	git := &reviewDiffGit{responses: map[string]reviewDiffResponse{
		"rev-parse HEAD":                          {output: "branch-point\n"},
		"diff branch-point":                       {output: "diff --git a/change.txt b/change.txt\n+reviewed\n"},
		"ls-files --others --exclude-standard -z": {},
	}}
	ticket := tracker.Ticket{Number: 42, Title: "Parser review", Body: "Only review the parser behavior."}
	var output strings.Builder

	err := RunReview(context.Background(), ReviewOptions{
		OriginRoot: root,
		WorkRoot:   root,
		OpenRun:    NewDiskRunOpener(root, sylhome.Dir{}, io.Discard),
		ProjectConfig: config.Config{
			Tracker: config.TrackerConfig{Reviews: config.TrackerLocal},
			Roles: config.RolesConfig{Review: config.RoleConfig{
				Harness:     config.HarnessClaude,
				Model:       "claude-sonnet-5",
				Effort:      config.EffortMedium,
				SandboxMode: config.SandboxModeWorkspaceWrite,
			}},
		},
		Ticket:    &ticket,
		TicketRef: "#42",
		Context:   "  only the parser changes matter  ",
		Adapter:   adapter,
		Input:     strings.NewReader(""),
		Output:    &output,
		Git:       git,
		IdentificationBanner: func() error {
			return nil
		},
	})
	if err != nil {
		t.Fatalf("RunReview() error = %v, want nil", err)
	}
	if adapter.request.SandboxMode != config.SandboxModeWorkspaceWrite {
		t.Fatalf("review sandbox = %q, want workspace-write", adapter.request.SandboxMode)
	}
	if !strings.Contains(adapter.request.Prompt, "## Additional context supplied by the user for this run\n\nonly the parser changes matter") {
		t.Fatalf("harness prompt = %q, want trimmed additional context", adapter.request.Prompt)
	}
}

func TestRunReviewValidatesOptions(t *testing.T) {
	tests := []struct {
		name    string
		options ReviewOptions
		wantErr string
	}{
		{
			name: "raw and verbose",
			options: ReviewOptions{
				Raw: true, Verbose: true, Adapter: &capturingReviewAdapter{},
			},
			wantErr: "review: --raw and --verbose are mutually exclusive",
		},
		{
			name: "missing adapter",
			options: ReviewOptions{
				ProjectConfig: config.Config{Roles: config.RolesConfig{Review: config.RoleConfig{Harness: config.HarnessClaude}}},
			},
			wantErr: `review harness "claude" is not configured`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := RunReview(context.Background(), test.options)
			if err == nil || err.Error() != test.wantErr {
				t.Fatalf("RunReview() error = %v, want %q", err, test.wantErr)
			}
		})
	}
}

func TestRunReviewSavesUnparseableReviewArtifacts(t *testing.T) {
	root := t.TempDir()
	git := &reviewDiffGit{responses: map[string]reviewDiffResponse{
		"rev-parse HEAD":                          {output: "branch-point\n"},
		"diff branch-point":                       {output: "diff --git a/change.txt b/change.txt\n+reviewed\n"},
		"ls-files --others --exclude-standard -z": {},
	}}
	var output strings.Builder

	err := RunReview(context.Background(), ReviewOptions{
		OriginRoot: root,
		WorkRoot:   root,
		OpenRun:    NewDiskRunOpener(root, sylhome.Dir{}, &output),
		ProjectConfig: config.Config{
			Tracker: config.TrackerConfig{Reviews: config.TrackerLocal},
			Roles:   config.RolesConfig{Review: config.RoleConfig{Harness: config.HarnessClaude}},
		},
		Adapter: &unparseableReviewAdapter{
			first: []harness.Event{
				{Type: harness.EventSession, SessionID: "review-session"},
				{Type: harness.EventAssistantText, Text: "missing verdict"},
			},
			retry: []harness.Event{
				{Type: harness.EventSession, SessionID: "review-session"},
				{Type: harness.EventAssistantText, Text: "still missing verdict"},
			},
		},
		Input:  strings.NewReader(""),
		Output: &output,
		Git:    git,
	})
	if err == nil || !strings.Contains(err.Error(), "reviewer produced no parseable verdict") {
		t.Fatalf("RunReview() error = %v, want unparseable-verdict failure", err)
	}
}

func TestRunReviewHarnessFailureReportsTranscriptTailAndPaths(t *testing.T) {
	root := t.TempDir()
	transcriptPath := "/sessions/standalone-review.jsonl"
	git := &reviewDiffGit{responses: map[string]reviewDiffResponse{
		"rev-parse HEAD":                          {output: "branch-point\n"},
		"diff branch-point":                       {output: "diff --git a/change.txt b/change.txt\n+reviewed\n"},
		"ls-files --others --exclude-standard -z": {},
	}}
	adapter := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "standalone-review"},
			{Type: harness.EventAssistantText, Text: "Standalone reviewer partial response."},
			{Type: harness.EventResult, Text: "fake standalone reviewer exploded", IsError: true},
		}},
		transcriptPaths: map[string]string{"standalone-review": transcriptPath},
	}

	err := RunReview(context.Background(), ReviewOptions{
		OriginRoot: root,
		WorkRoot:   root,
		OpenRun:    NewDiskRunOpener(root, sylhome.Dir{}, io.Discard),
		ProjectConfig: config.Config{
			Tracker: config.TrackerConfig{Reviews: config.TrackerLocal},
			Roles:   config.RolesConfig{Review: config.RoleConfig{Harness: config.HarnessClaude}},
		},
		Adapter: adapter,
		Input:   strings.NewReader(""),
		Output:  io.Discard,
		Git:     git,
	})
	if err == nil {
		t.Fatal("RunReview() error = nil, want harness failure")
	}
	for _, want := range []string{
		"fake standalone reviewer exploded",
		"Failure transcript (last 20 lines):\nStandalone reviewer partial response.",
		"Session transcript: " + transcriptPath,
		"Run directory: " + filepath.Dir(onlyRunStatePath(t, root)),
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("RunReview() error = %q, want %q", err, want)
		}
	}
}

func TestRunImplementReviewFailureSavesUnparseableExecution(t *testing.T) {
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	root := t.TempDir()
	options := ImplementOptions{
		OriginRoot: root, WorkRoot: root,
		OpenRun: func(RunSpec) (RunRecorder, error) { return recorder, nil },
		ProjectConfig: config.Config{Roles: config.RolesConfig{
			Implement: config.RoleConfig{Harness: config.HarnessCodex},
			Review:    config.RoleConfig{Harness: config.HarnessClaude},
		}, Loop: config.LoopConfig{MaxIterations: 1}},
		IssueTracker: branchSetupTracker{}, Ticket: tracker.Ticket{Number: 42},
		Implementer: &capturingImplementAdapter{response: "implementation complete"},
		Reviewer: &unparseableReviewAdapter{
			first: []harness.Event{
				{Type: harness.EventSession, SessionID: "review-session"},
				{Type: harness.EventAssistantText, Text: "partial review feed"},
			},
			retry: []harness.Event{
				{Type: harness.EventSession, SessionID: "review-session"},
				{Type: harness.EventAssistantText, Text: "partial review feed"},
			},
		},
		Git: &implementRunGit{}, OriginGit: &implementRunGit{}, Input: strings.NewReader(""), Output: io.Discard,
	}
	err := RunImplement(context.Background(), options)
	if err == nil || !strings.Contains(err.Error(), "full review transcript saved in run artifacts directory") {
		t.Fatalf("RunImplement() error = %v, want saved transcript location", err)
	}
	if got := recorder.files[artifactFilename(reviewFeedArtifact, 1)]; got != "partial review feed\npartial review feed\n" {
		t.Fatalf("saved review feed = %q, want partial review feed", got)
	}
	if got := recorder.files[artifactFilename(reviewTranscriptArtifact, 1)]; got != "partial review feed\npartial review feed" {
		t.Fatalf("saved review transcript = %q, want partial review feed", got)
	}
	if len(recorder.sessions) != 2 || !strings.Contains(strings.Join(recorder.sessions, "\n"), "review-session") {
		t.Fatalf("recorded sessions = %v, want review-session", recorder.sessions)
	}
}

func TestRunImplementReviewUsageUsesClaudeConfigDir(t *testing.T) {
	projectRoot := t.TempDir()
	configDir := t.TempDir()
	sessionID := "review-config-session"
	transcriptPath := filepath.Join(configDir, "projects", testutil.ClaudeProjectSlug(projectRoot), sessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcriptPath), 0o755); err != nil {
		t.Fatal(err)
	}
	contents := `{"type":"assistant","timestamp":"2026-08-20T12:00:05Z","message":{"id":"review-message","role":"assistant","usage":{"input_tokens":10,"output_tokens":2}}}` + "\n"
	if err := os.WriteFile(transcriptPath, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	options := ImplementOptions{
		ClaudeConfigDir: configDir, OriginRoot: projectRoot, WorkRoot: projectRoot,
		OpenRun: func(RunSpec) (RunRecorder, error) { return recorder, nil },
		ProjectConfig: config.Config{Roles: config.RolesConfig{
			Implement: config.RoleConfig{Harness: config.HarnessClaude},
			Review:    config.RoleConfig{Harness: config.HarnessClaude},
		}, Loop: config.LoopConfig{MaxIterations: 1}},
		IssueTracker: branchSetupTracker{}, Ticket: tracker.Ticket{Number: 42},
		Implementer: &capturingImplementAdapter{response: "implementation complete"},
		Reviewer: &capturingReviewAdapter{events: []harness.Event{
			{Type: harness.EventSession, SessionID: sessionID},
			{Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"},
		}, runHook: func() {
			contents := fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"id":"review-message","role":"assistant","usage":{"input_tokens":10,"output_tokens":2}}}`+"\n", time.Now().UTC().Format(time.RFC3339Nano))
			if err := os.WriteFile(transcriptPath, []byte(contents), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		Git: &implementRunGit{}, OriginGit: &implementRunGit{}, Input: strings.NewReader(""), Output: io.Discard,
	}
	if err := RunImplement(context.Background(), options); err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}
	if len(recorder.usage) != 2 || !recorder.usage[1].Tracked {
		t.Fatalf("successful reviewer usage = %#v, want tracked alternate-root usage", recorder.usage)
	}
	if recorder.usage[1].Metrics == nil || recorder.usage[1].Metrics.InputTokens != 10 {
		t.Fatalf("review usage = %#v, want tracked alternate-root usage", recorder.usage[1])
	}
	now := time.Now()
	implementerUsage := implementImplementerTurn(implementIterationsParams{
		claudeConfigDir: configDir, workRoot: projectRoot,
		projectConfig: config.Config{Roles: config.RolesConfig{
			Implement: config.RoleConfig{Harness: config.HarnessClaude},
		}},
	}).usageEntry(1, 0, implementExecution{harnessTranscript: harnessTranscript{SessionIDs: []string{sessionID}}},
		now.Add(-time.Second), now.Add(time.Second))
	if !implementerUsage.Tracked || implementerUsage.Metrics == nil || implementerUsage.Metrics.InputTokens != 10 {
		t.Fatalf("implementer usage = %#v, want tracked alternate-root usage", implementerUsage)
	}

	failureRecorder := newMemoryRunRecorder()
	failureRecorder.dir = t.TempDir()
	failureRoot := t.TempDir()
	failureTranscript := filepath.Join(configDir, "projects", testutil.ClaudeProjectSlug(failureRoot), sessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(failureTranscript), 0o755); err != nil {
		t.Fatal(err)
	}
	failureOptions := ImplementOptions{
		ClaudeConfigDir: configDir, OriginRoot: failureRoot, WorkRoot: failureRoot,
		OpenRun: func(RunSpec) (RunRecorder, error) { return failureRecorder, nil },
		ProjectConfig: config.Config{Roles: config.RolesConfig{
			Implement: config.RoleConfig{Harness: config.HarnessClaude},
			Review:    config.RoleConfig{Harness: config.HarnessClaude},
		}, Loop: config.LoopConfig{MaxIterations: 1}},
		IssueTracker: branchSetupTracker{}, Ticket: tracker.Ticket{Number: 42},
		Implementer: &capturingImplementAdapter{response: "implementation complete"},
		Reviewer: &capturingReviewAdapter{
			events: []harness.Event{
				{Type: harness.EventSession, SessionID: sessionID},
				{Type: harness.EventResult, Text: "review failed after usage was emitted", IsError: true},
			},
			runHook: func() {
				failureContents := fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"id":"review-message","role":"assistant","usage":{"input_tokens":10,"output_tokens":2}}}`+"\n", time.Now().UTC().Format(time.RFC3339Nano))
				if err := os.WriteFile(failureTranscript, []byte(failureContents), 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
		Git: &implementRunGit{}, OriginGit: &implementRunGit{}, Input: strings.NewReader(""), Output: io.Discard,
	}
	if err := RunImplement(context.Background(), failureOptions); err == nil {
		t.Fatal("RunImplement() error = nil, want reviewer failure")
	}
	if len(failureRecorder.usage) != 2 || !failureRecorder.usage[1].Tracked || failureRecorder.usage[1].Metrics == nil ||
		failureRecorder.usage[1].Metrics.InputTokens != 10 {
		t.Fatalf("failed review usage = %#v, want tracked usage from alternate config directory", failureRecorder.usage)
	}
}

type reviewUsageGit struct{}

func (reviewUsageGit) Run(context.Context, ...string) (string, error) { return "review-head", nil }

func TestRunImplementReviewFailureReportsArtifactWriteError(t *testing.T) {
	failure := errors.New("review harness failed")
	artifactFailure := errors.New("review artifact unavailable")
	recorder := &failingRoleArtifactRecorder{
		memoryRunRecorder: newMemoryRunRecorder(),
		failAt:            "review-output",
		err:               artifactFailure,
	}
	root := t.TempDir()
	options := ImplementOptions{
		OriginRoot: root, WorkRoot: root,
		OpenRun: func(RunSpec) (RunRecorder, error) { return recorder, nil },
		ProjectConfig: config.Config{Roles: config.RolesConfig{
			Implement: config.RoleConfig{Harness: config.HarnessCodex},
			Review:    config.RoleConfig{Harness: config.HarnessClaude},
		}, Loop: config.LoopConfig{MaxIterations: 1}},
		IssueTracker: branchSetupTracker{}, Ticket: tracker.Ticket{Number: 42},
		Implementer: &capturingImplementAdapter{response: "implementation complete"},
		Reviewer: &failedConversationAdapter{events: []harness.Event{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: "partial reviewer tail"},
		}, err: failure},
		Git: &implementRunGit{}, OriginGit: &implementRunGit{}, Input: strings.NewReader(""), Output: io.Discard,
	}
	err := RunImplement(context.Background(), options)
	if !errors.Is(err, failure) || !strings.Contains(err.Error(), "save partial review artifacts") ||
		!strings.Contains(err.Error(), artifactFailure.Error()) ||
		!strings.Contains(err.Error(), "Failure transcript (last 20 lines):\npartial reviewer tail") {
		t.Fatalf("RunImplement() error = %v, want harness and artifact failures", err)
	}
}

type capturingReviewAdapter struct {
	request harness.Request
	events  []harness.Event
	runHook func()
}

func (a *capturingReviewAdapter) Run(_ context.Context, request harness.Request) (harness.Stream, error) {
	a.request = request
	if a.runHook != nil {
		a.runHook()
	}
	events := a.events
	if events == nil {
		events = []harness.Event{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"},
		}
	}
	return scriptedConversationStream{events: events}, nil
}

func (*capturingReviewAdapter) Resume(context.Context, string, harness.Request) (harness.Stream, error) {
	return nil, nil
}

func (*capturingReviewAdapter) Attach(context.Context, harness.Request) error { return nil }

func (*capturingReviewAdapter) AttachSession(context.Context, string, harness.Request) error {
	return nil
}

type unparseableReviewAdapter struct {
	first []harness.Event
	retry []harness.Event
}

func (a *unparseableReviewAdapter) Run(context.Context, harness.Request) (harness.Stream, error) {
	return scriptedConversationStream{events: a.first}, nil
}

func (a *unparseableReviewAdapter) Resume(context.Context, string, harness.Request) (harness.Stream, error) {
	return scriptedConversationStream{events: a.retry}, nil
}

func (*unparseableReviewAdapter) Attach(context.Context, harness.Request) error { return nil }

func (*unparseableReviewAdapter) AttachSession(context.Context, string, harness.Request) error {
	return nil
}

type recordingReviewTracker struct {
	comment string
}

func (*recordingReviewTracker) Resolve(context.Context, string) (tracker.Ticket, error) {
	return tracker.Ticket{}, nil
}

func (*recordingReviewTracker) List(context.Context) ([]tracker.Ticket, error) {
	return nil, nil
}

func (*recordingReviewTracker) UpdateStatus(context.Context, int, string) error {
	return nil
}

func (t *recordingReviewTracker) AddComment(_ context.Context, _ int, note string) error {
	t.comment = note
	return nil
}

func (*recordingReviewTracker) Create(context.Context, string, string) (tracker.Ticket, error) {
	return tracker.Ticket{}, nil
}

func TestRunReviewSendsProtectedPathsToReviewer(t *testing.T) {
	for _, test := range []struct {
		name      string
		path      string
		protected bool
	}{
		{"default", "scripts/quality.sh", true},
		{"skill", ".agents/skills/review/SKILL.md", true},
		{"configured", ".golangci.yml", true},
		{"ordinary", "source.go", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			adapter := &capturingReviewAdapter{}
			diff := "diff --git a/" + test.path + " b/" + test.path + "\n+change\n"
			git := &reviewDiffGit{responses: map[string]reviewDiffResponse{
				"rev-parse HEAD":                          {output: "branch-point\n"},
				"diff branch-point":                       {output: diff},
				"ls-files --others --exclude-standard -z": {},
			}}
			err := RunReview(context.Background(), ReviewOptions{
				OriginRoot: root, WorkRoot: root, OpenRun: NewDiskRunOpener(root, sylhome.Dir{}, io.Discard),
				ProjectConfig: config.Config{Tracker: config.TrackerConfig{Reviews: config.TrackerLocal}, Gate: config.GateConfig{ProtectedPaths: []string{".golangci.yml"}}},
				Adapter:       adapter, Input: strings.NewReader(""), Output: io.Discard, Git: git,
			})
			if err != nil {
				t.Fatal(err)
			}
			assertProtectedReviewPrompt(t, adapter.request.Prompt, test.path, test.protected)
		})
	}
}

func assertProtectedReviewPrompt(t *testing.T, prompt, path string, protected bool) {
	t.Helper()
	section := "## Protected paths touched by the diff"
	if !protected {
		if strings.Contains(prompt, section) {
			t.Fatalf("unexpected protected section: %s", prompt)
		}
		return
	}
	assertContainsAll(t, prompt, section, "- "+path, "ticket did not request", "[blocking]")
}
