package orchestration

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gitadapter "github.com/igorrochap/syl/internal/adapters/git"
	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/harness"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/tracker"
	"github.com/igorrochap/syl/internal/usage"
	"github.com/igorrochap/syl/internal/verdict"
)

func TestImplementStartsNewTurnAfterRedGateWithinIterationThenReviews(t *testing.T) {
	repo, branchPoint := newGateTestRepo(t, "#!/bin/sh\necho branch-point gate\n", true)
	if err := os.WriteFile(filepath.Join(repo, "scripts", "quality.sh"), []byte("#!/bin/sh\necho working-tree gate\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	activityRecorder := &activityLogRunRecorder{
		memoryRunRecorder: recorder,
		writer:            runrecord.NewWriter(recorder.dir),
	}
	implementer := gateImplementer(3)
	reviewer := gateReviewer("VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n")
	gateRunner := &scriptedGateRunner{
		t: t, recorder: recorder, workRoot: repo, branchPoint: branchPoint,
		results: []GateExecution{
			{ExitStatus: 7, Output: qualitySummary("FAIL")},
			{ExitStatus: 7, Output: qualitySummary("FAIL")},
			{ExitStatus: 0, Output: qualitySummary("PASS")},
		},
		wantScript: "#!/bin/sh\necho branch-point gate\n",
	}
	state := newRunStateTracker(activityRecorder, runrecord.New(runrecord.Implement, "#263", 0, 1, testNow()))
	iterations, final, _, _, err := runImplementIterations(context.Background(), implementIterationsParams{
		git:            gitadapter.ExecGitRunner{Dir: repo},
		workRoot:       repo,
		implementer:    implementer,
		reviewer:       reviewer,
		projectConfig:  gateTestConfig(1),
		ticket:         tracker.Ticket{Number: 263, Title: "Gate attempt", Body: "Fix failures."},
		branchPoint:    branchPoint,
		recorder:       activityRecorder,
		runState:       state,
		gateRunner:     gateRunner,
		output:         io.Discard,
		allowEmptyDiff: true,
	})
	if err != nil {
		t.Fatalf("runImplementIterations() error = %v", err)
	}
	if iterations != 1 || final.Status != verdict.Approve {
		t.Fatalf("result = (%d, %q), want one iteration ending in approve", iterations, final.Status)
	}
	if implementer.runCalls != 1 || len(implementer.resumeCalls) != 2 {
		t.Fatalf("implementer calls = (%d runs, %d resumes), want an initial turn and two Gate attempt turns", implementer.runCalls, len(implementer.resumeCalls))
	}
	if len(reviewer.runRequests) != 1 || gateRunner.calls != 3 {
		t.Fatalf("reviewer calls = %d, Gate calls = %d, want one review after two failed Gate attempts and one passing attempt", len(reviewer.runRequests), gateRunner.calls)
	}
	if len(recorder.states) < 4 || recorder.states[3].Activity != runrecord.Gating {
		t.Fatalf("state during Gate attempt = %#v, want gating", recorder.states)
	}
	var activityLabels []string
	var spanOutcomes []string
	var gateAttempts []int
	for _, event := range recorder.activities {
		if event.Start != nil {
			activityLabels = append(activityLabels, event.Start.Label)
			if event.Start.Activity == runrecord.Gating {
				gateAttempts = append(gateAttempts, event.Start.Attempt)
			}
		}
		if event.End != nil {
			spanOutcomes = append(spanOutcomes, event.End.Outcome)
		}
	}
	if got, want := strings.Join(activityLabels, "|"), "1/1 — implementing|1/1 — running Gates (attempt 1)|1/1 — addressing Gate failure|1/1 — running Gates (attempt 2)|1/1 — addressing Gate failure|1/1 — running Gates (attempt 3)|1/1 — reviewing"; got != want {
		t.Fatalf("Activity labels = %q, want %q", got, want)
	}
	if got, want := strings.Join(spanOutcomes, "|"), "completed|red|completed|red|completed|green|completed"; got != want {
		t.Fatalf("Activity outcomes = %q, want %q", got, want)
	}
	if got, want := fmt.Sprint(gateAttempts), "[1 2 3]"; got != want {
		t.Fatalf("recorded Gate attempt numbers = %s, want %s", got, want)
	}
	gateFailureTranscriptPaths := assertGateFailureTranscripts(t, recorder.activities, func(transcriptPath string) (string, error) {
		contents, exists := recorder.files[transcriptPath]
		if !exists {
			return "", os.ErrNotExist
		}
		return contents, nil
	})
	diskActivities, err := runrecord.ReadActivities(recorder.dir, nil)
	if err != nil {
		t.Fatalf("read activities.jsonl: %v", err)
	}
	diskGateFailurePaths := assertGateFailureTranscripts(t, diskActivities, func(transcriptPath string) (string, error) {
		contents, err := os.ReadFile(filepath.Join(recorder.dir, transcriptPath))
		return string(contents), err
	})
	if strings.Join(gateFailureTranscriptPaths, "\n") != strings.Join(diskGateFailurePaths, "\n") {
		t.Fatalf("memory/disk Gate failure transcript paths = %#v / %#v", gateFailureTranscriptPaths, diskGateFailurePaths)
	}
	gateAttemptPrompt := implementer.resumeCalls[0].prompt
	for _, want := range []string{
		"Failed Gates: tests (FAIL)", "Exit status: 7",
		filepath.Join(recorder.dir, "iteration-01-gate-attempt-01.output.txt"),
		"The reviewer has not run for this Gate attempt",
		"repair every failed Gate", "complete all unfinished work in the ticket",
	} {
		if !strings.Contains(gateAttemptPrompt, want) {
			t.Errorf("Gate attempt prompt = %q, want %q", gateAttemptPrompt, want)
		}
	}
	if strings.Contains(gateAttemptPrompt, "Address the Gate failure and stop") {
		t.Errorf("Gate attempt prompt contains the removed stop instruction: %q", gateAttemptPrompt)
	}
	if strings.Contains(gateAttemptPrompt, "Blocking findings:") ||
		strings.HasPrefix(gateAttemptPrompt, "/implement") || strings.HasPrefix(gateAttemptPrompt, "/fix-review") {
		t.Errorf("Gate attempt prompt has conflicting skill instructions or reviewer findings: %q", gateAttemptPrompt)
	}
	for _, want := range []string{"Continue implementing the ticket", "Ticket: #263", "Title: Gate attempt"} {
		if !strings.Contains(gateAttemptPrompt, want) {
			t.Errorf("Gate attempt prompt = %q, want dedicated ticket instruction %q", gateAttemptPrompt, want)
		}
	}
	greenResultPath := filepath.Join(recorder.dir, "iteration-01-gate-attempt-03.txt")
	if !strings.Contains(reviewer.runRequests[0].Prompt, greenResultPath) {
		t.Errorf("reviewer prompt = %q, want Gate result path %q", reviewer.runRequests[0].Prompt, greenResultPath)
	}
	if !strings.Contains(recorder.files["iteration-01-gate-attempt-01.txt"], "tests: FAIL") ||
		!strings.Contains(recorder.files["iteration-01-gate-attempt-01.output.txt"], "QUALITY GATE") {
		t.Errorf("first Gate attempt was not fully recorded: %#v", recorder.files)
	}
}

func TestIncompleteImplementerTurnsContinueTwiceBeforeGateAndRecordEachTurn(t *testing.T) {
	repo, branchPoint := newGateTestRepo(t, "#!/bin/sh\necho branch-point gate\n", true)
	implementer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "implement-same"},
			{Type: harness.EventAssistantText, Text: "INCOMPLETE:\nfirst remaining task\nEND INCOMPLETE"},
		}},
		resumes: [][]harness.Event{
			{{Type: harness.EventSession, SessionID: "implement-same"}, {Type: harness.EventAssistantText, Text: "INCOMPLETE:\nsecond remaining task\nEND INCOMPLETE"}},
			{{Type: harness.EventSession, SessionID: "implement-same"}, {Type: harness.EventAssistantText, Text: "INCOMPLETE:\nthird remaining task\nEND INCOMPLETE"}},
		},
	}
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	gateRunner := &scriptedGateRunner{t: t, recorder: recorder, workRoot: repo, branchPoint: branchPoint, results: []GateExecution{{ExitStatus: 0, Output: qualitySummary("PASS")}}, wantScript: "#!/bin/sh\necho branch-point gate\n"}
	reviewer := gateReviewer("VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n")
	iterations, final, _, _, err := runImplementIterations(context.Background(), implementIterationsParams{
		git: gitadapter.ExecGitRunner{Dir: repo}, workRoot: repo, implementer: implementer, reviewer: reviewer,
		projectConfig: gateTestConfig(1), ticket: tracker.Ticket{Number: 404, Title: "Continue", Body: "Complete ticket."},
		branchPoint: branchPoint, recorder: recorder, gateRunner: gateRunner, output: io.Discard,
	})
	if err != nil || final.Status != verdict.Approve {
		t.Fatalf("runImplementIterations() = (%q, %v), want approve", final.Status, err)
	}
	if implementer.runCalls != 1 || len(implementer.resumeCalls) != 2 || gateRunner.calls != 1 {
		t.Fatalf("runs=%d resumes=%d Gates=%d, want one initial turn, two continuations, then one Gate", implementer.runCalls, len(implementer.resumeCalls), gateRunner.calls)
	}
	if iterations != 1 {
		t.Fatalf("iterations = %d, want one iteration despite two continuation turns", iterations)
	}
	for index, call := range implementer.resumeCalls {
		if call.sessionID != "implement-same" || !strings.Contains(call.prompt, []string{"first remaining task", "second remaining task"}[index]) || !strings.Contains(call.prompt, "complete it") {
			t.Errorf("continuation %d = %#v, want same session and remaining work", index+1, call)
		}
	}
	for _, test := range []struct {
		name string
		want string
	}{
		{name: "iteration-01-implement-continuation-01.transcript", want: "second remaining task"},
		{name: "iteration-01-implement-continuation-02.transcript", want: "third remaining task"},
	} {
		if !strings.Contains(recorder.files[test.name], test.want) {
			t.Errorf("continuation transcript %s = %q, want %q", test.name, recorder.files[test.name], test.want)
		}
	}
	implementerUsageEntries := 0
	for _, entry := range recorder.usage {
		if entry.Role == implementRole {
			implementerUsageEntries++
		}
	}
	if implementerUsageEntries != 3 {
		t.Fatalf("implementer usage entries = %d, want one for each implementer turn", implementerUsageEntries)
	}
	var usageTurns []int
	for _, entry := range recorder.usage {
		if entry.Role == implementRole && entry.Turn > 0 {
			usageTurns = append(usageTurns, entry.Turn)
		}
	}
	if fmt.Sprint(usageTurns) != "[1 2]" {
		t.Fatalf("continuation usage turn IDs = %v, want [1 2]", usageTurns)
	}
	continuationLabels := 0
	for _, event := range recorder.activities {
		if event.Start != nil && strings.Contains(event.Start.Label, "continuing implementation") {
			continuationLabels++
		}
	}
	if continuationLabels != 2 {
		t.Fatalf("continuation Activity labels = %d, want 2", continuationLabels)
	}
}

