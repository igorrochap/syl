package orchestration

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gitadapter "github.com/igorrochap/syl/internal/adapters/git"
	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/harness"
	claudetranscript "github.com/igorrochap/syl/internal/harness/claude/transcript"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/tracker"
	"github.com/igorrochap/syl/internal/verdict"
)

const (
	reviseVerdict  = "VERDICT: revise\nSUMMARY: Fix required\nFINDINGS:\n- [blocking] worker.go — handle the error\n- [nit] notes.go — rename the helper\n"
	approveVerdict = "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"
	approveWithNit = "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n- [nit] notes.go — rename the helper\n"
)

var rolloverTicket = tracker.Ticket{Number: 287, Title: "Roll over every boundary", Body: "Seed a fresh session."}

type rolloverScenario struct {
	maxIterations   int
	maxGateAttempts int
	nitBudget       int
	implementer     *scriptedConversationAdapter
	questions       *QuestionHandler
	verdicts        []string
	gateResults     []GateExecution
	claude          bool
	worktreeRoot    string
	ctx             context.Context
	// rollover overrides the loop.rollover mode. When it is empty, the
	// harness uses iteration-boundary, the mode the ADR 0008 scenarios in this
	// file exercise; production treats an empty value as off.
	rollover    config.Rollover
	recovery    *RecoveryOptions
	activityLog bool
	model       string
	effort      config.Effort
	// onWorkRoot receives the scenario's Work root before the loop starts.
	onWorkRoot func(workRoot string)
}

type rolloverOutcome struct {
	final    verdict.Verdict
	err      error
	recorder *memoryRunRecorder
	output   string
	gate     *scriptedGateRunner
	workRoot string
	// gateCallsAtHandoff is the Gate run count when the last handoff turn ran.
	gateCallsAtHandoff int
}

func runRolloverScenario(t *testing.T, scenario rolloverScenario) rolloverOutcome {
	t.Helper()
	repo, branchPoint := newGateTestRepo(t, "#!/bin/sh\necho gate\n", true)
	if scenario.onWorkRoot != nil {
		scenario.onWorkRoot(repo)
	}
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	var runRecorder RunRecorder = recorder
	if scenario.activityLog {
		runRecorder = &activityLogRunRecorder{memoryRunRecorder: recorder, writer: runrecord.NewWriter(recorder.dir)}
	}
	reviewer := &scriptedConversationAdapter{}
	for index, text := range scenario.verdicts {
		events := []harness.Event{{Type: harness.EventSession, SessionID: "review-1"}, {Type: harness.EventAssistantText, Text: text}}
		if index == 0 {
			reviewer.runs = append(reviewer.runs, events)
			continue
		}
		reviewer.resumes = append(reviewer.resumes, events)
	}
	gate := &scriptedGateRunner{t: t, recorder: recorder, workRoot: repo, branchPoint: branchPoint, results: scenario.gateResults}
	outcome := rolloverOutcome{recorder: recorder, gate: gate, workRoot: repo}
	handoffHook := scenario.implementer.handoffHook
	scenario.implementer.handoffHook = func() {
		outcome.gateCallsAtHandoff = gate.calls
		if handoffHook != nil {
			handoffHook()
		}
	}
	projectConfig := gateTestConfig(scenario.maxIterations)
	if scenario.model != "" {
		projectConfig.Roles.Implement.Model = scenario.model
	}
	if scenario.effort != "" {
		projectConfig.Roles.Implement.Effort = scenario.effort
	}
	if scenario.claude {
		projectConfig.Roles.Implement.Harness = config.HarnessClaude
	}
	ctx := scenario.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	projectConfig.Loop.NitBudget = scenario.nitBudget
	projectConfig.Loop.Rollover = config.RolloverIterationBoundary
	if scenario.rollover != "" {
		projectConfig.Loop.Rollover = scenario.rollover
	}
	if scenario.maxGateAttempts > 0 {
		projectConfig.Loop.MaxGateAttempts = scenario.maxGateAttempts
	}
	var output strings.Builder
	_, final, err := runImplementForTest(ctx, t, implementLoopTestCase{
		git: gitadapter.ExecGitRunner{Dir: repo}, workRoot: repo,
		implementer: scenario.implementer, reviewer: reviewer, projectConfig: projectConfig,
		ticket: rolloverTicket, branchPoint: branchPoint, recorder: runRecorder, gateRunner: gate,
		worktreeArtifactRoot: scenario.worktreeRoot, output: &output, allowEmptyDiff: true, questions: scenario.questions,
		recovery: scenario.recovery,
	})
	outcome.final, outcome.err, outcome.output = final, err, output.String()
	return outcome
}

