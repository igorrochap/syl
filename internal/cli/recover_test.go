package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/igorrochap/syl/internal/harness"
	"github.com/igorrochap/syl/internal/orchestration"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/verdict"
)

func TestRecoverContinuesFailedImplementRun(t *testing.T) {
	t.Parallel()
	fixture := newImplementLoopFixture(t)
	predecessorName := "20261208T150000.000000000Z-1"
	gitOutput(t, fixture.root, "switch", "-c", "feat/add-resilient-workflow")
	writer, err := runrecord.CreateNamedWriter(fixture.root, predecessorName)
	if err != nil {
		t.Fatal(err)
	}
	spec := runrecord.Spec{Kind: runrecord.Implement, Branch: "feat/add-resilient-workflow", BranchPoint: gitOutput(t, fixture.root, "rev-parse", "HEAD"), WorkRoot: fixture.root, ImplementerHarness: "codex", ReviewerHarness: "claude"}
	if err := writer.WriteMetadata(spec); err != nil {
		t.Fatal(err)
	}
	if err := writer.RecordSessions(3, "implement", []string{"implement-session-3"}); err != nil {
		t.Fatal(err)
	}
	if err := writer.RecordSessions(2, "review", []string{"review-session-2"}); err != nil {
		t.Fatal(err)
	}
	priorVerdict := "VERDICT: revise\nSUMMARY: Prior feedback\nFINDINGS:\n- [blocking] change.go:1 — finish prior finding\n"
	if err := os.WriteFile(filepath.Join(writer.Directory(), runrecord.ArtifactName(runrecord.VerdictFile, 2)), []byte(priorVerdict), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteState(runrecord.State{Status: runrecord.Failed, Iteration: 3, MaxIterations: 5, PID: 1, Kind: runrecord.Implement, TicketRef: "#42"}); err != nil {
		t.Fatal(err)
	}
	start, _ := json.Marshal(runrecord.ActivitySpanStart{Type: runrecord.ActivityStart, SpanID: "implementing", Activity: runrecord.Implementing, Iteration: "3", StartedAt: time.Now()})
	if err := os.WriteFile(filepath.Join(writer.Directory(), "activities.jsonl"), append(start, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	priorRecord, err := runrecord.NewReader(nil).Read(writer.Directory())
	if err != nil || len(priorRecord.Verdicts[2].Findings) != 1 {
		t.Fatalf("prior verdict not readable: %#v artifacts=%#v, %v", priorRecord.Verdicts, priorRecord.Artifacts, err)
	}
	predecessorStatePath := runrecord.Path(writer.Directory())
	predecessorBefore, err := os.ReadFile(predecessorStatePath)
	if err != nil {
		t.Fatal(err)
	}
	uncommitted := filepath.Join(fixture.root, "interrupted.txt")
	if err := os.WriteFile(uncommitted, []byte("interrupted work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	adapter := &resumingLoopHarness{
		root:    fixture.root,
		resumes: [][]harness.Event{{{Type: harness.EventSession, SessionID: "review-session-2"}, {Type: harness.EventAssistantText, Text: approveVerdictText}}},
		implementResumeHook: func(harness.Request) error {
			contents, err := os.ReadFile(uncommitted)
			if err != nil || string(contents) != "interrupted work\n" {
				return fmt.Errorf("pre-existing work at implementer start = %q, %v", contents, err)
			}
			return nil
		},
	}
	fixture.harnesses["codex"], fixture.harnesses["claude"] = adapter, adapter
	fixture.app.workRoot = "different-root"
	var harnessRoots []string
	fixture.app.deps.Harnesses = func(root string) map[string]harness.Adapter {
		harnessRoots = append(harnessRoots, root)
		return fixture.harnesses
	}
	fixture.app.deps.GH = fixedGH(&loopGHRunner{})
	if code := fixture.app.Run(context.Background(), []string{"recover", "42"}, &fixture.stdout, &fixture.stderr); code != 0 {
		t.Fatalf("recover exit = %d, stderr = %s", code, fixture.stderr.String())
	}
	if len(adapter.implementResumeCalls) != 1 || adapter.implementResumeCalls[0].sessionID != "implement-session-3" {
		t.Fatalf("implement resume calls = %#v", adapter.implementResumeCalls)
	}
	if prompt := adapter.implementResumeCalls[0].request.Prompt; !strings.Contains(prompt, "previous implementer turn was interrupted") {
		t.Fatalf("recovery prompt = %q", prompt)
	}
	if !strings.Contains(adapter.implementResumeCalls[0].request.Prompt, "finish prior finding") {
		t.Fatalf("recovery prompt lost Predecessor findings: %q", adapter.implementResumeCalls[0].request.Prompt)
	}
	if len(adapter.resumeCalls) != 1 || adapter.resumeCalls[0].sessionID != "review-session-2" {
		t.Fatalf("review resume calls = %#v", adapter.resumeCalls)
	}
	if len(harnessRoots) != 2 || harnessRoots[0] != fixture.root || harnessRoots[1] != fixture.root {
		t.Fatalf("Harness invocation roots = %#v, want the Predecessor work root %q", harnessRoots, fixture.root)
	}
	if got, err := os.ReadFile(uncommitted); err != nil || string(got) != "interrupted work\n" {
		t.Fatalf("interrupted file = %q, %v", got, err)
	}
	predecessorAfter, err := os.ReadFile(predecessorStatePath)
	if err != nil || string(predecessorBefore) != string(predecessorAfter) {
		t.Fatalf("predecessor state changed: before %q, after %q (%v)", predecessorBefore, predecessorAfter, err)
	}
	entries, err := os.ReadDir(runrecord.RunsDirectory(fixture.root))
	if err != nil {
		t.Fatal(err)
	}
	var recovery runrecord.Record
	for _, entry := range entries {
		candidate, readErr := runrecord.NewReader(nil).Read(filepath.Join(runrecord.RunsDirectory(fixture.root), entry.Name()))
		if readErr == nil && candidate.Metadata.Predecessor == predecessorName {
			recovery = candidate
		}
	}
	if recovery.Metadata.Predecessor != predecessorName || recovery.State.Iteration != 3 {
		t.Fatalf("Recovery record = %#v, want predecessor %s starting iteration 3", recovery.Metadata, predecessorName)
	}
}

type interruptedRecoveryScenario struct {
	activity        runrecord.Activity
	interruptedRole runrecord.Activity
	iteration       int
	wantCode        int
	question        string
	prepareGit      func(*testing.T, *implementLoopFixture)
	prepareRun      func(*testing.T, *runrecord.Writer)
	prepareApp      func(*testing.T, *implementLoopFixture, *resumingLoopHarness, func() error)
	assertRun       func(*testing.T, *implementLoopFixture, *resumingLoopHarness)
}

func TestRecoverReentersGating(t *testing.T) {
	t.Parallel()
	exerciseInterruptedRecovery(t, interruptedRecoveryScenario{
		activity: runrecord.Gating, iteration: 3,
		prepareGit: func(t *testing.T, fixture *implementLoopFixture) { addBranchPointGate(t, fixture.root) },
		prepareRun: func(t *testing.T, predecessor *runrecord.Writer) {
			recordRecoverySessions(t, predecessor, 3, "implement", "implement-3")
			recordRecoverySessions(t, predecessor, 2, reviewRoleName, "review-2")
			if _, err := predecessor.WriteGateAttempt(3, runrecord.GateAttempt{Number: 1, ExitStatus: 1, Green: false, Output: "red attempt"}); err != nil {
				t.Fatal(err)
			}
		},
		prepareApp: func(_ *testing.T, fixture *implementLoopFixture, adapter *resumingLoopHarness, check func() error) {
			adapter.resumes = [][]harness.Event{{{Type: harness.EventSession, SessionID: "review-2"}, {Type: harness.EventAssistantText, Text: approveVerdictText}}}
			gate := &recoveryTestGateRunner{result: orchestration.GateExecution{Output: recoveryGateSummary("PASS")}, check: check}
			fixture.app.deps.GateRunner = gate
			adapter.resumeHook = func(_ string, _ harness.Request) error {
				if gate.calls != 1 {
					return fmt.Errorf("review started after %d Gate calls, want 1", gate.calls)
				}
				return check()
			}
		},
		assertRun: func(t *testing.T, fixture *implementLoopFixture, adapter *resumingLoopHarness) {
			if len(adapter.implementResumeCalls) != 0 || len(adapter.resumeCalls) != 1 {
				t.Fatalf("implement resumes/reviewer resumes = %d/%d, want 0/1", len(adapter.implementResumeCalls), len(adapter.resumeCalls))
			}
			attempt := readGateAttempt(t, latestRecoveryRecord(t, fixture.root), 3, 2)
			if !strings.Contains(attempt, "Gate attempt: 2") {
				t.Fatalf("first Recovery Gate attempt = %q, want attempt 2", attempt)
			}
		},
	})
}

func TestRecoverGateAttemptsCountTowardLimit(t *testing.T) {
	t.Parallel()
	exerciseInterruptedRecovery(t, interruptedRecoveryScenario{
		activity: runrecord.Gating, iteration: 3, wantCode: 1,
		prepareGit: func(t *testing.T, fixture *implementLoopFixture) { addBranchPointGate(t, fixture.root) },
		prepareRun: func(t *testing.T, predecessor *runrecord.Writer) {
			recordRecoverySessions(t, predecessor, 3, "implement", "implement-3")
			if _, err := predecessor.WriteGateAttempt(3, runrecord.GateAttempt{Number: 1, ExitStatus: 1, Green: false, Output: "Predecessor Gate attempt"}); err != nil {
				t.Fatal(err)
			}
		},
		prepareApp: func(t *testing.T, fixture *implementLoopFixture, adapter *resumingLoopHarness, _ func() error) {
			configureMaxGateAttempts(t, fixture.root, 2)
			adapter.streams = [][]harness.Event{{{Type: harness.EventSession, SessionID: "implement-4"}, {Type: harness.EventAssistantText, Text: "Implementation turn."}}}
			configureRecoveryGateRunner(t, fixture, &recoveryTestGateRunner{result: orchestration.GateExecution{ExitStatus: 1, Output: recoveryGateSummary("FAIL")}})
		},
		assertRun: func(t *testing.T, fixture *implementLoopFixture, _ *resumingLoopHarness) {
			recovery := latestRecoveryRecord(t, fixture.root)
			if recovery.State.Status != runrecord.Exhausted {
				t.Fatalf("Recovery status = %q, want exhausted at the combined Gate attempt limit; stderr = %s", recovery.State.Status, fixture.stderr.String())
			}
			if attempt := readGateAttempt(t, recovery, 3, 2); !strings.Contains(attempt, "Gate attempt: 2") {
				t.Fatalf("Recovery Gate attempt = %q, want the Predecessor's attempt counted", attempt)
			}
		},
	})
}

func TestRecoverReentersReviewing(t *testing.T) {
	t.Parallel()
	exerciseInterruptedRecovery(t, interruptedRecoveryScenario{
		activity: runrecord.Reviewing, iteration: 3,
		prepareRun: func(t *testing.T, predecessor *runrecord.Writer) {
			recordRecoverySessions(t, predecessor, 3, implementRoleName, "implement-3")
		},
		prepareApp: func(_ *testing.T, _ *implementLoopFixture, adapter *resumingLoopHarness, _ func() error) {
			adapter.streams = [][]harness.Event{{{Type: harness.EventSession, SessionID: "fresh-review"}, {Type: harness.EventAssistantText, Text: approveVerdictText}}}
		},
		assertRun: func(t *testing.T, _ *implementLoopFixture, adapter *resumingLoopHarness) {
			if len(adapter.requests) != 1 || len(adapter.resumeCalls) != 0 || len(adapter.implementResumeCalls) != 0 {
				t.Fatalf("Recovery turns: requests=%d resumes=%d implement-resumes=%d", len(adapter.requests), len(adapter.resumeCalls), len(adapter.implementResumeCalls))
			}
		},
	})
}

func TestRecoverReentersAwaitingAnswerFromImplementer(t *testing.T) {
	t.Parallel()
	exerciseInterruptedRecovery(t, interruptedRecoveryScenario{
		activity: runrecord.AwaitingAnswer, iteration: 3, question: "Which design should I use?",
		prepareRun: func(t *testing.T, predecessor *runrecord.Writer) {
			recordRecoverySessions(t, predecessor, 3, implementRoleName, "implement-3")
			recordRecoverySessions(t, predecessor, 2, reviewRoleName, "review-2")
		},
		prepareApp: func(_ *testing.T, fixture *implementLoopFixture, adapter *resumingLoopHarness, _ func() error) {
			fixture.app.deps.Input = strings.NewReader("Use the existing schema.\n")
			adapter.resumes = [][]harness.Event{{
				{Type: harness.EventSession, SessionID: "implement-3"},
				{Type: harness.EventAssistantText, Text: "Continue with that choice."},
			}, {{Type: harness.EventSession, SessionID: "review-2"}, {Type: harness.EventAssistantText, Text: approveVerdictText}}}
		},
		assertRun: func(t *testing.T, fixture *implementLoopFixture, adapter *resumingLoopHarness) {
			if len(adapter.implementResumeCalls) != 1 || !strings.Contains(adapter.implementResumeCalls[0].request.Prompt, "Answer to your pending question: Use the existing schema.") ||
				!strings.Contains(fixture.stdout.String(), "Which design should I use?") {
				t.Fatalf("pending implementer question recovery output=%q resumes=%#v", fixture.stdout.String(), adapter.implementResumeCalls)
			}
		},
	})
}

func TestRecoverReentersAwaitingAnswerFromReviewer(t *testing.T) {
	t.Parallel()
	exerciseInterruptedRecovery(t, interruptedRecoveryScenario{
		activity: runrecord.AwaitingAnswer, iteration: 3, question: "Which design should I use?",
		interruptedRole: runrecord.Reviewing,
		prepareRun: func(t *testing.T, predecessor *runrecord.Writer) {
			recordRecoverySessions(t, predecessor, 3, implementRoleName, "implement-3")
			recordRecoverySessions(t, predecessor, 3, reviewRoleName, "review-3")
		},
		prepareApp: func(_ *testing.T, fixture *implementLoopFixture, adapter *resumingLoopHarness, _ func() error) {
			fixture.app.deps.Input = strings.NewReader("Use the existing schema.\n")
			adapter.resumes = [][]harness.Event{{{Type: harness.EventSession, SessionID: "review-3"}, {Type: harness.EventAssistantText, Text: approveVerdictText}}}
			adapter.resumeHook = func(_ string, request harness.Request) error {
				if !strings.Contains(request.Prompt, "Answer to your pending question: Use the existing schema.") {
					return errors.New("reviewer did not receive the pending answer")
				}
				return nil
			}
		},
		assertRun: func(t *testing.T, fixture *implementLoopFixture, adapter *resumingLoopHarness) {
			if len(adapter.resumeCalls) != 1 || !strings.Contains(fixture.stdout.String(), "Which design should I use?") {
				t.Fatalf("pending reviewer question recovery output=%q resumes=%#v", fixture.stdout.String(), adapter.resumeCalls)
			}
		},
	})
}

func TestRecoverReentersPreparing(t *testing.T) {
	t.Parallel()
	exerciseInterruptedRecovery(t, interruptedRecoveryScenario{
		activity: runrecord.Preparing, iteration: 0,
		prepareApp: func(_ *testing.T, _ *implementLoopFixture, adapter *resumingLoopHarness, check func() error) {
			adapter.streams = [][]harness.Event{
				{{Type: harness.EventSession, SessionID: "fresh-implement"}, {Type: harness.EventAssistantText, Text: "Started implementation."}},
				{{Type: harness.EventSession, SessionID: "fresh-review"}, {Type: harness.EventAssistantText, Text: approveVerdictText}},
			}
			adapter.runHook = func(harness.Request) error { return check() }
		},
		assertRun: func(t *testing.T, _ *implementLoopFixture, adapter *resumingLoopHarness) {
			if len(adapter.requests) != 2 || len(adapter.implementResumeCalls) != 0 || !strings.Contains(adapter.requests[0].Prompt, "implement") {
				t.Fatalf("preparation Recovery requests=%#v implement resumes=%d", adapter.requests, len(adapter.implementResumeCalls))
			}
		},
	})
}

func TestRecoverContinuesInterruptedHandoffAtNextIteration(t *testing.T) {
	t.Parallel()
	exerciseInterruptedRecovery(t, interruptedRecoveryScenario{
		activity: runrecord.HandingOff, iteration: 2,
		prepareRun: func(t *testing.T, predecessor *runrecord.Writer) {
			recordRecoverySessions(t, predecessor, 2, implementRoleName, "implement-2")
			recordRecoverySessions(t, predecessor, 2, reviewRoleName, "review-2")
			if err := os.WriteFile(filepath.Join(predecessor.Directory(), runrecord.ArtifactName(runrecord.VerdictFile, 2)), []byte("VERDICT: revise\nSUMMARY: Continue the work\nFINDINGS:\n- [blocking] change.go:8 — finish the remaining behavior\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(predecessor.HandoffPath(2), []byte("partial handoff must be ignored"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		prepareApp: func(_ *testing.T, fixture *implementLoopFixture, adapter *resumingLoopHarness, _ func() error) {
			configureLoopRollover(t, fixture.root, "iteration-boundary")
			adapter.resumes = [][]harness.Event{{{Type: harness.EventSession, SessionID: "review-2"}, {Type: harness.EventAssistantText, Text: approveVerdictText}}}
		},
		assertRun: func(t *testing.T, fixture *implementLoopFixture, adapter *resumingLoopHarness) {
			if len(adapter.handoffCalls) != 0 || len(adapter.implementResumeCalls) != 1 || adapter.implementResumeCalls[0].sessionID != "implement-2" {
				t.Fatalf("handoff calls=%d implement calls=%#v; want no handoff and iteration 3 resuming implement-2", len(adapter.handoffCalls), adapter.implementResumeCalls)
			}
			prompt := adapter.implementResumeCalls[0].request.Prompt
			if !strings.Contains(prompt, "finish the remaining behavior") || strings.Contains(prompt, "partial handoff must be ignored") {
				t.Fatalf("Recovery prompt = %q; want iteration 2 findings and no partial handoff", prompt)
			}
			if !strings.Contains(fixture.stdout.String(), "iteration 2 handoff was interrupted; iteration 3 resumes the same implementer session") {
				t.Fatalf("Recovery output = %q; want interrupted handoff warning", fixture.stdout.String())
			}
			recovery := latestRecoveryRecord(t, fixture.root)
			if recovery.State.Iteration != 3 {
				t.Fatalf("Recovery iteration = %d, want 3", recovery.State.Iteration)
			}
			hasResumedSession := false
			for _, session := range recovery.Sessions {
				if session.Role == implementRoleName && session.Iteration == 3 && session.SessionID == "implement-2" {
					hasResumedSession = true
				}
			}
			if !hasResumedSession {
				t.Fatalf("Recovery sessions = %#v, want iteration 3 to record the resumed implementer session", recovery.Sessions)
			}
			activities, err := runrecord.ReadActivities(recovery.Directory, nil)
			if err != nil {
				t.Fatal(err)
			}
			hasImplementingIterationThree := false
			for _, event := range activities {
				if event.Start != nil && event.Start.Activity == runrecord.Implementing && event.Start.Iteration == "3" {
					hasImplementingIterationThree = true
				}
			}
			if !hasImplementingIterationThree {
				t.Fatalf("Recovery Activities = %#v, want implementing at iteration 3", activities)
			}
		},
	})
}

func TestRecoverInterruptedHandoffAtIterationLimitStartsNoHarness(t *testing.T) {
	t.Parallel()
	fixture := newImplementLoopFixture(t)
	configureBannerMaxIterations(t, fixture.root, 2)
	gitOutput(t, fixture.root, "switch", "-c", "feat/add-resilient-workflow")
	predecessor := writeRecoveryPredecessor(t, fixture.root, runrecord.Failed)
	if err := predecessor.WriteState(runrecord.State{Status: runrecord.Failed, Iteration: 2, MaxIterations: 5, Kind: runrecord.Implement, TicketRef: "#42", Activity: runrecord.HandingOff}); err != nil {
		t.Fatal(err)
	}
	writeInterruptedActivity(t, predecessor.Directory(), runrecord.HandingOff)
	if err := predecessor.RecordSessions(2, implementRoleName, []string{"implement-2"}); err != nil {
		t.Fatal(err)
	}
	adapter := &resumingLoopHarness{root: fixture.root}
	fixture.harnesses["codex"], fixture.harnesses["claude"] = adapter, adapter
	fixture.app.deps.GH = fixedGH(&loopGHRunner{})
	if code := fixture.app.Run(context.Background(), []string{"recover", "42"}, &fixture.stdout, &fixture.stderr); code == 0 {
		t.Fatal("recover exit = 0, want iteration budget refusal")
	}
	if len(adapter.requests) != 0 || len(adapter.implementResumeCalls) != 0 || len(adapter.resumeCalls) != 0 {
		t.Fatalf("harness started before iteration limit refusal: requests=%d implement resumes=%d reviewer resumes=%d", len(adapter.requests), len(adapter.implementResumeCalls), len(adapter.resumeCalls))
	}
}

func TestRecoverInterruptedHandoffWithoutSessionRefuses(t *testing.T) {
	t.Parallel()
	fixture := newImplementLoopFixture(t)
	gitOutput(t, fixture.root, "switch", "-c", "feat/add-resilient-workflow")
	predecessor := writeRecoveryPredecessor(t, fixture.root, runrecord.Failed)
	if err := predecessor.WriteState(runrecord.State{Status: runrecord.Failed, Iteration: 2, MaxIterations: 5, Kind: runrecord.Implement, TicketRef: "#42", Activity: runrecord.HandingOff}); err != nil {
		t.Fatal(err)
	}
	writeInterruptedActivity(t, predecessor.Directory(), runrecord.HandingOff)
	adapter := &resumingLoopHarness{root: fixture.root}
	fixture.harnesses["codex"], fixture.harnesses["claude"] = adapter, adapter
	fixture.app.deps.GH = fixedGH(&loopGHRunner{})
	if code := fixture.app.Run(context.Background(), []string{"recover", "42"}, &fixture.stdout, &fixture.stderr); code == 0 {
		t.Fatal("recover exit = 0, want missing implementer session refusal")
	}
	if len(adapter.requests) != 0 || len(adapter.implementResumeCalls) != 0 || len(adapter.resumeCalls) != 0 {
		t.Fatalf("harness started without a recorded implementer session: requests=%d implement resumes=%d reviewer resumes=%d", len(adapter.requests), len(adapter.implementResumeCalls), len(adapter.resumeCalls))
	}
	if !strings.Contains(fixture.stderr.String(), "no recorded implement session at iteration 2") {
		t.Fatalf("Recovery error = %q, want existing missing-session refusal", fixture.stderr.String())
	}
}

func TestRecoveryIterationBoundaryOmitsRolloverLabelsAndInterruptedNoteAfterEntry(t *testing.T) {
	t.Parallel()
	exerciseInterruptedRecovery(t, interruptedRecoveryScenario{
		activity: runrecord.Implementing, iteration: 1,
		prepareRun: func(t *testing.T, predecessor *runrecord.Writer) {
			recordRecoverySessions(t, predecessor, 1, "implement", "implement-1")
		},
		prepareApp: func(t *testing.T, fixture *implementLoopFixture, adapter *resumingLoopHarness, _ func() error) {
			configureLoopRollover(t, fixture.root, "iteration-boundary")
			adapter.streams = [][]harness.Event{{{Type: harness.EventSession, SessionID: "review-1"}, {Type: harness.EventAssistantText, Text: reviseVerdictText}}}
			adapter.resumes = [][]harness.Event{{{Type: harness.EventSession, SessionID: "review-1"}, {Type: harness.EventAssistantText, Text: approveVerdictText}}}
		},
		assertRun: func(t *testing.T, fixture *implementLoopFixture, adapter *resumingLoopHarness) {
			if len(adapter.implementResumeCalls) < 2 {
				t.Fatalf("implement resume calls = %d, want entry iteration and a later iteration", len(adapter.implementResumeCalls))
			}
			if prompt := adapter.implementResumeCalls[0].request.Prompt; !strings.Contains(prompt, "previous implementer turn was interrupted") {
				t.Fatalf("entry Recovery prompt = %q, want interrupted-turn note", prompt)
			}
			for index, call := range adapter.implementResumeCalls[1:] {
				if strings.Contains(call.request.Prompt, "previous implementer turn was interrupted") {
					t.Fatalf("iteration after entry prompt %d = %q, want no interrupted-turn note", index+1, call.request.Prompt)
				}
			}
			recovery := latestRecoveryRecord(t, fixture.root)
			activities, err := runrecord.ReadActivities(recovery.Directory, nil)
			if err != nil {
				t.Fatalf("read Recovery Activities: %v", err)
			}
			implementingIterations := map[string]bool{}
			wantLabels := map[string]string{
				"1": "1/3 — implementing",
				"2": "2/3 — revising 1 finding(s)",
			}
			for _, event := range activities {
				if event.Start == nil || event.Start.Activity != runrecord.Implementing {
					continue
				}
				implementingIterations[event.Start.Iteration] = true
				if want, ok := wantLabels[event.Start.Iteration]; ok && event.Start.Label != want {
					t.Errorf("Recovery Activity label for iteration %s = %q, want %q without a Rollover annotation", event.Start.Iteration, event.Start.Label, want)
				}
			}
			if !implementingIterations["1"] || !implementingIterations["2"] {
				t.Fatalf("Recovery implementer Activity iterations = %#v, want entry iteration 1 and later iteration 2", implementingIterations)
			}
		},
	})
}

func exerciseInterruptedRecovery(t *testing.T, scenario interruptedRecoveryScenario) {
	t.Helper()
	fixture := newImplementLoopFixture(t)
	if scenario.prepareGit != nil {
		scenario.prepareGit(t, fixture)
	}
	gitOutput(t, fixture.root, "switch", "-c", "feat/add-resilient-workflow")
	predecessor := writeRecoveryPredecessor(t, fixture.root, runrecord.Failed)
	state := runrecord.State{
		Status: runrecord.Failed, Iteration: scenario.iteration, MaxIterations: 5, Kind: runrecord.Implement,
		TicketRef: "#42", Activity: scenario.activity, Question: scenario.question,
	}
	if err := predecessor.WriteState(state); err != nil {
		t.Fatal(err)
	}
	interruptedActivity := scenario.interruptedRole
	if interruptedActivity == "" {
		interruptedActivity = scenario.activity
	}
	writeInterruptedActivity(t, predecessor.Directory(), interruptedActivity)
	if scenario.prepareRun != nil {
		scenario.prepareRun(t, predecessor)
	}
	uncommitted := filepath.Join(fixture.root, "before-recovery.txt")
	if err := os.WriteFile(uncommitted, []byte("preserve this\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	checkUncommitted := func() error {
		contents, err := os.ReadFile(uncommitted)
		if err != nil || string(contents) != "preserve this\n" {
			return fmt.Errorf("pre-recovery file = %q, %v", contents, err)
		}
		return nil
	}
	adapter := &resumingLoopHarness{root: fixture.root}
	adapter.runHook = func(harness.Request) error { return checkUncommitted() }
	adapter.resumeHook = func(_ string, _ harness.Request) error { return checkUncommitted() }
	fixture.harnesses["codex"], fixture.harnesses["claude"] = adapter, adapter
	fixture.app.deps.GH = fixedGH(&loopGHRunner{})
	if scenario.prepareApp != nil {
		scenario.prepareApp(t, fixture, adapter, checkUncommitted)
	}
	if code := fixture.app.Run(context.Background(), []string{"recover", "42"}, &fixture.stdout, &fixture.stderr); code != scenario.wantCode {
		t.Fatalf("recover exit = %d, want %d; stderr = %s", code, scenario.wantCode, fixture.stderr.String())
	}
	if scenario.assertRun != nil {
		scenario.assertRun(t, fixture, adapter)
	}
	if err := checkUncommitted(); err != nil {
		t.Fatal(err)
	}
}

func recordRecoverySessions(t *testing.T, predecessor *runrecord.Writer, iteration int, role, session string) {
	t.Helper()
	if err := predecessor.RecordSessions(iteration, role, []string{session}); err != nil {
		t.Fatal(err)
	}
}

func TestRecoveryQuestionRequiresRecordedTextAndRole(t *testing.T) {
	t.Parallel()
	recovery := &orchestration.RecoveryOptions{}
	record := runrecord.Record{State: runrecord.State{Iteration: 3, Activity: runrecord.AwaitingAnswer}}
	if recoveryQuestionFromRecord(record, recovery, runrecord.AwaitingAnswer, runrecord.Gating) {
		t.Fatal("recoveryQuestionFromRecord() accepted a non-Role Activity")
	}
	if recoveryQuestionFromRecord(record, recovery, runrecord.AwaitingAnswer, runrecord.Implementing) {
		t.Fatal("recoveryQuestionFromRecord() accepted an empty question")
	}
	record.State.Question = "Which design should I use?"
	record.Sessions = []runrecord.Session{
		{Role: implementRoleName, Iteration: 3, SessionID: "implement-3"},
		{Role: reviewRoleName, Iteration: 2, SessionID: "previous-review"},
		{Role: reviewRoleName, Iteration: 3, SessionID: "interrupted-review"},
	}
	record.Activities = []runrecord.ActivityEvent{{Type: runrecord.ActivityStart, Start: &runrecord.ActivitySpanStart{Activity: runrecord.Reviewing}}}
	if got, ok := recoveryOptionsFromRecord(record); !ok || got.ReviewerSession != "interrupted-review" {
		t.Fatalf("Recovery awaiting-answer reviewer context = %#v, %t; want interrupted reviewer session", got, ok)
	}
	if role := interruptedRoleActivity(runrecord.Record{Activities: []runrecord.ActivityEvent{{
		Type:  runrecord.ActivityStart,
		Start: &runrecord.ActivitySpanStart{Activity: runrecord.Gating, ParentSpanID: ""},
	}}}); role != "" {
		t.Fatalf("interrupted Role Activity = %q, want no Role for gating", role)
	}
}

func TestRecoveryOptionsKeepPredecessorImplementerHarness(t *testing.T) {
	t.Parallel()
	record := runrecord.Record{
		Directory: "/runs/predecessor",
		Metadata:  runrecord.Metadata{ImplementerHarness: "codex"},
		State:     runrecord.State{Iteration: 3},
		Sessions:  []runrecord.Session{{Role: implementRoleName, Iteration: 3, SessionID: "codex-session"}},
		Activities: []runrecord.ActivityEvent{{
			Type:  runrecord.ActivityStart,
			Start: &runrecord.ActivitySpanStart{Activity: runrecord.Implementing, Iteration: "3"},
		}},
	}
	recovery, ok := recoveryOptionsFromRecord(record)
	if !ok || recovery.ImplementHarness != "codex" || recovery.ImplementSession != "codex-session" {
		t.Fatalf("Recovery context = %#v, %t; want recorded Harness and session", recovery, ok)
	}
}

func TestPublicationRecoveryUsesPredecessorApproveVerdict(t *testing.T) {
	t.Parallel()
	for _, activity := range []runrecord.Activity{runrecord.Committing, runrecord.Pushing, runrecord.Publishing} {
		t.Run(string(activity), func(t *testing.T) {
			record := runrecord.Record{
				Directory: "/runs/predecessor",
				Metadata:  runrecord.Metadata{Branch: "feat/recover-publication", BranchPoint: "base", PublishOnApprove: true},
				State:     runrecord.State{Iteration: 2, Activity: activity},
				Verdicts:  map[int]verdict.Verdict{2: {Status: verdict.Approve, Summary: "Ready to publish."}},
			}
			recovery, ok := recoveryOptionsFromRecord(record)
			if !ok || recovery.Activity != activity || recovery.ApprovedVerdict.Status != verdict.Approve {
				t.Fatalf("recoveryOptionsFromRecord() = %#v, %t; want publication Recovery based on approve Verdict", recovery, ok)
			}
			wantEvidence := filepath.Join(record.Directory, "evidence-2")
			if recovery.EvidenceDirectory != wantEvidence {
				t.Fatalf("Recovery Evidence directory = %q, want Predecessor Evidence %q", recovery.EvidenceDirectory, wantEvidence)
			}
		})
	}
}

func TestRecoverableActivityRejectsUnknownActivity(t *testing.T) {
	t.Parallel()
	if recoverableActivity(runrecord.Activity("unknown")) {
		t.Fatal("recoverableActivity() accepted an unknown Activity")
	}
}

type recoveryTestGateRunner struct {
	result orchestration.GateExecution
	calls  int
	check  func() error
}

func (runner *recoveryTestGateRunner) Run(context.Context, string, string, string) orchestration.GateExecution {
	runner.calls++
	if runner.check != nil {
		if err := runner.check(); err != nil {
			return orchestration.GateExecution{ExitStatus: 1, Output: err.Error()}
		}
	}
	return runner.result
}

func recoveryGateSummary(result string) string {
	return "QUALITY GATE\n  format        " + result + "\n  vet           " + result + "\n  style         " + result + "\n  complexity    " + result + "\n  coverage      " + result + "\n  tests         " + result + "\n  architecture  " + result + "\n"
}

func addBranchPointGate(t *testing.T, root string) {
	t.Helper()
	path := filepath.Join(root, "scripts", "quality.sh")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	commitWorkingTree(t, root, "add fixture Gate")
}

func configureMaxGateAttempts(t *testing.T, root string, limit int) {
	t.Helper()
	configureRecoveryLoopSetting(t, root, "max_gate_attempts", strconv.Itoa(limit))
}

func configureLoopRollover(t *testing.T, root, rollover string) {
	t.Helper()
	configureRecoveryLoopSetting(t, root, "rollover", `"`+rollover+`"`)
}

func configureRecoveryLoopSetting(t *testing.T, root, key, value string) {
	t.Helper()
	path := filepath.Join(root, ".syl", "config.toml")
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	setting := key + " = " + value
	lines := strings.Split(strings.TrimRight(string(contents), "\n"), "\n")
	loopStart, loopEnd := -1, len(lines)
	for index, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			if trimmed == "[loop]" {
				if loopStart >= 0 {
					t.Fatalf("config has duplicate [loop] tables:\n%s", strings.Join(lines, "\n"))
				}
				loopStart = index
			} else if loopStart >= 0 && loopEnd == len(lines) {
				loopEnd = index
			}
		}
	}
	if loopStart < 0 {
		lines = append(lines, "", "[loop]", setting)
	} else {
		settingLine := -1
		for index := loopStart + 1; index < loopEnd; index++ {
			line := strings.TrimSpace(strings.SplitN(lines[index], "#", 2)[0])
			name, _, hasValue := strings.Cut(line, "=")
			if !hasValue || strings.TrimSpace(name) != key {
				continue
			}
			if settingLine >= 0 {
				t.Fatalf("config has duplicate loop.%s settings:\n%s", key, strings.Join(lines, "\n"))
			}
			settingLine = index
		}
		switch {
		case settingLine >= 0:
			lines[settingLine] = setting
		case loopEnd == len(lines):
			lines = append(lines, setting)
		default:
			lines = append(lines, "", "")
			copy(lines[loopEnd+1:], lines[loopEnd:])
			lines[loopEnd] = setting
		}
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func configureRecoveryGateRunner(t *testing.T, fixture *implementLoopFixture, runner orchestration.GateRunner) {
	t.Helper()
	fixture.app = New(fixture.root, fixture.root, testSylHome(t, t.TempDir()), Dependencies{
		Harnesses:  harnessFactories(fixture.harnesses),
		Notifier:   fakeNotifier{},
		GH:         fixedGH(&loopGHRunner{}),
		GateRunner: runner,
	})
}

func writeInterruptedActivity(t *testing.T, runDir string, activity runrecord.Activity) {
	t.Helper()
	if activity == runrecord.AwaitingAnswer {
		activity = runrecord.Implementing
	}
	start, _ := json.Marshal(runrecord.ActivitySpanStart{Type: runrecord.ActivityStart, SpanID: "stopped", Activity: activity, Iteration: "3", Attempt: 2, StartedAt: time.Now()})
	if err := os.WriteFile(filepath.Join(runDir, "activities.jsonl"), append(start, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readGateAttempt(t *testing.T, record runrecord.Record, iteration, number int) string {
	t.Helper()
	for _, artifact := range record.Artifacts {
		if artifact.Kind != runrecord.GateAttemptFile || artifact.Iteration != iteration || artifact.Attempt != number {
			continue
		}
		contents, err := os.ReadFile(filepath.Join(record.Directory, artifact.Name))
		if err != nil {
			t.Fatal(err)
		}
		return string(contents)
	}
	t.Fatalf("Gate attempt %d for iteration %d not found in %#v", number, iteration, record.Artifacts)
	return ""
}

func TestRecoveryEligibility(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		status    runrecord.Status
		host      string
		pid       int
		force     bool
		recovered bool
		wantCode  int
	}{
		{name: "cancelled Run", status: runrecord.Cancelled, wantCode: 0},
		{name: "live local Run refused", status: runrecord.Running, host: hostname(t), pid: os.Getpid(), wantCode: 1},
		{name: "vanished local process", status: runrecord.Running, host: hostname(t), pid: 99999999, wantCode: 0},
		{name: "remote host refused without force", status: runrecord.Running, host: "old-vm", pid: 99999999, wantCode: 1},
		{name: "remote host recovered with force", status: runrecord.Running, host: "old-vm", pid: os.Getpid(), force: true, wantCode: 0},
		{name: "already recovered Run refused", status: runrecord.Failed, recovered: true, wantCode: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newImplementLoopFixture(t)
			gitOutput(t, fixture.root, "switch", "-c", "feat/add-resilient-workflow")
			predecessor := writeRecoveryPredecessor(t, fixture.root, test.status)
			state := runrecord.State{Status: test.status, Iteration: 3, MaxIterations: 5, PID: test.pid, Hostname: test.host, Kind: runrecord.Implement, TicketRef: "#42"}
			if err := predecessor.WriteState(state); err != nil {
				t.Fatal(err)
			}
			if err := predecessor.RecordSessions(3, implementRoleName, []string{"implement-3"}); err != nil {
				t.Fatal(err)
			}
			if test.recovered {
				recovery, err := runrecord.CreateNamedWriter(fixture.root, "20261208T150001.000000000Z-2")
				if err != nil {
					t.Fatal(err)
				}
				if err := recovery.WriteMetadata(runrecord.Spec{Kind: runrecord.Implement, Branch: "feat/add-resilient-workflow", WorkRoot: fixture.root, Predecessor: filepath.Base(predecessor.Directory())}); err != nil {
					t.Fatal(err)
				}
			}
			adapter := &resumingLoopHarness{root: fixture.root, streams: [][]harness.Event{{{Type: harness.EventSession, SessionID: "review-3"}, {Type: harness.EventAssistantText, Text: approveVerdictText}}}}
			fixture.harnesses["codex"], fixture.harnesses["claude"] = adapter, adapter
			fixture.app.deps.GH = fixedGH(&loopGHRunner{})
			commandArgs := []string{"recover", "42"}
			if test.force {
				commandArgs = []string{"recover", "--force", "42"}
			}
			code := fixture.app.Run(context.Background(), commandArgs, &fixture.stdout, &fixture.stderr)
			if code != test.wantCode {
				t.Fatalf("recover exit = %d, want %d; stderr = %s", code, test.wantCode, fixture.stderr.String())
			}
			if test.wantCode == 0 && len(adapter.implementResumeCalls) != 1 {
				t.Fatalf("implement Resume calls = %d, want command to recover", len(adapter.implementResumeCalls))
			}
		})
	}
}

func TestRecoverRefusalsHaveNoSideEffects(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name              string
		status            runrecord.Status
		kind              runrecord.Kind
		host              string
		pid               int
		workRoot          func(string) string
		activity          runrecord.Activity
		missingSession    bool
		recovered         bool
		publicationFailed bool
		wantReason        string
	}{
		{name: "exhausted", status: runrecord.Exhausted, kind: runrecord.Implement, wantReason: "exhausted"},
		{name: "approved", status: runrecord.Approved, kind: runrecord.Implement, wantReason: "approved"},
		{name: "approved publication failed", status: runrecord.Approved, kind: runrecord.Implement, publicationFailed: true, wantReason: "manual publication commands"},
		{name: "review", status: runrecord.Failed, kind: runrecord.Review, wantReason: "no recoverable implement Run"},
		{name: "live local pid", status: runrecord.Running, kind: runrecord.Implement, host: hostname(t), pid: os.Getpid(), wantReason: fmt.Sprintf("host %s with pid %d", hostname(t), os.Getpid())},
		{name: "remote host", status: runrecord.Running, kind: runrecord.Implement, host: "old-vm", pid: 123, wantReason: "host old-vm with pid 123"},
		{name: "missing work root", status: runrecord.Failed, kind: runrecord.Implement, workRoot: func(string) string { return "/missing/predecessor/work-root" }, wantReason: "does not exist"},
		{name: "work root is not a directory", status: runrecord.Failed, kind: runrecord.Implement, workRoot: func(root string) string {
			path := filepath.Join(root, "not-a-directory")
			if err := os.WriteFile(path, []byte("file"), 0o600); err != nil {
				t.Fatal(err)
			}
			return path
		}, wantReason: "restore it as a directory before recovering"},
		{name: "wrong branch", status: runrecord.Failed, kind: runrecord.Implement, workRoot: func(root string) string { gitOutput(t, root, "switch", "-c", "other-branch"); return root }, wantReason: "expected \"feat/add-resilient-workflow\""},
		{name: "detached HEAD", status: runrecord.Failed, kind: runrecord.Implement, workRoot: func(root string) string { gitOutput(t, root, "switch", "--detach", "HEAD"); return root }, wantReason: "check out recorded branch \"feat/add-resilient-workflow\""},
		{name: "already recovered", status: runrecord.Failed, kind: runrecord.Implement, recovered: true, wantReason: "Recovery 20261208T150001.000000000Z-2"},
		{name: "outside recoverable loop activity", status: runrecord.Failed, kind: runrecord.Implement, activity: runrecord.Committing, wantReason: "use `syl implement` to start a new Run"},
		{name: "missing implement session", status: runrecord.Failed, kind: runrecord.Implement, missingSession: true, wantReason: "no recorded implement session at iteration 3; use `syl implement` to start a new Run"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newImplementLoopFixture(t)
			gitOutput(t, fixture.root, "switch", "-c", "feat/add-resilient-workflow")
			predecessor := writeRecoveryPredecessor(t, fixture.root, test.status)
			metadata := runrecord.Spec{Kind: test.kind, Branch: "feat/add-resilient-workflow", WorkRoot: fixture.root, TicketRef: "#42"}
			if test.workRoot != nil {
				metadata.WorkRoot = test.workRoot(fixture.root)
			}
			if err := predecessor.WriteMetadata(metadata); err != nil {
				t.Fatal(err)
			}
			if test.activity != "" {
				activity, _ := json.Marshal(runrecord.ActivitySpanStart{Type: runrecord.ActivityStart, SpanID: "stopped", Activity: test.activity, Iteration: "3", StartedAt: time.Now()})
				if err := os.WriteFile(filepath.Join(predecessor.Directory(), "activities.jsonl"), append(activity, '\n'), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if test.kind == runrecord.Review {
				if err := predecessor.WriteState(runrecord.State{Status: test.status, Iteration: 3, Kind: runrecord.Review, TicketRef: "#42"}); err != nil {
					t.Fatal(err)
				}
			}
			if test.publicationFailed {
				if err := predecessor.WriteSummary(runrecord.SummaryInput{Publication: runrecord.Publication{Status: runrecord.PublicationFailed}}); err != nil {
					t.Fatal(err)
				}
			}
			if test.status == runrecord.Running {
				if err := predecessor.WriteState(runrecord.State{Status: test.status, Iteration: 3, PID: test.pid, Hostname: test.host, Kind: test.kind, TicketRef: "#42"}); err != nil {
					t.Fatal(err)
				}
			}
			if !test.missingSession && test.kind == runrecord.Implement {
				if err := predecessor.RecordSessions(3, implementRoleName, []string{"implement-3"}); err != nil {
					t.Fatal(err)
				}
			}
			if test.recovered {
				recovery, err := runrecord.CreateNamedWriter(fixture.root, "20261208T150001.000000000Z-2")
				if err != nil {
					t.Fatal(err)
				}
				if err := recovery.WriteMetadata(runrecord.Spec{Kind: runrecord.Implement, Branch: metadata.Branch, WorkRoot: fixture.root, Predecessor: filepath.Base(predecessor.Directory())}); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadDir(runrecord.RunsDirectory(fixture.root))
			if err != nil {
				t.Fatal(err)
			}
			adapter := &resumingLoopHarness{root: fixture.root}
			fixture.harnesses["codex"], fixture.harnesses["claude"] = adapter, adapter
			fixture.app.deps.GH = fixedGH(&loopGHRunner{})
			if code := fixture.app.Run(context.Background(), []string{"recover", "42"}, &fixture.stdout, &fixture.stderr); code == 0 || !strings.Contains(fixture.stderr.String(), test.wantReason) {
				t.Fatalf("recover code = %d, stderr = %q; want refusal containing %q", code, fixture.stderr.String(), test.wantReason)
			}
			after, err := os.ReadDir(runrecord.RunsDirectory(fixture.root))
			if err != nil {
				t.Fatal(err)
			}
			if len(after) != len(before) {
				t.Fatalf("Run directories = %d, want unchanged at %d", len(after), len(before))
			}
			active, err := os.ReadDir(filepath.Join(fixture.app.sylHome.String(), "active"))
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if err == nil && len(active) != 0 {
				t.Fatalf("active markers = %v, want none", active)
			}
			if len(adapter.implementResumeCalls) != 0 || len(adapter.resumeCalls) != 0 || len(adapter.requests) != 0 {
				t.Fatalf("Harness calls = implement resumes %d, other resumes %d, runs %d; want none", len(adapter.implementResumeCalls), len(adapter.resumeCalls), len(adapter.requests))
			}
		})
	}
}

func hostname(t *testing.T) string {
	t.Helper()
	value, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func TestRecoverRejectsTicketWithoutPredecessor(t *testing.T) {
	t.Parallel()
	fixture := newImplementLoopFixture(t)
	if err := os.MkdirAll(runrecord.RunsDirectory(fixture.root), 0o755); err != nil {
		t.Fatal(err)
	}
	fixture.app.deps.GH = fixedGH(&loopGHRunner{})
	if code := fixture.app.Run(context.Background(), []string{"recover", "42"}, &fixture.stdout, &fixture.stderr); code == 0 {
		t.Fatal("recover exit = 0, want missing predecessor error")
	}
	if !strings.Contains(fixture.stderr.String(), "no recoverable implement Run") || !strings.Contains(fixture.stderr.String(), "check the ticket number and Run history") {
		t.Fatalf("recover error = %q", fixture.stderr.String())
	}
}

func TestRecoverSelectsLatestRunInTicketChain(t *testing.T) {
	t.Parallel()
	fixture := newImplementLoopFixture(t)
	first := writeRecoverySelectionRun(t, fixture.root, recoverySelectionRun{id: "20261208T150000.000000000Z-1", kind: runrecord.Implement, status: runrecord.Failed, ticketRef: "#7"})
	writeRecoverySelectionRun(t, fixture.root, recoverySelectionRun{id: "20261208T150001.000000000Z-2", kind: runrecord.Implement, status: runrecord.Failed, ticketRef: "#7", predecessor: filepath.Base(first.Directory())})
	adapter := &resumingLoopHarness{root: fixture.root, streams: [][]harness.Event{{{Type: harness.EventSession, SessionID: "review-3"}, {Type: harness.EventAssistantText, Text: approveVerdictText}}}}
	fixture.harnesses["codex"], fixture.harnesses["claude"] = adapter, adapter
	fixture.app.deps.GH = fixedGH(&loopGHRunner{issueNumber: 7})
	if code := fixture.app.Run(context.Background(), []string{"recover", "7"}, &fixture.stdout, &fixture.stderr); code != 0 {
		t.Fatalf("recover exit = %d, stderr = %q", code, fixture.stderr.String())
	}
	recovery := latestRecoveryRecord(t, fixture.root)
	if recovery.Metadata.Predecessor != "20261208T150001.000000000Z-2" {
		t.Fatalf("Recovery Predecessor = %q, want latest chain Run", recovery.Metadata.Predecessor)
	}
	if recovery.State.TicketRef != "#7" {
		t.Fatalf("Recovery ticket = %q, want #7", recovery.State.TicketRef)
	}
}

func TestRecoverTicketDoesNotFallBackFromLatestImplementRun(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		status    runrecord.Status
		omitState bool
		wantError string
	}{
		{name: "approved latest", status: runrecord.Approved, wantError: "status is approved"},
		{name: "state-less latest", omitState: true, wantError: "has no recorded status"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newImplementLoopFixture(t)
			writeRecoverySelectionRun(t, fixture.root, recoverySelectionRun{id: "20261208T150000.000000000Z-1", kind: runrecord.Implement, status: runrecord.Failed, ticketRef: "#42"})
			latestID := "20261208T150001.000000000Z-2"
			if test.omitState {
				latestID = "20261208T150001.000000000Z-42"
			}
			writeRecoverySelectionRun(t, fixture.root, recoverySelectionRun{id: latestID, kind: runrecord.Implement, status: test.status, ticketRef: "#42", omitState: test.omitState})
			if test.omitState {
				record, err := runrecord.NewReader(nil).Read(filepath.Join(runrecord.RunsDirectory(fixture.root), latestID))
				if err != nil {
					t.Fatal(err)
				}
				if record.Metadata.TicketRef != "" || record.State.TicketRef != "" || !runrecord.MatchesTicketReference(record, "#42") {
					t.Fatalf("state-less fixture = metadata ticket %q, state ticket %q; want suffix-only #42 match", record.Metadata.TicketRef, record.State.TicketRef)
				}
			}
			fixture.app.deps.GH = fixedGH(&loopGHRunner{})
			if code := fixture.app.Run(context.Background(), []string{"recover", "42"}, &fixture.stdout, &fixture.stderr); code == 0 || !strings.Contains(fixture.stderr.String(), latestID) || !strings.Contains(fixture.stderr.String(), test.wantError) {
				t.Fatalf("recover code = %d, stderr = %q; want latest Run refusal containing %q", code, fixture.stderr.String(), test.wantError)
			}
			if recoveryCount := countRecoveryRecords(t, fixture.root); recoveryCount != 0 {
				t.Fatalf("Recovery records = %d, want none", recoveryCount)
			}
		})
	}
}

func TestMatchesRecoveryTicketUsesRunIDSuffixWhenTicketDataIsMissing(t *testing.T) {
	t.Parallel()
	record := runrecord.Record{Directory: filepath.Join("runs", "20261208T150001.000000000Z-42")}
	if record.Metadata.TicketRef != "" || record.State.TicketRef != "" {
		t.Fatal("fixture unexpectedly has a ticket reference")
	}
	if !runrecord.MatchesTicketReference(record, "#42") {
		t.Fatal("Run ID suffix did not match ticket #42")
	}
	if runrecord.MatchesTicketReference(record, "#142") {
		t.Fatal("Run ID suffix for ticket #42 also matched ticket #142")
	}
}

func TestRecoverTargetSelection(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name        string
		selection   recoverySelection
		wantRunID   string
		wantErr     string
		includeRuns bool
	}{
		{name: "latest recoverable implement", wantRunID: "20261208T150001.000000000Z-2", includeRuns: true},
		{name: "explicit run", selection: recoverySelection{runID: "20261208T150001.000000000Z-2", hasRunID: true}, wantRunID: "20261208T150001.000000000Z-2", includeRuns: true},
		{name: "unknown run names id", selection: recoverySelection{runID: "missing-run-id", hasRunID: true}, wantErr: "missing-run-id", includeRuns: true},
		{name: "no recoverable runs", wantErr: "no recoverable implement Run exists"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newImplementLoopFixture(t)
			if err := os.MkdirAll(runrecord.RunsDirectory(fixture.root), 0o755); err != nil {
				t.Fatal(err)
			}
			if test.includeRuns {
				writeRecoverySelectionRun(t, fixture.root, recoverySelectionRun{id: "20261208T150000.000000000Z-1", kind: runrecord.Implement, status: runrecord.Failed, ticketRef: "#42"})
				writeRecoverySelectionRun(t, fixture.root, recoverySelectionRun{id: "20261208T150001.000000000Z-2", kind: runrecord.Implement, status: runrecord.Failed, ticketRef: "#42"})
				writeRecoverySelectionRun(t, fixture.root, recoverySelectionRun{id: "20261208T150002.000000000Z-3", kind: runrecord.Implement, status: runrecord.Approved, ticketRef: "#42"})
				writeRecoverySelectionRun(t, fixture.root, recoverySelectionRun{id: "20261208T150003.000000000Z-4", kind: runrecord.Review, status: runrecord.Failed, ticketRef: "#42"})
			}
			records := readSelectionRuns(t, fixture.root)
			search := recoverySearch{ctx: context.Background(), selection: test.selection,
				records: records, reader: runrecord.NewReader(nil), localHost: hostname(t), git: fixture.app.gitRunner}
			target, err := selectRecoveryCandidate(records, search)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("selection error = %v, want %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if target.recovery.Predecessor != test.wantRunID {
				t.Fatalf("selected Run = %q, want %q", target.recovery.Predecessor, test.wantRunID)
			}
		})
	}
}

func TestRecoverWithoutTicketSelectsLatestRecoverableRun(t *testing.T) {
	t.Parallel()
	fixture := newImplementLoopFixture(t)
	writeRecoverySelectionRun(t, fixture.root, recoverySelectionRun{id: "20261208T150000.000000000Z-1", kind: runrecord.Implement, status: runrecord.Failed, ticketRef: "#42"})
	writeRecoverySelectionRun(t, fixture.root, recoverySelectionRun{id: "20261208T150001.000000000Z-2", kind: runrecord.Implement, status: runrecord.Cancelled, ticketRef: "#42"})
	writeRecoverySelectionRun(t, fixture.root, recoverySelectionRun{id: "20261208T150002.000000000Z-3", kind: runrecord.Implement, status: runrecord.Approved, ticketRef: "#42"})
	writeRecoverySelectionRun(t, fixture.root, recoverySelectionRun{id: "20261208T150003.000000000Z-4", kind: runrecord.Review, status: runrecord.Failed, ticketRef: "#42"})
	adapter := &resumingLoopHarness{root: fixture.root, streams: [][]harness.Event{{{Type: harness.EventSession, SessionID: "review-3"}, {Type: harness.EventAssistantText, Text: approveVerdictText}}}}
	fixture.harnesses["codex"], fixture.harnesses["claude"] = adapter, adapter
	fixture.app.deps.GH = fixedGH(&loopGHRunner{})
	if code := fixture.app.Run(context.Background(), []string{"recover"}, &fixture.stdout, &fixture.stderr); code != 0 {
		t.Fatalf("recover exit = %d, stderr = %q", code, fixture.stderr.String())
	}
	if got := latestRecoveryRecord(t, fixture.root).Metadata.Predecessor; got != "20261208T150001.000000000Z-2" {
		t.Fatalf("Recovery Predecessor = %q, want latest recoverable implement Run", got)
	}
}

func TestRecoverWithoutCandidatesRefusesCLI(t *testing.T) {
	t.Parallel()
	fixture := newImplementLoopFixture(t)
	if code := fixture.app.Run(context.Background(), []string{"recover"}, &fixture.stdout, &fixture.stderr); code == 0 {
		t.Fatal("recover exit = 0, want no-candidate refusal")
	}
	if !strings.Contains(fixture.stderr.String(), "no recoverable implement Run exists") {
		t.Fatalf("recover error = %q, want no recoverable Run message", fixture.stderr.String())
	}
}

func TestRecoverRunFlagCLI(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		args    []string
		wantErr string
	}{
		{name: "unknown ID names Run", args: []string{"recover", "--run", "missing-run-id"}, wantErr: "missing-run-id"},
		{name: "ticket and run are exclusive", args: []string{"recover", "42", "--run", "some-run"}, wantErr: "--run cannot be used with a ticket"},
		{name: "empty Run ID is an unknown exact ID", args: []string{"recover", "--run="}, wantErr: "Run  not found"},
		{name: "malformed ticket validated first", args: []string{"recover", "not-a-number"}, wantErr: "invalid ticket reference"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newImplementLoopFixture(t)
			fixture.app.deps.GH = fixedGH(&loopGHRunner{})
			if code := fixture.app.Run(context.Background(), test.args, &fixture.stdout, &fixture.stderr); code == 0 || !strings.Contains(fixture.stderr.String(), test.wantErr) {
				t.Fatalf("recover code = %d, stderr = %q; want refusal containing %q", code, fixture.stderr.String(), test.wantErr)
			}
		})
	}

	fixture := newImplementLoopFixture(t)
	writeRecoverySelectionRun(t, fixture.root, recoverySelectionRun{id: "20261208T150001.000000000Z-2", kind: runrecord.Implement, status: runrecord.Failed, ticketRef: "#42"})
	adapter := &resumingLoopHarness{root: fixture.root, streams: [][]harness.Event{{{Type: harness.EventSession, SessionID: "review-3"}, {Type: harness.EventAssistantText, Text: approveVerdictText}}}}
	fixture.harnesses["codex"], fixture.harnesses["claude"] = adapter, adapter
	fixture.app.deps.GH = fixedGH(&loopGHRunner{})
	if code := fixture.app.Run(context.Background(), []string{"recover", "--run", "20261208T150001.000000000Z-2"}, &fixture.stdout, &fixture.stderr); code != 0 {
		t.Fatalf("recover exit = %d, stderr = %q", code, fixture.stderr.String())
	}
	if got := latestRecoveryRecord(t, fixture.root).Metadata.Predecessor; got != "20261208T150001.000000000Z-2" {
		t.Fatalf("Recovery Predecessor = %q, want selected Run", got)
	}

	fixture = newImplementLoopFixture(t)
	writeRecoverySelectionRun(t, fixture.root, recoverySelectionRun{id: "20261208T150002.000000000Z-3", kind: runrecord.Implement, status: runrecord.Approved, ticketRef: "#42"})
	if code := fixture.app.Run(context.Background(), []string{"recover", "--run", "20261208T150002.000000000Z-3"}, &fixture.stdout, &fixture.stderr); code == 0 || !strings.Contains(fixture.stderr.String(), "status is approved") {
		t.Fatalf("recover ineligible Run code = %d, stderr = %q; want eligibility refusal", code, fixture.stderr.String())
	}

	fixture = newImplementLoopFixture(t)
	writeRecoverySelectionRun(t, fixture.root, recoverySelectionRun{id: "20261208T150002.000000000Z-review", kind: runrecord.Review, status: runrecord.Failed, ticketRef: "#42"})
	if code := fixture.app.Run(context.Background(), []string{"recover", "--run", "20261208T150002.000000000Z-review"}, &fixture.stdout, &fixture.stderr); code == 0 || !strings.Contains(fixture.stderr.String(), "re-run `syl review`") {
		t.Fatalf("recover review Run code = %d, stderr = %q; want review-specific refusal", code, fixture.stderr.String())
	}

	fixture = newImplementLoopFixture(t)
	writeRecoverySelectionRun(t, fixture.root, recoverySelectionRun{id: "20261208T150003.000000000Z-4", kind: runrecord.Implement, status: runrecord.Failed})
	if code := fixture.app.Run(context.Background(), []string{"recover", "--run", "20261208T150003.000000000Z-4"}, &fixture.stdout, &fixture.stderr); code == 0 || !strings.Contains(fixture.stderr.String(), "has no ticket reference") {
		t.Fatalf("recover Run without ticket code = %d, stderr = %q; want missing-ticket refusal", code, fixture.stderr.String())
	}
}

type recoverySelectionRun struct {
	id          string
	kind        runrecord.Kind
	status      runrecord.Status
	ticketRef   string
	predecessor string
	omitState   bool
}

func writeRecoverySelectionRun(t *testing.T, root string, fixture recoverySelectionRun) *runrecord.Writer {
	t.Helper()
	writer, err := runrecord.CreateNamedWriter(root, fixture.id)
	if err != nil {
		t.Fatal(err)
	}
	branch := gitOutput(t, root, "branch", "--show-current")
	if err := writer.WriteMetadata(runrecord.Spec{Kind: fixture.kind, Branch: branch, BranchPoint: gitOutput(t, root, "rev-parse", "HEAD"), WorkRoot: root, TicketRef: fixture.ticketRef, Predecessor: fixture.predecessor}); err != nil {
		t.Fatal(err)
	}
	if !fixture.omitState {
		if err := writer.WriteState(runrecord.State{Status: fixture.status, Iteration: 3, MaxIterations: 5, Kind: fixture.kind, TicketRef: fixture.ticketRef}); err != nil {
			t.Fatal(err)
		}
	}
	if fixture.kind == runrecord.Implement {
		if err := writer.RecordSessions(3, implementRoleName, []string{"implement-session"}); err != nil {
			t.Fatal(err)
		}
		start, _ := json.Marshal(runrecord.ActivitySpanStart{Type: runrecord.ActivityStart, SpanID: "implementing", Activity: runrecord.Implementing, Iteration: "3", StartedAt: time.Now()})
		if err := os.WriteFile(filepath.Join(writer.Directory(), "activities.jsonl"), append(start, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return writer
}

func readSelectionRuns(t *testing.T, root string) []runrecord.Record {
	t.Helper()
	reader := runrecord.NewReader(nil)
	directories, err := reader.Directories(root)
	if err != nil {
		t.Fatal(err)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(directories)))
	return readRecoveryRecords(reader, directories)
}

func latestRecoveryRecord(t *testing.T, root string) runrecord.Record {
	t.Helper()
	for _, record := range readSelectionRuns(t, root) {
		if record.Metadata.Predecessor != "" {
			return record
		}
	}
	t.Fatal("no Recovery record found")
	return runrecord.Record{}
}

func countRecoveryRecords(t *testing.T, root string) int {
	t.Helper()
	count := 0
	for _, record := range readSelectionRuns(t, root) {
		if record.Metadata.Predecessor != "" {
			count++
		}
	}
	return count
}

func TestRecoverySharesIterationBudget(t *testing.T) {
	t.Parallel()
	for _, limit := range []int{5, 6} {
		t.Run(fmt.Sprintf("max_%d", limit), func(t *testing.T) {
			fixture := newImplementLoopFixture(t)
			configureBannerMaxIterations(t, fixture.root, limit)
			gitOutput(t, fixture.root, "switch", "-c", "feat/add-resilient-workflow")
			predecessor := writeRecoveryPredecessor(t, fixture.root, runrecord.Failed)
			if err := predecessor.RecordSessions(3, implementRoleName, []string{"implement-session-3"}); err != nil {
				t.Fatal(err)
			}
			if err := predecessor.RecordSessions(2, reviewRoleName, []string{"review-session-2"}); err != nil {
				t.Fatal(err)
			}
			writePriorFinding(t, predecessor.Directory())
			adapter := &resumingLoopHarness{root: fixture.root}
			for iteration := 3; iteration <= limit; iteration++ {
				adapter.resumes = append(adapter.resumes, []harness.Event{
					{Type: harness.EventSession, SessionID: fmt.Sprintf("review-session-%d", iteration)},
					{Type: harness.EventAssistantText, Text: "VERDICT: revise\nSUMMARY: Continue revising\nFINDINGS:\n- [blocking] change.go:1 — keep revising\n"},
				})
			}
			fixture.harnesses["codex"], fixture.harnesses["claude"] = adapter, adapter
			fixture.app.workRoot = "different-root"
			fixture.app.deps.Harnesses = func(string) map[string]harness.Adapter { return fixture.harnesses }
			fixture.app.deps.GH = fixedGH(&loopGHRunner{})
			if code := fixture.app.Run(context.Background(), []string{"recover", "42"}, &fixture.stdout, &fixture.stderr); code == 0 {
				t.Fatal("recover exit = 0, want exhaustion after revise at configured limit")
			}
			wantIterations := limit - 2
			if len(adapter.implementResumeCalls) != wantIterations || len(adapter.resumeCalls) != wantIterations {
				t.Fatalf("implement resumes/reviewer resumes = %d/%d, want %d/%d; stderr=%s", len(adapter.implementResumeCalls), len(adapter.resumeCalls), wantIterations, wantIterations, fixture.stderr.String())
			}
			for index, call := range adapter.implementResumeCalls {
				finding := "keep revising"
				if index == 0 {
					finding = "finish prior finding"
				}
				if !strings.Contains(call.request.Prompt, finding) {
					t.Errorf("implement prompt = %q, missing carried finding %q", call.request.Prompt, finding)
				}
			}
			var recovery runrecord.Record
			entries, err := os.ReadDir(runrecord.RunsDirectory(fixture.root))
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				candidate, readErr := runrecord.NewReader(nil).Read(filepath.Join(runrecord.RunsDirectory(fixture.root), entry.Name()))
				if readErr == nil && candidate.Metadata.Predecessor != "" {
					recovery = candidate
				}
			}
			if recovery.State.Status != runrecord.Exhausted || recovery.State.Iteration != limit {
				t.Fatalf("Recovery state = %#v, want exhausted at iteration %d", recovery.State, limit)
			}
			var gotIterations []int
			for _, session := range recovery.Sessions {
				if session.Role == implementRoleName {
					gotIterations = append(gotIterations, session.Iteration)
				}
			}
			wantIterationsRecorded := make([]int, wantIterations)
			for index := range wantIterationsRecorded {
				wantIterationsRecorded[index] = index + 3
			}
			if !reflect.DeepEqual(gotIterations, wantIterationsRecorded) {
				t.Fatalf("implement session iterations = %v, want %v", gotIterations, wantIterationsRecorded)
			}
		})
	}
}

func writeRecoveryPredecessor(t *testing.T, origin string, status runrecord.Status) *runrecord.Writer {
	t.Helper()
	writer, err := runrecord.CreateNamedWriter(origin, "20261208T150000.000000000Z-1")
	if err != nil {
		t.Fatal(err)
	}
	branchPoint := "base"
	if _, err := os.Stat(filepath.Join(origin, ".git")); err == nil {
		branchPoint = gitOutput(t, origin, "rev-parse", "HEAD")
	}
	if err := writer.WriteMetadata(runrecord.Spec{Kind: runrecord.Implement, Branch: "feat/add-resilient-workflow", BranchPoint: branchPoint, WorkRoot: origin}); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteState(runrecord.State{Status: status, Iteration: 3, MaxIterations: 5, PID: os.Getpid(), Kind: runrecord.Implement, TicketRef: "#42"}); err != nil {
		t.Fatal(err)
	}
	start, _ := json.Marshal(runrecord.ActivitySpanStart{Type: runrecord.ActivityStart, SpanID: "implementing", Activity: runrecord.Implementing, Iteration: "3", StartedAt: time.Now()})
	if err := os.WriteFile(filepath.Join(writer.Directory(), "activities.jsonl"), append(start, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	return writer
}

func writePriorFinding(t *testing.T, runDir string) {
	t.Helper()
	contents := "VERDICT: revise\nSUMMARY: Prior feedback\nFINDINGS:\n- [blocking] change.go:1 — finish prior finding\n"
	if err := os.WriteFile(filepath.Join(runDir, runrecord.ArtifactName(runrecord.VerdictFile, 2)), []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}