func TestIncompleteTurnWithoutSessionRunsGateWithoutContinuation(t *testing.T) {
	repo, branchPoint := newGateTestRepo(t, "#!/bin/sh\necho branch-point gate\n", true)
	implementer := &scriptedConversationAdapter{runs: [][]harness.Event{{
		{Type: harness.EventAssistantText, Text: "INCOMPLETE:\nfinish work\nEND INCOMPLETE"},
	}}}
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	gateRunner := &scriptedGateRunner{t: t, recorder: recorder, workRoot: repo, branchPoint: branchPoint, results: []GateExecution{{ExitStatus: 0, Output: qualitySummary("PASS")}}, wantScript: "#!/bin/sh\necho branch-point gate\n"}
	_, final, _, _, err := runImplementIterations(context.Background(), implementIterationsParams{
		git: gitadapter.ExecGitRunner{Dir: repo}, workRoot: repo, implementer: implementer,
		reviewer: gateReviewer("VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"), projectConfig: gateTestConfig(1),
		ticket: tracker.Ticket{Number: 404, Title: "Continue"}, branchPoint: branchPoint,
		recorder: recorder, gateRunner: gateRunner, output: io.Discard,
	})
	if err != nil || final.Status != verdict.Approve {
		t.Fatalf("runImplementIterations() = (%q, %v), want approve", final.Status, err)
	}
	if len(implementer.resumeCalls) != 0 || gateRunner.calls != 1 {
		t.Fatalf("resumes=%d Gates=%d, want no continuation and one Gate", len(implementer.resumeCalls), gateRunner.calls)
	}
}

func TestRedGateStartsAnotherPairOfContinuationTurns(t *testing.T) {
	repo, branchPoint := newGateTestRepo(t, "#!/bin/sh\necho branch-point gate\n", true)
	implementer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{{Type: harness.EventSession, SessionID: "implement-same"}, {Type: harness.EventAssistantText, Text: "INCOMPLETE:\nfirst task\nEND INCOMPLETE"}}},
		resumes: [][]harness.Event{
			{{Type: harness.EventSession, SessionID: "implement-same"}, {Type: harness.EventAssistantText, Text: "first task done"}},
			{{Type: harness.EventSession, SessionID: "implement-same"}, {Type: harness.EventAssistantText, Text: "INCOMPLETE:\nrepair Gate failure\nEND INCOMPLETE"}},
			{{Type: harness.EventSession, SessionID: "implement-same"}, {Type: harness.EventAssistantText, Text: "INCOMPLETE:\nfinish second Gate repair\nEND INCOMPLETE"}},
			{{Type: harness.EventSession, SessionID: "implement-same"}, {Type: harness.EventAssistantText, Text: "Gate repair done"}},
		},
	}
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	gateRunner := &scriptedGateRunner{t: t, recorder: recorder, workRoot: repo, branchPoint: branchPoint, results: []GateExecution{
		{ExitStatus: 1, Output: qualitySummary("FAIL")}, {ExitStatus: 0, Output: qualitySummary("PASS")},
	}, wantScript: "#!/bin/sh\necho branch-point gate\n"}
	_, final, _, _, err := runImplementIterations(context.Background(), implementIterationsParams{
		git: gitadapter.ExecGitRunner{Dir: repo}, workRoot: repo, implementer: implementer,
		reviewer: gateReviewer("VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"), projectConfig: gateTestConfig(1),
		ticket: tracker.Ticket{Number: 404, Title: "Continue"}, branchPoint: branchPoint,
		recorder: recorder, gateRunner: gateRunner, output: io.Discard,
	})
	if err != nil || final.Status != verdict.Approve {
		t.Fatalf("runImplementIterations() = (%q, %v), want approve", final.Status, err)
	}
	if len(implementer.resumeCalls) != 4 || gateRunner.calls != 2 {
		t.Fatalf("resumes=%d Gates=%d, want one continuation before Gate 1 and two before Gate 2", len(implementer.resumeCalls), gateRunner.calls)
	}
	for _, name := range []string{
		"iteration-01-implement-continuation-01.transcript",
		"iteration-01-implement-continuation-03.transcript",
		"iteration-01-implement-continuation-04.transcript",
	} {
		if recorder.files[name] == "" {
			t.Errorf("continuation transcript %s was not retained", name)
		}
	}
	if !strings.Contains(implementer.resumeCalls[2].prompt, "repair Gate failure") {
		t.Fatalf("post-red-Gate continuation prompt = %q, want remaining Gate repair", implementer.resumeCalls[2].prompt)
	}
	if !strings.Contains(implementer.resumeCalls[3].prompt, "finish second Gate repair") {
		t.Fatalf("second post-red-Gate continuation prompt = %q, want second remaining task", implementer.resumeCalls[3].prompt)
	}
	implementerEntries := 0
	continuationTurns := map[int]bool{}
	for _, entry := range recorder.usage {
		if entry.Role != implementRole {
			continue
		}
		implementerEntries++
		if entry.Turn > 0 {
			continuationTurns[entry.Turn] = true
		}
	}
	if implementerEntries != 5 || fmt.Sprint(continuationTurns) != "map[1:true 3:true 4:true 5:true]" {
		t.Fatalf("implementer usage entries=%d turns=%v, want Gate-attempt turns 0 and 3 plus continuation turns 1, 4, and 5", implementerEntries, continuationTurns)
	}
}