func implementerTurnEvents(sessionID string) []harness.Event {
	return []harness.Event{
		{Type: harness.EventSession, SessionID: sessionID},
		{Type: harness.EventAssistantText, Text: "Implementation turn."},
	}
}

func passingGates(count int) []GateExecution {
	results := make([]GateExecution, count)
	for index := range results {
		results[index] = GateExecution{Output: qualitySummary("PASS")}
	}
	return results
}

func TestGateAttemptTurnsResumeThePreviousTurnSession(t *testing.T) {
	implementer := &scriptedConversationAdapter{
		runs:    [][]harness.Event{implementerTurnEvents("implement-1")},
		resumes: [][]harness.Event{implementerTurnEvents("implement-2"), implementerTurnEvents("implement-3"), implementerTurnEvents("implement-4")},
	}
	red := GateExecution{ExitStatus: 1, Output: qualitySummary("FAIL")}

	worktreeRoot := t.TempDir()
	outcome := runRolloverScenario(t, rolloverScenario{
		maxIterations: 1, maxGateAttempts: 4, implementer: implementer, verdicts: []string{approveVerdict},
		gateResults:  []GateExecution{red, red, red, {Output: qualitySummary("PASS")}},
		worktreeRoot: worktreeRoot,
	})

	if outcome.err != nil || outcome.final.Status != verdict.Approve {
		t.Fatalf("result = (%q, %v), want approve", outcome.final.Status, outcome.err)
	}
	if implementer.runCalls != 1 || len(implementer.resumeCalls) != 3 {
		t.Fatalf("implementer calls = (%d runs, %d resumes), want one fresh turn and three Gate attempt resumes", implementer.runCalls, len(implementer.resumeCalls))
	}
	for index, call := range implementer.resumeCalls {
		want := fmt.Sprintf("implement-%d", index+1)
		if call.sessionID != want {
			t.Errorf("Gate attempt turn %d resumed %q, want the previous turn's session %q", index+1, call.sessionID, want)
		}
	}
	assertNoGateAttemptHandoff(t, outcome.recorder, implementer, outcome.recorder.dir, worktreeRoot)
}