func TestRedGateUsageWindowsDoNotCountContinuationTokensTwice(t *testing.T) {
	repo, branchPoint := newGateTestRepo(t, "#!/bin/sh\necho branch-point gate\n", true)
	home := t.TempDir()
	t.Setenv("HOME", home)
	implementer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "implement-same"},
			{Type: harness.EventAssistantText, Text: "INCOMPLETE:\nfinish first work\nEND INCOMPLETE"},
		}},
		resumes: [][]harness.Event{
			{{Type: harness.EventSession, SessionID: "implement-same"}, {Type: harness.EventAssistantText, Text: "first work complete"}},
			{{Type: harness.EventSession, SessionID: "implement-same"}, {Type: harness.EventAssistantText, Text: "Gate repair complete"}},
		},
		runHooks: []func(harness.Request){
			func(harness.Request) { appendCodexRollout(t, home, "implement-same", 10) },
		},
		resumeHooks: []func(harness.Request){
			func(harness.Request) { appendCodexRollout(t, home, "implement-same", 30) },
			func(harness.Request) { appendCodexRollout(t, home, "implement-same", 60) },
		},
	}
	originRoot := t.TempDir()
	recorder, err := openDiskRecorder(originRoot, RunSpec{Kind: runrecord.Implement, TicketRef: "#404", MaxIterations: 1, WorkRoot: repo})
	if err != nil {
		t.Fatalf("open disk recorder: %v", err)
	}
	stateRecorder := newMemoryRunRecorder()
	gateRunner := &scriptedGateRunner{t: t, recorder: stateRecorder, workRoot: repo, branchPoint: branchPoint, results: []GateExecution{
		{ExitStatus: 1, Output: qualitySummary("FAIL")}, {ExitStatus: 0, Output: qualitySummary("PASS")},
	}}
	runState := newRunStateTracker(stateRecorder, runrecord.New(runrecord.Implement, "#404", 1, 1, testNow()))
	_, final, _, _, err := runImplementIterations(context.Background(), implementIterationsParams{
		git: gitadapter.ExecGitRunner{Dir: repo}, workRoot: repo, implementer: implementer,
		reviewer: gateReviewer("VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"), projectConfig: gateTestConfig(1),
		ticket: tracker.Ticket{Number: 404, Title: "Continue"}, branchPoint: branchPoint,
		recorder: recorder, runState: runState, gateRunner: gateRunner, output: io.Discard,
	})
	if err != nil || final.Status != verdict.Approve {
		t.Fatalf("runImplementIterations() = (%q, %v), want approve", final.Status, err)
	}
	artifact, err := usage.ReadArtifact(filepath.Join(recorder.dir, "usage.json"))
	if err != nil {
		t.Fatalf("read disk usage artifact: %v", err)
	}
	got := make(map[int]int64)
	var total int64
	for _, entry := range artifact.Entries {
		if entry.Role != implementRole {
			continue
		}
		if !entry.Tracked || entry.Metrics == nil {
			t.Fatalf("implementer usage turn %d is untracked: %#v", entry.Turn, entry)
		}
		got[entry.Turn] = entry.Metrics.TotalTokens
		total += entry.Metrics.TotalTokens
	}
	if fmt.Sprint(got) != "map[0:11 1:20 3:30]" || total != 61 {
		t.Fatalf("persisted implementer usage = %v (total %d), want per-turn totals 11, 20, 30 and aggregate 61", got, total)
	}
}

func appendCodexRollout(t *testing.T, home, sessionID string, inputTokens int) {
	t.Helper()
	directory := filepath.Join(home, ".codex", "sessions", "2026", "12", "22")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf(`{"timestamp":%q,"payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":%d,"cached_input_tokens":0,"cache_write_input_tokens":0,"output_tokens":1,"reasoning_output_tokens":0,"total_tokens":%d}}}}`+"\n", time.Now().UTC().Format(time.RFC3339Nano), inputTokens, inputTokens+1)
	path := filepath.Join(directory, "rollout-20261222T000000-"+sessionID+".jsonl")
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := file.WriteString(line)
	closeErr := file.Close()
	if writeErr != nil {
		t.Fatal(writeErr)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
}

func TestRecoveryFromGatingRerunsGateBeforeImplementer(t *testing.T) {
	for _, test := range []struct {
		name    string
		results []GateExecution
		wantTry int
	}{
		{name: "gate passes", results: []GateExecution{{Output: qualitySummary("PASS")}}, wantTry: 2},
		{name: "gate stays red", results: []GateExecution{{Output: qualitySummary("FAIL")}, {Output: qualitySummary("PASS")}}, wantTry: 3},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo, branchPoint := newGateTestRepo(t, "#!/bin/sh\necho branch-point gate\n", true)
			recorder := newMemoryRunRecorder()
			recorder.dir = t.TempDir()
			activityRecorder := &activityLogRunRecorder{memoryRunRecorder: recorder, writer: runrecord.NewWriter(recorder.dir)}
			implementer := gateImplementer(2)
			reviewer := gateReviewer("VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n")
			gateRunner := &scriptedGateRunner{
				t: t, recorder: recorder, workRoot: repo, branchPoint: branchPoint,
				results: test.results, wantScript: "#!/bin/sh\necho branch-point gate\n",
			}
			state := newRunStateTracker(activityRecorder, runrecord.New(runrecord.Implement, "#263", 1, 2, testNow()))
			recovery := &RecoveryOptions{
				Predecessor: "predecessor", Iteration: 1, Activity: runrecord.Gating,
				GateAttempt: 1, ImplementSession: "implement-1",
			}
			iterations, final, _, _, err := runImplementIterations(context.Background(), implementIterationsParams{
				git: gitadapter.ExecGitRunner{Dir: repo}, workRoot: repo, implementer: implementer,
				reviewer: reviewer, projectConfig: gateTestConfig(2), ticket: tracker.Ticket{Number: 263},
				branchPoint: branchPoint, recorder: activityRecorder, runState: state,
				gateRunner: gateRunner, output: io.Discard, allowEmptyDiff: true, recovery: recovery,
			})
			if err != nil {
				t.Fatalf("runImplementIterations() error = %v", err)
			}
			if iterations != 1 || final.Status != verdict.Approve {
				t.Fatalf("result = (%d, %q), want iteration 1 approved", iterations, final.Status)
			}
			wantImplementTurns := 0
			if test.wantTry == 3 {
				wantImplementTurns = 1
			}
			if gateRunner.calls != len(test.results) || implementer.runCalls != 0 || len(implementer.resumeCalls) != wantImplementTurns {
				t.Fatalf("Gate calls=%d, implement runs/resumes=%d/%d; want %d, 0/%d", gateRunner.calls, implementer.runCalls, len(implementer.resumeCalls), len(test.results), wantImplementTurns)
			}
			var attempts []int
			for _, event := range activityRecorder.activities {
				if event.Start != nil && event.Start.Activity == runrecord.Gating {
					attempts = append(attempts, event.Start.Attempt)
				}
			}
			if first := attempts[0]; first != 2 {
				t.Fatalf("first Recovery Gate attempt = %d, want 2 (attempts %v)", first, attempts)
			}
			if test.wantTry == 3 && attempts[1] != 3 {
				t.Fatalf("Gate attempts after red Recovery Gate = %v, want [2 3]", attempts)
			}
		})
	}
}

func assertGateFailureTranscripts(
	t *testing.T,
	events []runrecord.ActivityEvent,
	readTranscript func(string) (string, error),
) []string {
	t.Helper()
	var transcriptPaths []string
	for _, event := range events {
		if event.Start == nil || event.Start.Label != "1/1 — addressing Gate failure" {
			continue
		}
		transcriptPath := event.Start.TranscriptPath
		contents, err := readTranscript(transcriptPath)
		if err != nil || contents != "Implementation turn." {
			t.Fatalf("Gate failure span %q transcript path/content = %q/%q, error = %v", event.Start.SpanID, transcriptPath, contents, err)
		}
		transcriptPaths = append(transcriptPaths, transcriptPath)
	}
	if len(transcriptPaths) != 2 || transcriptPaths[0] == transcriptPaths[1] {
		t.Fatalf("Gate failure transcript paths = %#v, want two distinct files", transcriptPaths)
	}
	return transcriptPaths
}