func assertNoGateAttemptHandoff(t *testing.T, recorder *memoryRunRecorder, implementer *scriptedConversationAdapter, artifactRoots ...string) {
	t.Helper()
	for name := range recorder.files {
		if strings.HasPrefix(name, "handoff-") {
			t.Errorf("recorder holds handoff artifact %q, want none", name)
		}
	}
	for _, root := range artifactRoots {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && strings.Contains(entry.Name(), "-gate-") && strings.HasPrefix(entry.Name(), "handoff-") {
				t.Errorf("artifact root holds Gate attempt handoff %s", path)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, call := range implementer.resumeCalls {
		if strings.Contains(call.prompt, "handoff") {
			t.Errorf("Gate attempt prompt mentions a handoff: %q", call.prompt)
		}
	}
	if len(implementer.handoffCalls) != 0 {
		t.Errorf("handoff turns = %#v, want none", implementer.handoffCalls)
	}
}

func TestReviseVerdictRollsOverIntoFreshSeededSession(t *testing.T) {
	implementer := &scriptedConversationAdapter{
		runs:         [][]harness.Event{implementerTurnEvents("implement-1"), implementerTurnEvents("implement-fresh")},
		resumes:      [][]harness.Event{implementerTurnEvents("implement-1-gate")},
		writeHandoff: true,
	}

	outcome := runRolloverScenario(t, rolloverScenario{
		maxIterations: 2, implementer: implementer, verdicts: []string{reviseVerdict, approveVerdict},
		gateResults: []GateExecution{{ExitStatus: 1, Output: qualitySummary("FAIL")}, {Output: qualitySummary("PASS")}, {Output: qualitySummary("PASS")}},
	})

	if outcome.err != nil || outcome.final.Status != verdict.Approve {
		t.Fatalf("result = (%q, %v), want approve", outcome.final.Status, outcome.err)
	}
	handoffPath := outcome.recorder.ImplementHandoffPath(1)
	if len(implementer.handoffCalls) != 1 {
		t.Fatalf("handoff turns = %#v, want one", implementer.handoffCalls)
	}
	handoff := implementer.handoffCalls[0]
	if handoff.sessionID != "implement-1-gate" {
		t.Errorf("handoff turn resumed %q, want the last session of iteration 1 after its Gate attempt turn", handoff.sessionID)
	}
	if !strings.Contains(outcome.output, "writing handoff — completed (") || !strings.Contains(outcome.output, "fresh session, seeded from handoff") {
		t.Fatalf("compact output = %q, want timed handoff span and fresh-session annotation", outcome.output)
	}
	assertSpanActivity(t, outcome.recorder.activities, runrecord.HandingOff, "1/2 — writing handoff")
	assertSpanActivity(t, outcome.recorder.activities, runrecord.Implementing, "2/2 — revising 2 finding(s) · fresh session, seeded from handoff")
	if handoff.prompt != composeHandoffTurnPrompt(handoffPath) {
		t.Errorf("handoff turn prompt = %q, want /handoff with %s", handoff.prompt, handoffPath)
	}
	if implementer.runCalls != 2 || len(implementer.resumeCalls) != 1 {
		t.Fatalf("implementer calls = (%d runs, %d resumes), want iteration 2 in a fresh session", implementer.runCalls, len(implementer.resumeCalls))
	}
	assertContainsAll(t, implementer.runRequests[1].Prompt,
		"read the Rollover handoff document at "+handoffPath, rolloverTicket.Title, rolloverTicket.Body,
		"[blocking] worker.go", "handle the error", "[nit] notes.go", "rename the helper",
	)
	if outcome.gateCallsAtHandoff != 2 || outcome.gate.calls != 3 {
		t.Errorf("Gate runs = %d before the handoff turn and %d in total, want both Gate runs of iteration 1 before it and only iteration 2's Gate run after it",
			outcome.gateCallsAtHandoff, outcome.gate.calls)
	}
	if strings.Contains(outcome.output, "warning") {
		t.Errorf("output = %q, want no Rollover warning", outcome.output)
	}
	assertRolloverGolden(t, "rollover-activity-fresh-session.golden", outcome)
}

func TestRolloverActivityLogRecordsHandoffAndNextSessionAnnotation(t *testing.T) {
	implementer := &scriptedConversationAdapter{
		runs:         [][]harness.Event{implementerTurnEvents("implement-1"), implementerTurnEvents("implement-fresh")},
		writeHandoff: true,
	}
	outcome := runRolloverScenario(t, rolloverScenario{
		maxIterations: 2, implementer: implementer, verdicts: []string{reviseVerdict, approveVerdict},
		gateResults: passingGates(2), activityLog: true,
	})
	if outcome.err != nil {
		t.Fatal(outcome.err)
	}
	activities, err := runrecord.ReadActivities(outcome.recorder.dir, nil)
	if err != nil {
		t.Fatalf("read activities.jsonl: %v", err)
	}
	assertSpanActivity(t, activities, runrecord.HandingOff, "1/2 — writing handoff")
	assertSpanActivity(t, activities, runrecord.Implementing, "2/2 — revising 2 finding(s) · fresh session, seeded from handoff")
}

func TestRolloverAnnotationAppearsOnlyOnTheFirstImplementerTurn(t *testing.T) {
	red := GateExecution{ExitStatus: 1, Output: qualitySummary("FAIL")}
	implementer := &scriptedConversationAdapter{
		runs:         [][]harness.Event{implementerTurnEvents("implement-1"), implementerTurnEvents("implement-fresh")},
		resumes:      [][]harness.Event{implementerTurnEvents("implement-fresh-gate")},
		writeHandoff: true,
	}
	outcome := runRolloverScenario(t, rolloverScenario{
		maxIterations: 2, implementer: implementer, verdicts: []string{reviseVerdict, approveVerdict},
		gateResults: []GateExecution{passingGates(1)[0], red, {Output: qualitySummary("PASS")}},
	})
	if outcome.err != nil || outcome.final.Status != verdict.Approve {
		t.Fatalf("result = (%q, %v), want approve", outcome.final.Status, outcome.err)
	}
	assertSpanActivity(t, outcome.recorder.activities, runrecord.Implementing, "2/2 — revising 2 finding(s) · fresh session, seeded from handoff")
	assertSpanActivity(t, outcome.recorder.activities, runrecord.Implementing, "2/2 — addressing Gate failure")
}

func TestFailedHandoffDoesNotFailRunStatus(t *testing.T) {
	repo, branchPoint := newGateTestRepo(t, "#!/bin/sh\necho gate\n", true)
	recorder := newMemoryRunRecorder()
	recorder.dir = t.TempDir()
	implementer := &scriptedConversationAdapter{
		runs:       [][]harness.Event{implementerTurnEvents("implement-1")},
		resumes:    [][]harness.Event{implementerTurnEvents("implement-2")},
		handoffErr: &scriptedConversationError{message: "harness crashed"},
	}
	reviewer := &scriptedConversationAdapter{
		runs:    [][]harness.Event{{{Type: harness.EventSession, SessionID: "review-1"}, {Type: harness.EventAssistantText, Text: reviseVerdict}}},
		resumes: [][]harness.Event{{{Type: harness.EventSession, SessionID: "review-1"}, {Type: harness.EventAssistantText, Text: approveVerdict}}},
	}
	gate := &scriptedGateRunner{t: t, recorder: recorder, workRoot: repo, branchPoint: branchPoint, results: passingGates(2)}
	runState := newRunStateTracker(recorder, runrecord.New(runrecord.Implement, "#287", 0, 2, time.Now()))
	options, run := gateExecuteOptions(repo, branchPoint, recorder, implementer, reviewer, gate, 2, 3, runState)
	options.Ticket = rolloverTicket
	options.ProjectConfig.Loop.Rollover = config.RolloverIterationBoundary
	run.setup = implementSetup{git: gitadapter.ExecGitRunner{Dir: repo}, branchPoint: branchPoint}
	if err := executeImplementRun(context.Background(), options, run); err != nil {
		t.Fatalf("executeImplementRun() error = %v, want the Run to continue after the failed handoff", err)
	}
	if runState.state.Status != runrecord.Approved {
		t.Fatalf("Run status = %q, want approved after a failed handoff", runState.state.Status)
	}
}

func assertRolloverGolden(t *testing.T, name string, outcome rolloverOutcome) {
	t.Helper()
	actual := rolloverActivityLines(outcome.output)
	actual = strings.ReplaceAll(actual, outcome.recorder.ImplementHandoffPath(1), "<handoff-path>")
	want, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read Rollover golden %s: %v", name, err)
	}
	if actual != string(want) {
		t.Fatalf("Rollover output = %q, want golden %q", actual, want)
	}
}

func rolloverActivityLines(output string) string {
	var lines []string
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, "writing handoff") ||
			strings.Contains(line, "fresh session, seeded from handoff") ||
			strings.Contains(line, "resumed session") ||
			strings.Contains(line, "warning: iteration") {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n"
}

func assertSpanActivity(t *testing.T, events []runrecord.ActivityEvent, activity runrecord.Activity, label string) {
	t.Helper()
	for _, event := range events {
		if event.Start != nil && event.Start.Activity == activity && event.Start.Label == label {
			return
		}
	}
	t.Errorf("Activity log has no %q span labeled %q", activity, label)
}

func assertSpanEnd(t *testing.T, events []runrecord.ActivityEvent, activity runrecord.Activity, outcome string) {
	t.Helper()
	starts := make(map[string]runrecord.Activity)
	for _, event := range events {
		if event.Start != nil {
			starts[event.Start.SpanID] = event.Start.Activity
			continue
		}
		if event.End != nil && starts[event.End.SpanID] == activity && event.End.Outcome == outcome {
			return
		}
	}
	t.Errorf("Activity log has no %q span ending with outcome %q", activity, outcome)
}

func TestRolloverOffResumesTheSameSessionWithoutHandoffTurn(t *testing.T) {
	implementer := &scriptedConversationAdapter{
		runs:         [][]harness.Event{implementerTurnEvents("implement-1")},
		resumes:      [][]harness.Event{implementerTurnEvents("implement-1-gate"), implementerTurnEvents("implement-2")},
		writeHandoff: true,
	}

	outcome := runRolloverScenario(t, rolloverScenario{
		maxIterations: 2, rollover: config.RolloverOff, implementer: implementer, verdicts: []string{reviseVerdict, approveVerdict},
		gateResults: []GateExecution{{ExitStatus: 1, Output: qualitySummary("FAIL")}, {Output: qualitySummary("PASS")}, {Output: qualitySummary("PASS")}},
	})

	if outcome.err != nil || outcome.final.Status != verdict.Approve {
		t.Fatalf("result = (%q, %v), want approve", outcome.final.Status, outcome.err)
	}
	if len(implementer.handoffCalls) != 0 {
		t.Fatalf("handoff turns = %#v, want none", implementer.handoffCalls)
	}
	if implementer.runCalls != 1 || len(implementer.resumeCalls) != 2 {
		t.Fatalf("implementer calls = (%d runs, %d resumes), want one fresh session resumed by the Gate attempt and iteration 2", implementer.runCalls, len(implementer.resumeCalls))
	}
	iterationTwo := implementer.resumeCalls[1]
	if iterationTwo.sessionID != "implement-1-gate" {
		t.Errorf("iteration 2 resumed %q, want the last implementer session of iteration 1", iterationTwo.sessionID)
	}
	if strings.Contains(iterationTwo.prompt, "Rollover handoff document") {
		t.Errorf("iteration 2 prompt = %q, want no Rollover seed", iterationTwo.prompt)
	}
	assertContainsAll(t, iterationTwo.prompt, "[blocking] worker.go", "handle the error")
	handoffPath := outcome.recorder.ImplementHandoffPath(1)
	if _, err := os.Stat(handoffPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stat %s error = %v, want no handoff document", handoffPath, err)
	}
	if strings.Contains(outcome.output, "warning") {
		t.Errorf("output = %q, want no Rollover warning", outcome.output)
	}
}

func TestApproveVerdictOverNitBudgetRunsHandoffTurn(t *testing.T) {
	implementer := &scriptedConversationAdapter{
		runs:         [][]harness.Event{implementerTurnEvents("implement-1"), implementerTurnEvents("implement-fresh")},
		writeHandoff: true,
	}

	outcome := runRolloverScenario(t, rolloverScenario{
		maxIterations: 2, implementer: implementer, verdicts: []string{approveWithNit, approveVerdict},
		gateResults: passingGates(2),
	})

	if outcome.err != nil || outcome.final.Status != verdict.Approve {
		t.Fatalf("result = (%q, %v), want approve", outcome.final.Status, outcome.err)
	}
	if len(implementer.handoffCalls) != 1 || implementer.handoffCalls[0].sessionID != "implement-1" {
		t.Fatalf("handoff turns = %#v, want one in implement-1", implementer.handoffCalls)
	}
}

func TestNoHandoffTurnWhenTheLoopEnds(t *testing.T) {
	red := GateExecution{ExitStatus: 1, Output: qualitySummary("FAIL")}
	for _, test := range []struct {
		name          string
		maxIterations int
		verdicts      []string
		gateResults   []GateExecution
		wantErr       bool
	}{
		{name: "approve within nit budget", maxIterations: 2, verdicts: []string{approveVerdict}, gateResults: passingGates(1)},
		{name: "revise on the last iteration", maxIterations: 1, verdicts: []string{reviseVerdict}, gateResults: passingGates(1), wantErr: true},
		{name: "Gate attempt limit", maxIterations: 2, gateResults: []GateExecution{red, red, red}, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			implementer := &scriptedConversationAdapter{
				runs:         [][]harness.Event{implementerTurnEvents("implement-1")},
				resumes:      [][]harness.Event{implementerTurnEvents("implement-2"), implementerTurnEvents("implement-3")},
				writeHandoff: true,
			}

			outcome := runRolloverScenario(t, rolloverScenario{
				maxIterations: test.maxIterations, implementer: implementer, verdicts: test.verdicts, gateResults: test.gateResults,
			})

			if (outcome.err != nil) != test.wantErr {
				t.Fatalf("RunImplement() error = %v, want error %t", outcome.err, test.wantErr)
			}
			if strings.Contains(outcome.output, "writing handoff") {
				t.Errorf("output = %q, want no handoff span when the loop ends", outcome.output)
			}
			if !test.wantErr {
				assertRolloverGolden(t, "rollover-activity-approved.golden", outcome)
			}
			if len(implementer.handoffCalls) != 0 {
				t.Fatalf("handoff turns = %#v, want none", implementer.handoffCalls)
			}
		})
	}
}