func TestRunImplementPersistsGatingActivityWhileGateRuns(t *testing.T) {
	repo, _, git := newPublicationTestRepository(t)
	branchPoint := addPublicationGate(t, repo, git)
	originRoot := t.TempDir()
	var runDirectory string
	gateRunner := &persistedActivityGateRunner{t: t, runDirectory: &runDirectory, branchPoint: branchPoint}
	options := ImplementOptions{
		OriginRoot: originRoot, WorkRoot: repo,
		OpenRun: func(spec RunSpec) (RunRecorder, error) {
			recorder, err := openDiskRecorder(originRoot, spec)
			if err == nil {
				runDirectory = recorder.dir
			}
			return recorder, err
		},
		ProjectConfig: config.Config{
			Roles: config.RolesConfig{
				Implement: config.RoleConfig{Harness: config.HarnessCodex},
				Review:    config.RoleConfig{Harness: config.HarnessClaude},
			},
			Loop: config.LoopConfig{MaxIterations: 1, MaxGateAttempts: 2},
		},
		IssueTracker: branchSetupTracker{},
		Ticket:       tracker.Ticket{Number: 297, Title: "Deterministic Activity spans"},
		Implementer: &writingImplementAdapter{
			capturingImplementAdapter: &capturingImplementAdapter{response: "Implemented the ticket."},
			root:                      repo,
		},
		Reviewer:   &capturingImplementAdapter{response: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"},
		Git:        git,
		OriginGit:  git,
		Input:      strings.NewReader(""),
		Output:     io.Discard,
		GateRunner: gateRunner,
	}
	if err := RunImplement(context.Background(), options); err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}
	if gateRunner.activity != runrecord.Gating {
		t.Fatalf("Run state during Gate = %q, want gating", gateRunner.activity)
	}
	activities, err := runrecord.ReadActivities(runDirectory, nil)
	if err != nil {
		t.Fatalf("ReadActivities() error = %v", err)
	}
	assertActivitySpanOutcome(t, activities, "1/1 — running Gates (attempt 1)", string(activitySpanGreen))
}

func TestRunImplementReadsBranchPointGateOnceAcrossThreeIterations(t *testing.T) {
	repo, _, git := newPublicationTestRepository(t)
	branchPoint := addPublicationGate(t, repo, git)
	countingGit := &gateScriptReadCountingGit{GitRunner: gitadapter.ExecGitRunner{Dir: repo}, branchPoint: branchPoint}
	originRoot := t.TempDir()
	reviewer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: "VERDICT: revise\nSUMMARY: Continue\nFINDINGS:\n- [blocking] change.txt:1 — continue work\n"},
		}},
		resumes: [][]harness.Event{
			{{Type: harness.EventSession, SessionID: "review-1"}, {Type: harness.EventAssistantText, Text: "VERDICT: revise\nSUMMARY: Continue\nFINDINGS:\n- [blocking] change.txt:1 — continue work\n"}},
			{{Type: harness.EventSession, SessionID: "review-1"}, {Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"}},
		},
	}
	options := ImplementOptions{
		OriginRoot: originRoot, WorkRoot: repo,
		OpenRun: func(spec RunSpec) (RunRecorder, error) { return openDiskRecorder(originRoot, spec) },
		ProjectConfig: config.Config{
			Roles: config.RolesConfig{
				Implement: config.RoleConfig{Harness: config.HarnessCodex},
				Review:    config.RoleConfig{Harness: config.HarnessClaude},
			},
			Loop: config.LoopConfig{MaxIterations: 3, MaxGateAttempts: 1},
		},
		IssueTracker: branchSetupTracker{}, Ticket: tracker.Ticket{Number: 422, Title: "Cache branch-point Gate"},
		Implementer: &writingImplementAdapter{
			capturingImplementAdapter: &capturingImplementAdapter{response: "Implemented the ticket."}, root: repo,
		},
		Reviewer: reviewer, Git: countingGit, OriginGit: countingGit,
		Input: strings.NewReader(""), Output: io.Discard,
		GateRunner: &staticPublicationGateRunner{},
	}
	if err := RunImplement(context.Background(), options); err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}
	if countingGit.scriptReads != 1 {
		t.Fatalf("branch-point Gate script reads = %d, want one across three iterations", countingGit.scriptReads)
	}
	if reviewer.runCalls != 1 || len(reviewer.resumeCalls) != 2 {
		t.Fatalf("reviewer calls = %d runs, %d resumes; want three iterations", reviewer.runCalls, len(reviewer.resumeCalls))
	}
}

type gateScriptReadCountingGit struct {
	GitRunner
	branchPoint string
	scriptReads int
}

func (git *gateScriptReadCountingGit) Run(ctx context.Context, args ...string) (string, error) {
	if len(args) == 2 && args[0] == "show" && args[1] == git.branchPoint+":scripts/quality.sh" {
		git.scriptReads++
	}
	return git.GitRunner.Run(ctx, args...)
}

func TestRunImplementPreservesUsageTurnKeysAcrossGateContinuationAndHandoff(t *testing.T) {
	root, _, git := newPublicationTestRepository(t)
	addPublicationGate(t, root, git)
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	implementer := &scriptedConversationAdapter{
		runs: [][]harness.Event{
			{{Type: harness.EventSession, SessionID: "implement-1"}, {Type: harness.EventAssistantText, Text: "INCOMPLETE:\nfinish the first change\nEND INCOMPLETE"}},
			{{Type: harness.EventSession, SessionID: "implement-2"}, {Type: harness.EventAssistantText, Text: "second iteration complete"}},
		},
		resumes: [][]harness.Event{
			{{Type: harness.EventSession, SessionID: "implement-1"}, {Type: harness.EventAssistantText, Text: "first change complete"}},
			{{Type: harness.EventSession, SessionID: "implement-1"}, {Type: harness.EventAssistantText, Text: "Gate repair complete"}},
		},
		writeHandoff: true,
		runHooks: []func(harness.Request){
			func(harness.Request) {
				if err := os.WriteFile(filepath.Join(root, "change.txt"), []byte("implemented\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	reviewer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: "VERDICT: revise\nSUMMARY: Continue\nFINDINGS:\n- [blocking] change.txt:1 — finish the change\n"},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"},
		}},
	}
	options := ImplementOptions{
		OriginRoot: root, WorkRoot: root,
		OpenRun: func(RunSpec) (RunRecorder, error) { return recorder, nil },
		ProjectConfig: config.Config{
			Roles: config.RolesConfig{Implement: config.RoleConfig{Harness: config.HarnessCodex}, Review: config.RoleConfig{Harness: config.HarnessClaude}},
			Loop:  config.LoopConfig{MaxIterations: 2, MaxGateAttempts: 2, Rollover: config.RolloverIterationBoundary},
		},
		IssueTracker: branchSetupTracker{}, Ticket: tracker.Ticket{Number: 421, Title: "Preserve usage turn keys"},
		Implementer: implementer, Reviewer: reviewer, Git: git, OriginGit: git,
		Input: strings.NewReader(""), Output: io.Discard,
		GateRunner: &staticPublicationGateRunner{results: []GateExecution{
			{ExitStatus: 1, Output: qualitySummary("FAIL")},
			{ExitStatus: 0, Output: qualitySummary("PASS")},
			{ExitStatus: 0, Output: qualitySummary("PASS")},
		}},
	}
	if err := RunImplement(context.Background(), options); err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}
	var got []string
	for _, entry := range recorder.usage {
		if entry.Role == implementRole {
			got = append(got, fmt.Sprintf("%d:%d", entry.Iteration, entry.Turn))
		}
	}
	if want := []string{"1:0", "1:1", "1:3", "1:6", "2:0"}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("implementer usage keys = %v, want %v", got, want)
	}
}

type persistedActivityGateRunner struct {
	t            *testing.T
	runDirectory *string
	branchPoint  string
	activity     runrecord.Activity
}

func (runner *persistedActivityGateRunner) Run(_ context.Context, _ string, _ string, branchPoint string) GateExecution {
	runner.t.Helper()
	if branchPoint != runner.branchPoint {
		runner.t.Fatalf("Gate branch point = %q, want %q", branchPoint, runner.branchPoint)
	}
	state, err := runrecord.Read(runrecord.Path(*runner.runDirectory))
	if err != nil {
		runner.t.Fatalf("read Run state during Gate: %v", err)
	}
	runner.activity = state.Activity
	return GateExecution{Output: qualitySummary("PASS")}
}