func TestFailedOrEmptyHandoffTurnKeepsTheSession(t *testing.T) {
	for _, test := range []struct {
		name       string
		handoffErr error
		reason     string
	}{
		{name: "no handoff document", reason: "wrote no handoff document"},
		{name: "handoff turn fails", handoffErr: &scriptedConversationError{message: "harness crashed"}, reason: "harness crashed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			implementer := &scriptedConversationAdapter{
				runs:       [][]harness.Event{implementerTurnEvents("implement-1")},
				resumes:    [][]harness.Event{implementerTurnEvents("implement-1")},
				handoffErr: test.handoffErr,
			}

			outcome := runRolloverScenario(t, rolloverScenario{
				maxIterations: 2, implementer: implementer, verdicts: []string{reviseVerdict, approveVerdict},
				gateResults: passingGates(2),
			})

			if outcome.err != nil || outcome.final.Status != verdict.Approve {
				t.Fatalf("result = (%q, %v), want the Run to continue to approve", outcome.final.Status, outcome.err)
			}
			handoffPath := outcome.recorder.ImplementHandoffPath(1)
			assertContainsAll(t, outcome.output, "syl: warning: iteration 1 Rollover skipped", test.reason, handoffPath)
			assertSpanActivity(t, outcome.recorder.activities, runrecord.Implementing, "2/2 — revising 2 finding(s) · resumed session")
			wantOutcome := string(activitySpanSkipped)
			if test.handoffErr == nil {
				wantOutcome = string(activitySpanNoHandoffWritten)
				if !strings.Contains(outcome.output, "writing handoff — no-handoff-written (") {
					t.Errorf("output = %q, want a timed non-fatal missing-handoff span", outcome.output)
				}
			}
			assertSpanEnd(t, outcome.recorder.activities, runrecord.HandingOff, wantOutcome)
			golden := "rollover-activity-failed.golden"
			if test.handoffErr == nil {
				golden = "rollover-activity-empty.golden"
			}
			assertRolloverGolden(t, golden, outcome)
			if implementer.runCalls != 1 || len(implementer.resumeCalls) != 1 || implementer.resumeCalls[0].sessionID != "implement-1" {
				t.Fatalf("implementer calls = (%d runs, %#v resumes), want iteration 2 to resume implement-1", implementer.runCalls, implementer.resumeCalls)
			}
			if strings.Contains(implementer.resumeCalls[0].prompt, "Rollover handoff document") {
				t.Errorf("iteration 2 prompt = %q, want no Rollover seed", implementer.resumeCalls[0].prompt)
			}
		})
	}
}

func TestHandoffPathInspectionErrorFailsTheRollover(t *testing.T) {
	_, branchPoint := newGateTestRepo(t, "#!/bin/sh\necho gate\n", true)
	blockedPath := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blockedPath, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	recorder := newMemoryRunRecorder()
	recorder.dir = blockedPath
	var output strings.Builder
	loop := implementLoop{
		recorder: recorder,
		implementerTurn: implementImplementerTurn{
			implementer: &scriptedConversationAdapter{}, projectConfig: gateTestConfig(2),
			ticket: rolloverTicket, branchPoint: branchPoint, recorder: recorder, shared: &implementLoopShared{output: &output},
			runState: newRunStateTracker(recorder, newRunState(RunSpec{Kind: runrecord.Implement, TicketRef: "#302", MaxIterations: 2})),
		},
	}
	loop.implementerTurn.projectConfig.Loop.Rollover = config.RolloverIterationBoundary
	_, _, err := loop.rollOverImplementer(context.Background(), iterationHandoff{
		iteration: 1, sessionID: "implement-1", mode: harnessOutputMode(false, false),
	})
	if err == nil || !strings.Contains(err.Error(), "handoff document inspection failed") {
		t.Fatalf("rollOverImplementer() error = %v, want fatal handoff-path inspection error", err)
	}
	if isNonFatalHandoffError(context.Background(), err) {
		t.Fatalf("isNonFatalHandoffError(%v) = true, want false", err)
	}
	assertSpanEnd(t, recorder.activities, runrecord.HandingOff, string(activitySpanFailed))
	if strings.Contains(output.String(), "warning") {
		t.Fatalf("output = %q, want no fallback warning for a handoff-path inspection error", output.String())
	}
}