func TestImplementUsesGateExitStatusWhenSummaryIsUnavailable(t *testing.T) {
	repo, branchPoint := newGateTestRepo(t, "#!/bin/sh\necho legacy\n", true)
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	implementer := gateImplementer(2)
	reviewer := gateReviewer("VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n")
	gateRunner := &scriptedGateRunner{
		t: t, recorder: recorder, workRoot: repo, branchPoint: branchPoint,
		results: []GateExecution{
			{ExitStatus: 7, Output: "legacy output without a summary"},
			{ExitStatus: 0, Output: "legacy gate passed without a summary"},
		},
	}
	iterations, final, _, _, err := runImplementIterations(context.Background(), implementIterationsParams{
		git: gitadapter.ExecGitRunner{Dir: repo}, workRoot: repo,
		implementer: implementer, reviewer: reviewer, projectConfig: gateTestConfig(1),
		ticket: tracker.Ticket{Number: 264}, branchPoint: branchPoint, recorder: recorder,
		gateRunner: gateRunner, output: io.Discard, allowEmptyDiff: true,
	})
	if err != nil || iterations != 1 || final.Status != verdict.Approve {
		t.Fatalf("runImplementIterations() = (%d, %q, %v), want one approved iteration", iterations, final.Status, err)
	}
	if !strings.Contains(implementer.resumeCalls[0].prompt, "Per-Gate results are unavailable") ||
		!strings.Contains(implementer.resumeCalls[0].prompt, "Exit status: 7") ||
		!strings.Contains(implementer.resumeCalls[0].prompt, "The reviewer has not run for this Gate attempt") ||
		!strings.Contains(implementer.resumeCalls[0].prompt, filepath.Join(recorder.dir, "iteration-01-gate-attempt-01.output.txt")) {
		t.Fatalf("legacy Gate attempt prompt = %q, want unavailable results and full output path", implementer.resumeCalls[0].prompt)
	}
	if !strings.Contains(recorder.files["iteration-01-gate-attempt-01.txt"], "Per-Gate results: unavailable") ||
		!strings.Contains(recorder.files["iteration-01-gate-attempt-01.output.txt"], "legacy output without a summary") {
		t.Fatalf("legacy Gate attempt record = %#v", recorder.files)
	}
	if len(reviewer.runRequests) != 1 || !strings.Contains(reviewer.runRequests[0].Prompt, "iteration-01-gate-attempt-02.txt") {
		t.Fatalf("reviewer prompt = %#v, want green legacy Gate result path", reviewer.runRequests)
	}
}

func TestCommandGateRunnerSetsBaseRefAndRunsExtractedCopy(t *testing.T) {
	baseRef := "branch-point-263"
	scriptPath := filepath.Join(t.TempDir(), "quality.sh")
	script := "#!/bin/sh\nprintf 'QUALITY GATE\\n  format        PASS\\n  vet           PASS\\n  style         PASS\\n  complexity    PASS\\n  coverage      PASS\\n  tests         PASS\\n  architecture  PASS\\n'\nprintf 'base-ref=%s\\n' \"$QUALITY_BASE_REF\"\nprintf 'cwd=%s\\n' \"$PWD\"\n"
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	workRoot := t.TempDir()
	result := (CommandGateRunner{}).Run(context.Background(), scriptPath, workRoot, baseRef)
	if result.ExitStatus != 0 {
		t.Fatalf("Gate exit status = %d, output %q, want zero", result.ExitStatus, result.Output)
	}
	if !strings.Contains(result.Output, "base-ref="+baseRef) {
		t.Fatalf("Gate output = %q, want QUALITY_BASE_REF %q", result.Output, baseRef)
	}
	resolvedWorkRoot, err := filepath.EvalSymlinks(workRoot)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Output, "cwd="+resolvedWorkRoot) {
		t.Fatalf("Gate output = %q, want Work root %q", result.Output, resolvedWorkRoot)
	}
	if parsed := parseGateSummary(result.Output); !parsed.valid || len(parsed.results) != len(gateOrder) || parsed.results[len(parsed.results)-1].Result != "PASS" {
		t.Fatalf("parsed summary = %#v, want a valid passing summary", parsed)
	}
}

func TestImplementResetsGateAttemptNumberAfterGreen(t *testing.T) {
	repo, branchPoint := newGateTestRepo(t, "#!/bin/sh\necho gate\n", true)
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	implementer := gateImplementer(4)
	reviewer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: "VERDICT: revise\nSUMMARY: Fix required\nFINDINGS:\n- [blocking] file.go:1 — fix it\n"},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"},
		}},
	}
	gateRunner := &scriptedGateRunner{
		t: t, recorder: recorder, workRoot: repo, branchPoint: branchPoint,
		results: []GateExecution{
			{ExitStatus: 0, Output: qualitySummary("FAIL")},
			{ExitStatus: 0, Output: qualitySummary("PASS")},
			{ExitStatus: 0, Output: qualitySummary("FAIL")},
			{ExitStatus: 0, Output: qualitySummary("PASS")},
		},
	}
	iterations, final, _, _, err := runImplementIterations(context.Background(), implementIterationsParams{
		git: gitadapter.ExecGitRunner{Dir: repo}, workRoot: repo,
		implementer: implementer, reviewer: reviewer, projectConfig: gateTestConfig(2),
		ticket: tracker.Ticket{Number: 269}, branchPoint: branchPoint, recorder: recorder,
		gateRunner: gateRunner, output: io.Discard, allowEmptyDiff: true,
	})
	if err != nil || iterations != 2 || final.Status != verdict.Approve {
		t.Fatalf("runImplementIterations() = (%d, %q, %v), want two iterations ending in approve", iterations, final.Status, err)
	}
	if _, ok := recorder.files["iteration-02-gate-attempt-01.txt"]; !ok {
		t.Fatalf("second iteration did not restart Gate attempt numbering: %#v", recorder.files)
	}
	if _, ok := recorder.files["iteration-02-gate-attempt-02.txt"]; !ok {
		t.Fatalf("second iteration did not start a new turn after a red Gate: %#v", recorder.files)
	}
	gateAttemptPrompt := implementer.resumeCalls[2].prompt
	if !strings.Contains(gateAttemptPrompt, "iteration-02-gate-attempt-01.output.txt") || strings.Contains(gateAttemptPrompt, "file.go:1") {
		t.Fatalf("iteration-two Gate attempt prompt = %q, want its Gate output and no prior reviewer finding", gateAttemptPrompt)
	}
}

func TestRecoveryResetsGateAttemptNumberAfterGreen(t *testing.T) {
	repo, branchPoint := newGateTestRepo(t, "#!/bin/sh\necho gate\n", true)
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	implementer := gateImplementer(3)
	reviewer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: "VERDICT: revise\nSUMMARY: Fix required\nFINDINGS:\n- [blocking] file.go:1 — fix it\n"},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"},
		}},
	}
	gateRunner := &scriptedGateRunner{
		t: t, recorder: recorder, workRoot: repo, branchPoint: branchPoint,
		results: []GateExecution{
			{ExitStatus: 0, Output: qualitySummary("PASS")},
			{ExitStatus: 0, Output: qualitySummary("FAIL")},
			{ExitStatus: 0, Output: qualitySummary("PASS")},
		},
	}
	iterations, final, _, _, err := runImplementIterations(context.Background(), implementIterationsParams{
		git: gitadapter.ExecGitRunner{Dir: repo}, workRoot: repo,
		implementer: implementer, reviewer: reviewer, projectConfig: gateTestConfig(2),
		ticket: tracker.Ticket{Number: 342}, branchPoint: branchPoint, recorder: recorder,
		gateRunner: gateRunner, output: io.Discard, allowEmptyDiff: true,
		recovery: &RecoveryOptions{Predecessor: "predecessor", Iteration: 1, Activity: runrecord.Gating, GateAttempt: 1, ImplementSession: "implement-1"},
	})
	if err != nil || iterations != 2 || final.Status != verdict.Approve {
		t.Fatalf("runImplementIterations() = (%d, %q, %v), want two iterations ending in approve", iterations, final.Status, err)
	}
	if _, ok := recorder.files["iteration-02-gate-attempt-01.txt"]; !ok {
		t.Fatalf("Gate attempt count did not reset after the green Recovery Gate: %#v", recorder.files)
	}
	if _, ok := recorder.files["iteration-02-gate-attempt-02.txt"]; !ok {
		t.Fatalf("second iteration did not continue after its red Gate: %#v", recorder.files)
	}
}