func TestImplementerUsageSplitsAtTheRollover(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	implementer := &scriptedConversationAdapter{
		runs: [][]harness.Event{implementerTurnEvents("implement-1"), implementerTurnEvents("implement-fresh")},
		// Each session reports its usage during its own turn.
		runHooks: []func(harness.Request){
			func(harness.Request) { writeCodexRollout(t, home, "implement-1", 80) },
			func(harness.Request) { writeCodexRollout(t, home, "implement-fresh", 30) },
		},
		writeHandoff: true,
		// The handoff turn grows the cumulative total of the iteration 1 session.
		handoffHook: func() { appendRolloverCodexRollout(t, home, "implement-1", 100) },
	}

	outcome := runRolloverScenario(t, rolloverScenario{
		maxIterations: 2, implementer: implementer, verdicts: []string{reviseVerdict, approveVerdict},
		gateResults: passingGates(2),
	})

	if outcome.err != nil {
		t.Fatalf("RunImplement() error = %v", outcome.err)
	}
	inputTokens := implementInputTokensByTurn(t, outcome.recorder)
	if inputTokens["1/0"] != 80 || inputTokens["1/9"] != 20 || inputTokens["1/0"]+inputTokens["1/9"] != 100 {
		t.Fatalf("implement input tokens by iteration/turn = %v, want Gate turn 0 to record 80 and handoff turn 9 to record its own 20-token window", inputTokens)
	}
}

func writeCodexRollout(t *testing.T, home, sessionID string, inputTokens int) {
	t.Helper()
	writeCodexRolloutWithMode(t, home, sessionID, inputTokens, os.O_TRUNC)
}

func appendRolloverCodexRollout(t *testing.T, home, sessionID string, inputTokens int) {
	t.Helper()
	writeCodexRolloutWithMode(t, home, sessionID, inputTokens, os.O_APPEND)
}

func writeCodexRolloutWithMode(t *testing.T, home, sessionID string, inputTokens int, mode int) {
	t.Helper()
	directory := filepath.Join(home, ".codex", "sessions", "2026", "11", "25")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf(`{"timestamp":%q,"payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":%d,"cached_input_tokens":0,"cache_write_input_tokens":0,"output_tokens":1,"reasoning_output_tokens":0,"total_tokens":%d}}}}`+"\n", time.Now().UTC().Format(time.RFC3339Nano), inputTokens, inputTokens+1)
	path := filepath.Join(directory, "rollout-20261125T000000-"+sessionID+".jsonl")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|mode, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(line); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestHandoffTurnWithoutSessionStartsFreshUnseededIteration(t *testing.T) {
	sessionless := []harness.Event{{Type: harness.EventAssistantText, Text: "Implementation turn."}}
	implementer := &scriptedConversationAdapter{
		runs:         [][]harness.Event{sessionless, implementerTurnEvents("implement-fresh")},
		writeHandoff: true,
	}

	outcome := runRolloverScenario(t, rolloverScenario{
		maxIterations: 2, implementer: implementer, verdicts: []string{reviseVerdict, approveVerdict},
		gateResults: passingGates(2),
	})

	if outcome.err != nil || outcome.final.Status != verdict.Approve {
		t.Fatalf("result = (%q, %v), want approve", outcome.final.Status, outcome.err)
	}
	if len(implementer.handoffCalls) != 0 {
		t.Fatalf("handoff turns = %#v, want none without a session to resume", implementer.handoffCalls)
	}
	assertContainsAll(t, outcome.output,
		"syl: warning: iteration 1 Rollover skipped (no implementer session to resume)",
		outcome.recorder.ImplementHandoffPath(1),
		"iteration 2 starts a fresh implementer session without a handoff document",
	)
	if implementer.runCalls != 2 || len(implementer.resumeCalls) != 0 {
		t.Fatalf("implementer calls = (%d runs, %d resumes), want iteration 2 in a fresh session", implementer.runCalls, len(implementer.resumeCalls))
	}
	if strings.Contains(implementer.runRequests[1].Prompt, "Rollover handoff document") {
		t.Errorf("iteration 2 prompt = %q, want no Rollover seed", implementer.runRequests[1].Prompt)
	}
	assertSpanActivity(t, outcome.recorder.activities, runrecord.Implementing, "2/2 — revising 2 finding(s)")
}

func TestCancelledHandoffTurnEndsTheRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	implementer := &scriptedConversationAdapter{
		runs:        [][]harness.Event{implementerTurnEvents("implement-1"), implementerTurnEvents("implement-fresh")},
		resumes:     [][]harness.Event{implementerTurnEvents("implement-1")},
		handoffErr:  context.Canceled,
		handoffHook: cancel,
	}

	outcome := runRolloverScenario(t, rolloverScenario{
		maxIterations: 2, implementer: implementer, verdicts: []string{reviseVerdict, approveVerdict},
		gateResults: passingGates(2), ctx: ctx,
	})

	if !errors.Is(outcome.err, context.Canceled) {
		t.Fatalf("RunImplement() error = %v, want the cancellation to end the Run", outcome.err)
	}
	if strings.Contains(outcome.output, "warning") {
		t.Errorf("output = %q, want no Rollover warning for a cancelled Run", outcome.output)
	}
	if implementer.runCalls != 1 || len(implementer.resumeCalls) != 0 {
		t.Fatalf("implementer calls = (%d runs, %d resumes), want no iteration 2 turn", implementer.runCalls, len(implementer.resumeCalls))
	}
}