func TestReviewerQuestionRecoveryImplementsOnNextIteration(t *testing.T) {
	repo, branchPoint := newGateTestRepo(t, "#!/bin/sh\necho gate\n", true)
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	implementer := gateImplementer(1)
	reviewer := &scriptedConversationAdapter{
		resumes: [][]harness.Event{
			{
				{Type: harness.EventSession, SessionID: "review-1"},
				{Type: harness.EventAssistantText, Text: "VERDICT: revise\nSUMMARY: Fix required\nFINDINGS:\n- [blocking] file.go:1 — fix it\n"},
			},
			{
				{Type: harness.EventSession, SessionID: "review-1"},
				{Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"},
			},
		},
	}
	gateRunner := &scriptedGateRunner{
		t: t, recorder: recorder, workRoot: repo, branchPoint: branchPoint,
		results: []GateExecution{{ExitStatus: 0, Output: qualitySummary("PASS")}},
	}
	iterations, final, _, _, err := runImplementIterations(context.Background(), implementIterationsParams{
		git: gitadapter.ExecGitRunner{Dir: repo}, workRoot: repo, implementer: implementer, reviewer: reviewer,
		projectConfig: gateTestConfig(2), ticket: tracker.Ticket{Number: 342}, branchPoint: branchPoint,
		recorder: recorder, gateRunner: gateRunner, output: io.Discard, allowEmptyDiff: true,
		questions: NewQuestionHandler(strings.NewReader("Continue with the existing design.\n"), io.Discard, "#342", nil, nil),
		recovery: &RecoveryOptions{
			Iteration: 1, Activity: runrecord.AwaitingAnswer, Question: "Which design should I use?",
			QuestionRole: reviewRole, ReviewerSession: "review-1",
		},
	})
	if err != nil || iterations != 2 || final.Status != verdict.Approve {
		t.Fatalf("runImplementIterations() = (%d, %q, %v), want two iterations ending in approve", iterations, final.Status, err)
	}
	if implementer.runCalls != 1 || gateRunner.calls != 1 || len(reviewer.resumeCalls) != 2 {
		t.Fatalf("implement runs=%d, Gate calls=%d, reviewer resumes=%d; want 1, 1, 2", implementer.runCalls, gateRunner.calls, len(reviewer.resumeCalls))
	}
	if _, ok := recorder.files["iteration-02-gate-attempt-01.txt"]; !ok {
		t.Fatalf("next iteration skipped implementation Gates: %#v", recorder.files)
	}
}

func TestNonExecutableBranchPointGateIsRecordedAsRed(t *testing.T) {
	repo, branchPoint := newGateTestRepo(t, "#!/bin/sh\necho gate\n", false)
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	implementer := gateImplementer(1)
	reviewer := gateReviewer("VERDICT: approve\nSUMMARY: Must not review\nFINDINGS:\n")
	runState := newRunStateTracker(recorder, runrecord.New(runrecord.Implement, "#271", 0, 1, testNow()))
	options, run := gateExecuteOptions(repo, branchPoint, recorder, implementer, reviewer, nil, 1, 1, runState)
	err := executeImplementRun(context.Background(), options, run)
	if err == nil || !strings.Contains(err.Error(), "Gate attempt limit") {
		t.Fatalf("executeImplementRun() error = %v, want exhaustion after failed start", err)
	}
	if !strings.Contains(recorder.files["iteration-01-gate-attempt-01.txt"], "Exit status: -1") ||
		!strings.Contains(recorder.files["iteration-01-gate-attempt-01.output.txt"], "could not start") {
		t.Fatalf("non-executable Gate attempt = %#v, want start failure output and status", recorder.files)
	}
	if len(reviewer.runRequests) != 0 {
		t.Fatalf("reviewer ran after Gate could not start: %#v", reviewer.runRequests)
	}
}

func TestParseGateSummaryRejectsMalformedOrRepeatedResults(t *testing.T) {
	for _, output := range []string{
		"QUALITY GATE\n  tests FAIL\n",
		"QUALITY GATE\n  tests          PASS\n  tests          FAIL\n",
		"QUALITY GATE\n  tests          PASS\nQUALITY GATE\n",
	} {
		if summary := parseGateSummary(output); summary.valid {
			t.Errorf("parseGateSummary(%q) = %#v, want unavailable summary", output, summary)
		}
	}
}

func TestImplementRecordsNoGateFromBranchPoint(t *testing.T) {
	repo, branchPoint := newGateTestRepo(t, "", false)
	if err := os.MkdirAll(filepath.Join(repo, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "scripts", "quality.sh"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	implementer := gateImplementer(1)
	reviewer := gateReviewer("VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n")
	gateRunner := &scriptedGateRunner{t: t, recorder: recorder, workRoot: repo, branchPoint: branchPoint}
	_, final, _, _, err := runImplementIterations(context.Background(), implementIterationsParams{
		git: gitadapter.ExecGitRunner{Dir: repo}, workRoot: repo,
		implementer: implementer, reviewer: reviewer, projectConfig: gateTestConfig(1),
		ticket: tracker.Ticket{Number: 265}, branchPoint: branchPoint, recorder: recorder,
		gateRunner: gateRunner, output: io.Discard, allowEmptyDiff: true,
	})
	if err != nil || final.Status != verdict.Approve {
		t.Fatalf("runImplementIterations() = (%q, %v), want approve", final.Status, err)
	}
	if gateRunner.calls != 0 || recorder.files["iteration-01-gate.txt"] == "" {
		t.Fatalf("Gate calls = %d, no-Gate record = %q", gateRunner.calls, recorder.files["iteration-01-gate.txt"])
	}
	if !strings.Contains(reviewer.runRequests[0].Prompt, filepath.Join(recorder.dir, "iteration-01-gate.txt")) {
		t.Fatalf("reviewer prompt = %q, want no-Gate result path", reviewer.runRequests[0].Prompt)
	}
}

func TestImplementExhaustsAtGateAttemptLimitAndKeepsReason(t *testing.T) {
	repo, branchPoint := newGateTestRepo(t, "#!/bin/sh\nexit 1\n", true)
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	implementer := gateImplementer(2)
	reviewer := gateReviewer("VERDICT: approve\nSUMMARY: Should not review\nFINDINGS:\n")
	gateRunner := &scriptedGateRunner{
		t: t, recorder: recorder, workRoot: repo, branchPoint: branchPoint,
		results: []GateExecution{
			{ExitStatus: 1, Output: "red one"},
			{ExitStatus: 1, Output: "red two"},
		},
	}
	runState := newRunStateTracker(recorder, runrecord.New(runrecord.Implement, "#266", 0, 2, testNow()))
	options, run := gateExecuteOptions(repo, branchPoint, recorder, implementer, reviewer, gateRunner, 2, 2, runState)
	err := executeImplementRun(context.Background(), options, run)
	if err == nil || !strings.Contains(err.Error(), "Gate attempt limit (2) in iteration 1") {
		t.Fatalf("executeImplementRun() error = %v, want Gate attempt limit", err)
	}
	if runState.state.Status != runrecord.Exhausted || runState.state.ExhaustionReason != "Gate attempt limit (2) in iteration 1" {
		t.Fatalf("Run state = %#v, want exhausted at Gate attempt limit", runState.state)
	}
	if len(reviewer.runRequests) != 0 || implementer.runCalls != 1 || len(implementer.resumeCalls) != 1 {
		t.Fatalf("harness calls = (%d implement runs, %d implement resumes, %d reviews), want 2 implementer turns and no review", implementer.runCalls, len(implementer.resumeCalls), len(reviewer.runRequests))
	}
	if !strings.Contains(recorder.files["summary.txt"], "Exhaustion reason: Gate attempt limit (2) in iteration 1") {
		t.Fatalf("summary = %q, want exhaustion reason", recorder.files["summary.txt"])
	}
}

func TestImplementExhaustsAtIterationLimitWithReason(t *testing.T) {
	repo, branchPoint := newGateTestRepo(t, "#!/bin/sh\necho QUALITY GATE\necho '  tests          PASS'\n", true)
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	implementer := gateImplementer(1)
	reviewer := gateReviewer("VERDICT: revise\nSUMMARY: Needs work\nFINDINGS:\n- [blocking] file.go:1 — fix it\n")
	gateRunner := &scriptedGateRunner{
		t: t, recorder: recorder, workRoot: repo, branchPoint: branchPoint,
		results: []GateExecution{{ExitStatus: 0, Output: qualitySummary("PASS")}},
	}
	runState := newRunStateTracker(recorder, runrecord.New(runrecord.Implement, "#267", 0, 1, testNow()))
	options, run := gateExecuteOptions(repo, branchPoint, recorder, implementer, reviewer, gateRunner, 1, 3, runState)
	err := executeImplementRun(context.Background(), options, run)
	if err == nil || !strings.Contains(err.Error(), "max iterations") {
		t.Fatalf("executeImplementRun() error = %v, want iteration limit", err)
	}
	if runState.state.Status != runrecord.Exhausted || runState.state.ExhaustionReason != "iteration limit (1)" {
		t.Fatalf("Run state = %#v, want exhausted at iteration limit", runState.state)
	}
	if !strings.Contains(recorder.files["summary.txt"], "Exhaustion reason: iteration limit (1)") {
		t.Fatalf("summary = %q, want iteration limit reason", recorder.files["summary.txt"])
	}
}

func gateExecuteOptions(
	repo, branchPoint string,
	recorder *memoryRunRecorder,
	implementer, reviewer *scriptedConversationAdapter,
	gateRunner GateRunner,
	maxIterations, maxGateAttempts int,
	runState *runStateTracker,
) (ImplementOptions, implementRunState) {
	git := gitadapter.ExecGitRunner{Dir: repo}
	options := ImplementOptions{
		OriginRoot: repo, WorkRoot: repo,
		ProjectConfig: config.Config{
			Roles: config.RolesConfig{
				Implement: config.RoleConfig{Harness: config.HarnessCodex},
				Review:    config.RoleConfig{Harness: config.HarnessClaude},
			},
			Loop: config.LoopConfig{MaxIterations: maxIterations, MaxGateAttempts: maxGateAttempts},
		},
		Ticket: tracker.Ticket{Number: 268}, Implementer: implementer, Reviewer: reviewer,
		GateRunner: gateRunner, Output: io.Discard,
	}
	return options, implementRunState{
		setup:    implementSetup{git: git, branchPoint: branchPoint},
		recorder: recorder, runState: runState,
	}
}

func gateTestConfig(maxIterations int) config.Config {
	return config.Config{
		Roles: config.RolesConfig{
			Implement: config.RoleConfig{Harness: config.HarnessCodex},
			Review:    config.RoleConfig{Harness: config.HarnessClaude},
		},
		Loop: config.LoopConfig{MaxIterations: maxIterations, MaxGateAttempts: 3},
	}
}

func gateImplementer(turns int) *scriptedConversationAdapter {
	implementer := &scriptedConversationAdapter{}
	for turn := 0; turn < turns; turn++ {
		events := []harness.Event{
			{Type: harness.EventSession, SessionID: fmt.Sprintf("implement-%d", turn+1)},
			{Type: harness.EventAssistantText, Text: "Implementation turn."},
		}
		if turn == 0 {
			implementer.runs = append(implementer.runs, events)
			continue
		}
		implementer.resumes = append(implementer.resumes, events)
	}
	return implementer
}

func gateReviewer(response string) *scriptedConversationAdapter {
	return &scriptedConversationAdapter{runs: [][]harness.Event{{
		{Type: harness.EventSession, SessionID: "review-1"},
		{Type: harness.EventAssistantText, Text: response},
	}}}
}

type scriptedGateRunner struct {
	t           *testing.T
	recorder    *memoryRunRecorder
	workRoot    string
	branchPoint string
	wantScript  string
	results     []GateExecution
	calls       int
}

func (runner *scriptedGateRunner) Run(_ context.Context, scriptPath, workRoot, branchPoint string) GateExecution {
	runner.t.Helper()
	runner.calls++
	if workRoot != runner.workRoot || branchPoint != runner.branchPoint {
		runner.t.Errorf("Gate args = (work root %q, branch point %q), want (%q, %q)", workRoot, branchPoint, runner.workRoot, runner.branchPoint)
	}
	if len(runner.recorder.states) == 0 || runner.recorder.states[len(runner.recorder.states)-1].Activity != runrecord.Gating {
		runner.t.Errorf("Run activity during Gate = %#v, want gating", runner.recorder.states)
	}
	contents, err := os.ReadFile(scriptPath)
	if err != nil {
		runner.t.Errorf("read extracted Gate script: %v", err)
	} else if runner.wantScript != "" && string(contents) != runner.wantScript {
		runner.t.Errorf("extracted Gate script = %q, want branch-point copy %q", contents, runner.wantScript)
	}
	if len(runner.results) == 0 {
		return GateExecution{ExitStatus: 0, Output: qualitySummary("PASS")}
	}
	result := runner.results[0]
	runner.results = runner.results[1:]
	return result
}

func qualitySummary(result string) string {
	var summary strings.Builder
	summary.WriteString("QUALITY GATE\n")
	for _, gate := range gateOrder {
		gateResult := "PASS"
		if gate == "tests" {
			gateResult = result
		}
		fmt.Fprintf(&summary, "  %-14s%s\n", gate, gateResult)
	}
	return summary.String()
}

func newGateTestRepo(t *testing.T, script string, executable bool) (string, string) {
	t.Helper()
	root := t.TempDir()
	gitTestCommand(t, root, "init", "-q")
	gitTestCommand(t, root, "config", "user.email", "gate-test@example.com")
	gitTestCommand(t, root, "config", "user.name", "Gate Test")
	if script != "" {
		path := filepath.Join(root, "scripts", "quality.sh")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0o644)
		if executable {
			mode = 0o755
		}
		if err := os.WriteFile(path, []byte(script), mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "change.txt"), []byte("branch-point\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitTestCommand(t, root, "add", "-A")
	gitTestCommand(t, root, "commit", "-m", "branch point")
	if err := os.WriteFile(filepath.Join(root, "change.txt"), []byte("working-tree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, strings.TrimSpace(gitTestCommand(t, root, "rev-parse", "HEAD"))
}

func gitTestCommand(t *testing.T, root string, args ...string) string {
	t.Helper()
	command := exec.Command("git", args...)
	command.Dir = root
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, output)
	}
	return string(output)
}

func testNow() time.Time {
	return time.Now().UTC()
}

func TestRevisionCarriesAllVerdictFindingsAndDeclineReasons(t *testing.T) {
	repo, branchPoint := newGateTestRepo(t, "#!/bin/sh\necho gate\n", true)
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	implementer := gateImplementer(3)
	implementer.resumes[0][1].Text = "Declined nit n1: already covered."
	implementer.resumes[1][1].Text = "Gate attempt output."
	reviewer := &scriptedConversationAdapter{
		runs:    [][]harness.Event{{{Type: harness.EventSession, SessionID: "review-1"}, {Type: harness.EventAssistantText, Text: "VERDICT: revise\nSUMMARY: Fix required\nFINDINGS:\n- [blocking] a.go — block one\n- [blocking] b.go — block two\n- [nit] c.go — nit one\n- [nit] d.go — nit two\n- [nit] e.go — nit three\n"}}},
		resumes: [][]harness.Event{{{Type: harness.EventSession, SessionID: "review-1"}, {Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"}}},
	}
	gateRunner := &scriptedGateRunner{t: t, recorder: recorder, workRoot: repo, branchPoint: branchPoint, results: []GateExecution{{Output: qualitySummary("PASS")}, {Output: qualitySummary("FAIL")}, {Output: qualitySummary("PASS")}}}
	_, _, _, _, err := runImplementIterations(context.Background(), implementIterationsParams{git: gitadapter.ExecGitRunner{Dir: repo}, workRoot: repo, implementer: implementer, reviewer: reviewer, projectConfig: gateTestConfig(2), ticket: tracker.Ticket{Number: 278}, branchPoint: branchPoint, recorder: recorder, gateRunner: gateRunner, output: io.Discard, allowEmptyDiff: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, prompt := range []string{implementer.resumeCalls[0].prompt, reviewer.resumeCalls[0].prompt} {
		assertContainsAll(t, prompt, "[blocking] a.go", "block one", "[blocking] b.go", "block two", "[nit] c.go", "nit one", "[nit] d.go", "nit two", "[nit] e.go", "nit three")
	}
	prompt := reviewer.resumeCalls[0].prompt
	iterationOneEvidence := filepath.Join(recorder.dir, "evidence-1")
	iterationTwoEvidence := filepath.Join(recorder.dir, "evidence-2")
	assertContainsAll(t, reviewer.runRequests[0].Prompt, iterationOneEvidence, "directory does not exist", "evidence.md is missing")
	assertContainsAll(t, prompt, iterationTwoEvidence, "directory does not exist", "evidence.md is missing")
	if strings.Count(prompt, iterationTwoEvidence) != 1 {
		t.Fatalf("incremental review prompt repeats its Evidence path: %q", prompt)
	}
	for _, name := range []string{"iteration-02-implement-turn-01.feed", "iteration-02-implement-turn-02.feed"} {
		assertContainsAll(t, prompt, filepath.Join(recorder.dir, name))
	}
	if strings.TrimSpace(recorder.files["iteration-02-implement-turn-01.feed"]) != "Declined nit n1: already covered." || strings.TrimSpace(recorder.files["iteration-02-implement-turn-02.feed"]) != "Gate attempt output." {
		t.Fatalf("recorded feeds = %#v", recorder.files)
	}
	if strings.Contains(prompt, "Declined nit n1: already covered.") {
		t.Fatal("review prompt contains full implementer output")
	}
}

func TestRevisionFreshReviewFallbackCarriesFindingsAndDeclineReasons(t *testing.T) {
	repo, branchPoint := newGateTestRepo(t, "#!/bin/sh\necho gate\n", true)
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	implementer := gateImplementer(2)
	implementer.resumes[0][1].Text = "Declined nit c.go: already covered."
	reviewer := &scriptedConversationAdapter{
		runs: [][]harness.Event{
			{{Type: harness.EventSession, SessionID: "review-1"}, {Type: harness.EventAssistantText, Text: "VERDICT: revise\nSUMMARY: Fix required\nFINDINGS:\n- [blocking] a.go — block one\n- [nit] c.go — nit one\n"}},
			{{Type: harness.EventSession, SessionID: "review-2"}, {Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"}},
		},
		resumes:           [][]harness.Event{{}},
		resumeStartErrors: []error{&scriptedConversationError{message: "session unavailable"}},
	}
	gateRunner := &scriptedGateRunner{t: t, recorder: recorder, workRoot: repo, branchPoint: branchPoint, results: []GateExecution{{Output: qualitySummary("PASS")}, {Output: qualitySummary("PASS")}}}
	_, final, _, _, err := runImplementIterations(context.Background(), implementIterationsParams{git: gitadapter.ExecGitRunner{Dir: repo}, workRoot: repo, implementer: implementer, reviewer: reviewer, projectConfig: gateTestConfig(2), ticket: tracker.Ticket{Number: 278}, branchPoint: branchPoint, recorder: recorder, gateRunner: gateRunner, output: io.Discard, allowEmptyDiff: true})
	if err != nil || final.Status != verdict.Approve {
		t.Fatalf("runImplementIterations() = (%q, %v), want approve", final.Status, err)
	}
	if len(reviewer.runRequests) != 2 || len(reviewer.resumeCalls) != 1 {
		t.Fatalf("review requests = (%d fresh, %d resumed), want fallback after resume", len(reviewer.runRequests), len(reviewer.resumeCalls))
	}
	assertContainsAll(t, reviewer.runRequests[1].Prompt, "[blocking] a.go", "block one", "[nit] c.go", "nit one", filepath.Join(recorder.dir, "iteration-02-implement-turn-01.feed"), "verify each carried-over finding")
	iterationOneEvidence := filepath.Join(recorder.dir, "evidence-1")
	iterationTwoEvidence := filepath.Join(recorder.dir, "evidence-2")
	assertContainsAll(t, reviewer.runRequests[0].Prompt, iterationOneEvidence)
	assertContainsAll(t, reviewer.resumeCalls[0].prompt, iterationTwoEvidence)
	assertContainsAll(t, reviewer.runRequests[1].Prompt, iterationTwoEvidence)
	if strings.Count(reviewer.runRequests[1].Prompt, iterationTwoEvidence) != 1 {
		t.Fatalf("fresh review fallback prompt repeats its Evidence path: %q", reviewer.runRequests[1].Prompt)
	}
	if strings.TrimSpace(recorder.files["iteration-02-implement-turn-01.feed"]) != "Declined nit c.go: already covered." {
		t.Fatal("missing decline reason from recorded feed")
	}
}

func TestNitBudgetControlsApproval(t *testing.T) {
	for _, test := range []struct {
		name                         string
		count, budget, maxIterations int
		override, exhausted          bool
	}{
		{"over budget", 6, 5, 2, true, false},
		{"equal budget", 5, 5, 2, false, false},
		{"zero budget", 1, 0, 2, true, false},
		{"exhausted", 6, 5, 1, true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo, branchPoint := newGateTestRepo(t, "#!/bin/sh\necho gate\n", true)
			recorder := newMemoryRunRecorder()
			recorder.dir = t.TempDir()
			implementer := gateImplementer(test.maxIterations)
			var findings strings.Builder
			for i := 1; i <= test.count; i++ {
				fmt.Fprintf(&findings, "- [nit] file%d.go — nit number %d\n", i, i)
			}
			first := "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n" + findings.String()
			reviewer := &scriptedConversationAdapter{runs: [][]harness.Event{{{Type: harness.EventSession, SessionID: "review-1"}, {Type: harness.EventAssistantText, Text: first}}}, resumes: [][]harness.Event{{{Type: harness.EventSession, SessionID: "review-1"}, {Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"}}}}
			results := []GateExecution{{Output: qualitySummary("PASS")}, {Output: qualitySummary("PASS")}}
			gateRunner := &scriptedGateRunner{t: t, recorder: recorder, workRoot: repo, branchPoint: branchPoint, results: results}
			state := newRunStateTracker(recorder, runrecord.New(runrecord.Implement, "#280", 0, test.maxIterations, testNow()))
			options, run := gateExecuteOptions(repo, branchPoint, recorder, implementer, reviewer, gateRunner, test.maxIterations, 3, state)
			options.ProjectConfig.Loop.NitBudget = test.budget
			publisher := &recordingPullRequestTracker{}
			options.IssueTracker = publisher
			options.PublishOnApprove = test.exhausted
			var output strings.Builder
			options.Output = &output
			err := executeImplementRun(context.Background(), options, run)
			if (err != nil) != test.exhausted {
				t.Fatalf("error = %v, exhausted = %v", err, test.exhausted)
			}
			if (len(state.state.NitBudgetOverrides) > 0) != test.override {
				t.Fatalf("overrides = %#v", state.state.NitBudgetOverrides)
			}
			if test.override {
				override := state.state.NitBudgetOverrides[0]
				if override.Iteration != 1 || override.NitCount != test.count || override.Budget != test.budget {
					t.Fatalf("override = %#v", override)
				}
				expected := fmt.Sprintf("Nit budget override: iteration 1, %d nits (budget %d)", test.count, test.budget)
				assertContainsAll(t, recorder.files["summary.txt"], expected)
				assertContainsAll(t, output.String(), expected)
				assertContainsAll(t, recorder.files["iteration-01-verdict.txt"], "VERDICT: approve", "nit number 1")
				if !test.exhausted {
					for i := 1; i <= test.count; i++ {
						assertContainsAll(t, implementer.resumeCalls[0].prompt, fmt.Sprintf("nit number %d", i))
					}
				}
			}
			if test.exhausted && (publisher.request != nil || strings.Contains(recorder.files["summary.txt"], "Publication:")) {
				t.Fatalf("exhausted run attempted publication: request = %#v, summary = %q", publisher.request, recorder.files["summary.txt"])
			}
			if test.exhausted && (state.state.Status != runrecord.Exhausted || !strings.Contains(state.state.ExhaustionReason, "Nit budget")) {
				t.Fatalf("state = %#v", state.state)
			}
			if !test.exhausted && state.state.Status != runrecord.Approved {
				t.Fatalf("state = %#v", state.state)
			}
		})
	}
}

func TestImplementReviewsSendProtectedPathsToFreshAndResumedReviewer(t *testing.T) {
	repo, branchPoint := newGateTestRepo(t, "#!/bin/sh\necho gate\n", true)
	if err := os.WriteFile(filepath.Join(repo, "scripts", "quality.sh"), []byte("#!/bin/sh\necho changed\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".golangci.yml"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	reviewer := &scriptedConversationAdapter{
		runs:    [][]harness.Event{{{Type: harness.EventSession, SessionID: "review-1"}, {Type: harness.EventAssistantText, Text: "VERDICT: revise\nSUMMARY: Fix required\nFINDINGS:\n- [blocking] change.txt — fix\n"}}},
		resumes: [][]harness.Event{{{Type: harness.EventSession, SessionID: "review-1"}, {Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"}}},
	}
	cfg := gateTestConfig(2)
	cfg.Gate.ProtectedPaths = []string{".golangci.yml"}
	gateRunner := &scriptedGateRunner{t: t, recorder: recorder, workRoot: repo, branchPoint: branchPoint, results: []GateExecution{{Output: qualitySummary("PASS")}, {Output: qualitySummary("PASS")}}}
	_, _, _, _, err := runImplementIterations(context.Background(), implementIterationsParams{git: gitadapter.ExecGitRunner{Dir: repo}, workRoot: repo, implementer: gateImplementer(2), reviewer: reviewer, projectConfig: cfg, ticket: tracker.Ticket{Number: 264}, branchPoint: branchPoint, recorder: recorder, gateRunner: gateRunner, output: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if len(reviewer.runRequests) != 1 || len(reviewer.resumeCalls) != 1 {
		t.Fatalf("reviewer calls = %d fresh, %d resumed", len(reviewer.runRequests), len(reviewer.resumeCalls))
	}
	for _, prompt := range []string{reviewer.runRequests[0].Prompt, reviewer.resumeCalls[0].prompt} {
		assertProtectedReviewPrompt(t, prompt, "scripts/quality.sh", true)
		assertProtectedReviewPrompt(t, prompt, ".golangci.yml", true)
		if strings.Index(prompt, "## Protected paths") > strings.Index(prompt, "The orchestrator's Gate result") {
			t.Fatal("protected paths should precede Gate result")
		}
	}
}