func TestGateAttemptTurnNeverStartsAFreshSession(t *testing.T) {
	red := GateExecution{ExitStatus: 1, Output: qualitySummary("FAIL")}
	for _, test := range []struct {
		name        string
		implementer *scriptedConversationAdapter
		wantError   string
	}{
		{
			name: "resume fails",
			implementer: &scriptedConversationAdapter{
				runs:              [][]harness.Event{implementerTurnEvents("implement-1"), implementerTurnEvents("implement-fresh")},
				resumes:           [][]harness.Event{{}},
				resumeStartErrors: []error{&scriptedConversationError{message: "session unavailable"}},
			},
			wantError: "session unavailable",
		},
		{
			name: "no session reported",
			implementer: &scriptedConversationAdapter{runs: [][]harness.Event{
				{{Type: harness.EventAssistantText, Text: "Implementation turn."}},
				implementerTurnEvents("implement-fresh"),
			}},
			wantError: "reported no session",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			outcome := runRolloverScenario(t, rolloverScenario{
				maxIterations: 1, implementer: test.implementer, verdicts: []string{approveVerdict},
				gateResults: []GateExecution{red, {Output: qualitySummary("PASS")}},
			})

			if outcome.err == nil || !strings.Contains(outcome.err.Error(), test.wantError) {
				t.Fatalf("RunImplement() error = %v, want %q", outcome.err, test.wantError)
			}
			if test.implementer.runCalls != 1 {
				t.Fatalf("implementer runs = %d, want the Gate attempt turn not to start a fresh session", test.implementer.runCalls)
			}
		})
	}
}

func TestClaudeImplementerUsageSplitsAtTheRollover(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	var workRoot string
	appendUsage := func(sessionID string, inputTokens int) {
		appendClaudeUsage(t, home, workRoot, sessionID, inputTokens)
	}
	implementer := &scriptedConversationAdapter{
		runs:         [][]harness.Event{implementerTurnEvents("implement-1"), implementerTurnEvents("implement-fresh")},
		writeHandoff: true,
		runHooks: []func(harness.Request){
			func(harness.Request) { appendUsage("implement-1", 10) },
			func(harness.Request) { appendUsage("implement-fresh", 5) },
		},
		handoffHook: func() { appendUsage("implement-1", 20) },
	}

	outcome := runRolloverScenario(t, rolloverScenario{
		maxIterations: 2, implementer: implementer, verdicts: []string{reviseVerdict, approveVerdict},
		gateResults: passingGates(2), claude: true,
		onWorkRoot: func(root string) { workRoot = root },
	})

	if outcome.err != nil {
		t.Fatalf("RunImplement() error = %v", outcome.err)
	}
	inputTokens := implementInputTokensByTurn(t, outcome.recorder)
	if inputTokens["1/0"] != 10 || inputTokens["1/9"] != 20 || inputTokens["2/0"] != 5 {
		t.Fatalf("implement input tokens by iteration/turn = %v, want Gate turn 0 to record 10, handoff turn 9 to record 20, and next iteration turn 0 to record 5", inputTokens)
	}
}

func implementInputTokensByTurn(t *testing.T, recorder *memoryRunRecorder) map[string]int64 {
	t.Helper()
	inputTokens := map[string]int64{}
	for _, entry := range recorder.usage {
		if entry.Role != "implement" {
			continue
		}
		if entry.Metrics == nil {
			t.Fatalf("implement usage turn %d is untracked: %s", entry.Turn, entry.Reason)
		}
		inputTokens[fmt.Sprintf("%d/%d", entry.Iteration, entry.Turn)] = entry.Metrics.InputTokens
	}
	return inputTokens
}

func appendClaudeUsage(t *testing.T, home, workRoot, sessionID string, inputTokens int) {
	t.Helper()
	path, err := claudetranscript.New(home, "").Find(workRoot, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	}()
	messageID := fmt.Sprintf("%s-%d", sessionID, time.Now().UnixNano())
	line := fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"id":%q,"role":"assistant","usage":{"input_tokens":%d,"output_tokens":1,"cache_creation_input_tokens":0,"cache_read_input_tokens":0}}}`+"\n",
		time.Now().UTC().Format(time.RFC3339Nano), messageID, inputTokens)
	if _, err := file.WriteString(line); err != nil {
		t.Fatal(err)
	}
}
