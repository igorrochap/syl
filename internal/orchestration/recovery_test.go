package orchestration

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/harness"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/sylhome"
	"github.com/igorrochap/syl/internal/tracker"
	"github.com/igorrochap/syl/internal/verdict"
)

func TestAnswerRecoveryQuestionUsesQuestionHandler(t *testing.T) {
	implementer := &scriptedConversationAdapter{resumes: [][]harness.Event{implementerTurnEvents("implement-2")}}
	questions := NewQuestionHandler(strings.NewReader("Use option A.\n"), io.Discard, "#42", nil, nil)
	outcome := runRolloverScenario(t, rolloverScenario{
		maxIterations: 1, implementer: implementer, questions: questions,
		verdicts: []string{approveVerdict}, gateResults: passingGates(1),
		recovery: &RecoveryOptions{
			Iteration: 1, Activity: runrecord.AwaitingAnswer, ImplementSession: "implement-2",
			ImplementHarness: "codex", Question: "Which option?", QuestionRole: implementRole,
		},
	})
	if outcome.err != nil {
		t.Fatalf("RunImplement() error = %v", outcome.err)
	}
	if len(implementer.resumeCalls) != 1 || !strings.Contains(implementer.resumeCalls[0].prompt, "Answer to your pending question: Use option A.") {
		t.Fatalf("implementer resume = %#v, want answer from QuestionHandler in first entry turn", implementer.resumeCalls)
	}
}

func TestAnswerRecoveryQuestionSkipsNonEntryIteration(t *testing.T) {
	position := recoveryEntryPosition(&RecoveryOptions{Iteration: 2, Question: "Which option?", QuestionRole: implementRole})
	turn := implementImplementerTurn{
		shared:    &implementLoopShared{entry: &position},
		questions: NewQuestionHandler(strings.NewReader("unexpected answer\n"), io.Discard, "#42", nil, nil),
	}
	answer, err := answerEntryQuestion(context.Background(), turn, 1)
	if err != nil || answer != "" {
		t.Fatalf("answerEntryQuestion() for non-entry iteration = (%q, %v), want empty answer and no error", answer, err)
	}
}

func TestCompletingRecoveryPrintsItsPredecessor(t *testing.T) {
	recorder := newMemoryRunRecorder()
	output := &strings.Builder{}
	run := implementRunState{
		recorder: recorder,
		runState: newRunStateTracker(recorder, newRunState(RunSpec{Kind: runrecord.Implement, MaxIterations: 1})),
	}
	err := completeImplementRun(context.Background(), ImplementOptions{
		Output: output, Recovery: &RecoveryOptions{Predecessor: "predecessor-345"},
	}, run, implementSummary{
		iterations: 1, final: verdict.Verdict{Status: verdict.Approve, Summary: "continued"},
	})
	if err != nil {
		t.Fatalf("complete Recovery: %v", err)
	}
	if !strings.Contains(output.String(), "Recovery of: predecessor-345") {
		t.Fatalf("Recovery summary output = %q, want its Predecessor ID", output.String())
	}
}

func TestInterruptedHandoffWarningNamesIterationsAndSessionBehavior(t *testing.T) {
	for _, test := range []struct {
		name, session, predecessorHarness, configuredHarness, want string
	}{
		{name: "matching harness resumes session", session: "implement-2", predecessorHarness: "codex", configuredHarness: "codex", want: "iteration 3 resumes the same implementer session"},
		{name: "changed harness starts fresh", session: "implement-2", predecessorHarness: "claude", configuredHarness: "codex", want: "iteration 3 starts a fresh implementer session"},
	} {
		t.Run(test.name, func(t *testing.T) {
			output := &strings.Builder{}
			printInterruptedHandoffWarning(output, &RecoveryOptions{InterruptedHandoff: true, Iteration: 3, ImplementSession: test.session, ImplementHarness: test.predecessorHarness}, test.configuredHarness)
			want := "iteration 2 handoff was interrupted; " + test.want
			if !strings.Contains(output.String(), want) {
				t.Fatalf("warning = %q, want %q", output.String(), want)
			}
		})
	}
	printInterruptedHandoffWarning(io.Discard, nil, "")
}

func TestInterruptedHandoffPromptDescribesHandoffInterruption(t *testing.T) {
	position := recoveryEntryPosition(&RecoveryOptions{Iteration: 3, Activity: runrecord.Implementing, InterruptedHandoff: true})
	got := recoveryImplementerPrompt("Implement the findings.", implementTurnParams{iteration: 3, entrySessionTurn: true}, &position)
	if !strings.Contains(got, "previous handoff turn was interrupted") || strings.Contains(got, "previous implementer turn was interrupted") {
		t.Fatalf("Recovery prompt = %q, want handoff interruption context", got)
	}
}

func TestRecoveryReviewStartsFreshReviewerSession(t *testing.T) {
	recovery := &RecoveryOptions{Iteration: 2, Activity: runrecord.Reviewing, ReviewerSession: "partial-review"}
	position := recoveryEntryPosition(recovery)
	if got := position.reviewerSession(2, "partial-review"); got != "" {
		t.Fatalf("reviewer session = %q, want a fresh review", got)
	}
	if got := position.reviewerSession(3, "previous-review"); got != "previous-review" {
		t.Fatalf("next iteration reviewer session = %q, want previous-review", got)
	}
}

func TestRecoveryAtIterationZeroNeverShowsRolloverAnnotation(t *testing.T) {
	implementer := &scriptedConversationAdapter{
		runs:    [][]harness.Event{implementerTurnEvents("implement-1")},
		resumes: [][]harness.Event{implementerTurnEvents("implement-2")},
	}
	outcome := runRolloverScenario(t, rolloverScenario{
		maxIterations: 2, implementer: implementer, verdicts: []string{reviseVerdict, approveVerdict},
		gateResults: passingGates(2), recovery: &RecoveryOptions{Iteration: 0},
	})
	if outcome.err != nil || outcome.final.Status != verdict.Approve {
		t.Fatalf("Recovery result = (%q, %v), want approve", outcome.final.Status, outcome.err)
	}
	if strings.Contains(outcome.output, "fresh session, seeded from handoff") || strings.Contains(outcome.output, " · resumed session") {
		t.Fatalf("Recovery output contains a Rollover annotation: %q", outcome.output)
	}
}

func TestReviewRecoveryNextIterationDoesNotCallImplementerTurnInterrupted(t *testing.T) {
	position := recoveryEntryPosition(&RecoveryOptions{Iteration: 2, Activity: runrecord.Reviewing, ImplementSession: "implement-2"})
	turn := implementImplementerTurn{
		ticket: tracker.Ticket{Number: 42},
		shared: &implementLoopShared{entry: &position},
	}
	got := turn.prompt(implementTurnParams{iteration: 3, entrySessionTurn: true})
	if strings.Contains(got, "previous implementer turn was interrupted") {
		t.Fatalf("next-iteration prompt = %q, want no interrupted implementer instructions", got)
	}
}

func TestOrdinaryStalledResumeFailureDoesNotStartFreshSession(t *testing.T) {
	stall := &harness.SessionStalledError{SessionID: "implement-session", Limit: harness.NoProgressLimit}
	implementer := &scriptedConversationAdapter{
		resumes: [][]harness.Event{
			{{Type: harness.EventSession, SessionID: "implement-session"}, {Type: harness.EventAssistantText, Text: "First resume stalled."}},
			{{Type: harness.EventSession, SessionID: "implement-session"}, {Type: harness.EventAssistantText, Text: "Second resume stalled."}},
		},
		resumeWaitErrors: []error{stall, stall},
	}
	_, err := runImplementRoleWithResumeFallback(context.Background(), implementer, implementExecutionOptions{
		request: harness.Request{Prompt: "Continue the implementation."}, initialSessionID: "implement-session",
		output: io.Discard, mode: ParsedHarnessOutput,
	})
	if err == nil || !strings.Contains(err.Error(), "resume stalled implementer session") {
		t.Fatalf("resume error = %v, want stalled resume failure", err)
	}
	if implementer.runCalls != 0 || len(implementer.resumeCalls) != 2 {
		t.Fatalf("implementer calls = (%d runs, %d resumes), want no fresh run after two stalled resumes", implementer.runCalls, len(implementer.resumeCalls))
	}
}

func TestReviewQuestionAnswerIsSentWhenReviewerResumes(t *testing.T) {
	root := t.TempDir()
	recovery := &RecoveryOptions{
		Iteration: 1, Activity: runrecord.AwaitingAnswer, ReviewerSession: "review-2", BranchPoint: "abc123",
		Question: "Which option should I use?", QuestionRole: reviewRole,
	}
	reviewer := &scriptedConversationAdapter{resumes: [][]harness.Event{{
		{Type: harness.EventSession, SessionID: "review-2"},
		{Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"},
	}}}
	err := RunImplement(context.Background(), ImplementOptions{
		OriginRoot: root, WorkRoot: root,
		OpenRun: NewDiskRunOpener(root, sylhome.Dir{}, io.Discard),
		ProjectConfig: config.Config{Roles: config.RolesConfig{
			Implement: config.RoleConfig{Harness: config.HarnessCodex},
			Review:    config.RoleConfig{Harness: config.HarnessClaude},
		}, Loop: config.LoopConfig{MaxIterations: 1}},
		IssueTracker: branchSetupTracker{}, Ticket: tracker.Ticket{Number: 42},
		Implementer: &capturingImplementAdapter{response: "implementation complete"}, Reviewer: reviewer,
		Git: &implementRunGit{}, OriginGit: &implementRunGit{},
		Input: strings.NewReader("Use option A.\n"), Output: io.Discard,
		Recovery: recovery,
	})
	if err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}
	if len(reviewer.resumeCalls) != 1 || reviewer.resumeCalls[0].sessionID != "review-2" {
		t.Fatalf("review resume calls = %#v, want one resume of review-2", reviewer.resumeCalls)
	}
	if !strings.Contains(reviewer.resumeCalls[0].prompt, "Answer to your pending question: Use option A.") {
		t.Fatalf("review resume prompt = %q, want the submitted answer", reviewer.resumeCalls[0].prompt)
	}
	if recovery.QuestionAnswer != "" {
		t.Fatalf("caller recovery QuestionAnswer = %q, want it unchanged", recovery.QuestionAnswer)
	}
}

func TestRecoveryStartsFreshClaudeSessionWhenHarnessChanged(t *testing.T) {
	implementer := &scriptedConversationAdapter{runs: [][]harness.Event{implementerTurnEvents("fresh-claude")}}
	outcome := runRolloverScenario(t, rolloverScenario{
		maxIterations: 1, claude: true, implementer: implementer, verdicts: []string{approveVerdict},
		gateResults: passingGates(1),
		recovery:    &RecoveryOptions{Iteration: 1, Activity: runrecord.Implementing, ImplementSession: "codex-session", ImplementHarness: "codex"},
		onWorkRoot:  recoverySeedWorkRoot(t),
	})
	if outcome.err != nil || outcome.final.Status != verdict.Approve {
		t.Fatalf("Recovery result = (%q, %v), want approve", outcome.final.Status, outcome.err)
	}
	if len(implementer.resumeCalls) != 0 || implementer.runCalls != 1 {
		t.Fatalf("implementer calls = (%d runs, %d resumes), want one fresh session and no resume", implementer.runCalls, len(implementer.resumeCalls))
	}
	request := implementer.runRequests[0]
	assertContainsAll(t, request.Prompt, rolloverTicket.Title, rolloverTicket.Body, "current diff content")
	assertContainsAll(t, outcome.output, "starts a fresh implementer session", "configured implementer Harness is \"claude\"")
}

func TestRecoveryResumesSameHarnessWithCurrentModelAndEffort(t *testing.T) {
	implementer := &scriptedConversationAdapter{resumes: [][]harness.Event{implementerTurnEvents("resumed-session")}}
	outcome := runRolloverScenario(t, rolloverScenario{
		maxIterations: 1, implementer: implementer, verdicts: []string{approveVerdict}, gateResults: passingGates(1),
		model: "gpt-new", effort: "low",
		recovery: &RecoveryOptions{Iteration: 1, Activity: runrecord.Implementing, ImplementSession: "codex-session", ImplementHarness: "codex"},
	})
	if outcome.err != nil || outcome.final.Status != verdict.Approve {
		t.Fatalf("Recovery result = (%q, %v), want approve", outcome.final.Status, outcome.err)
	}
	if implementer.runCalls != 0 || len(implementer.resumeCalls) != 1 || implementer.resumeCalls[0].sessionID != "codex-session" {
		t.Fatalf("implementer calls = (%d runs, %#v resumes), want old session resumed", implementer.runCalls, implementer.resumeCalls)
	}
	if got := implementer.resumeCalls[0]; got.model != "gpt-new" || got.effort != "low" {
		t.Fatalf("resume model/effort = (%q, %q), want current Role config", got.model, got.effort)
	}
	if !strings.Contains(outcome.output, "resumed implementer session codex-session") {
		t.Fatalf("terminal output = %q, want resumed-session path", outcome.output)
	}
}

func TestRecoveryFallsBackToSeededFreshSessionWhenResumeFails(t *testing.T) {
	implementer := &scriptedConversationAdapter{
		runs:              [][]harness.Event{implementerTurnEvents("fresh-after-error")},
		resumes:           [][]harness.Event{{}},
		resumeStartErrors: []error{errors.New("session unavailable")},
	}
	outcome := runRolloverScenario(t, rolloverScenario{
		maxIterations: 1, implementer: implementer, verdicts: []string{approveVerdict}, gateResults: passingGates(1),
		recovery: &RecoveryOptions{
			Iteration: 1, Activity: runrecord.Implementing, ImplementSession: "codex-session", ImplementHarness: "codex",
			Findings: []verdict.Finding{{Kind: verdict.Blocking, Location: "worker.go", Issue: "carry this finding"}},
		},
		onWorkRoot: recoverySeedWorkRoot(t),
	})
	if outcome.err != nil || outcome.final.Status != verdict.Approve {
		t.Fatalf("Recovery result = (%q, %v), want approve in the same Run", outcome.final.Status, outcome.err)
	}
	if implementer.runCalls != 1 || len(implementer.resumeCalls) != 1 {
		t.Fatalf("implementer calls = (%d runs, %d resumes), want one failed resume then one fresh session", implementer.runCalls, len(implementer.resumeCalls))
	}
	assertContainsAll(t, implementer.runRequests[0].Prompt, rolloverTicket.Title, rolloverTicket.Body, "carry this finding", "current diff content")
	assertContainsAll(t, outcome.output, "fresh implementer session", "resume failed:", "session unavailable")
}

func TestRecoveryFallsBackWhenResumedStreamFails(t *testing.T) {
	implementer := &scriptedConversationAdapter{
		runs:             [][]harness.Event{implementerTurnEvents("fresh-after-stream-error")},
		resumes:          [][]harness.Event{implementerTurnEvents("codex-session")},
		resumeWaitErrors: []error{errors.New("session no longer exists")},
	}
	outcome := runRolloverScenario(t, rolloverScenario{
		maxIterations: 1, implementer: implementer, verdicts: []string{approveVerdict}, gateResults: passingGates(1),
		recovery:   &RecoveryOptions{Iteration: 1, Activity: runrecord.Implementing, ImplementSession: "codex-session", ImplementHarness: "codex"},
		onWorkRoot: recoverySeedWorkRoot(t),
	})
	if outcome.err != nil || outcome.final.Status != verdict.Approve {
		t.Fatalf("Recovery result = (%q, %v), want approve after asynchronous resume failure", outcome.final.Status, outcome.err)
	}
	if implementer.runCalls != 1 || len(implementer.resumeCalls) != 1 {
		t.Fatalf("implementer calls = (%d runs, %d resumes), want fresh fallback after stream failure", implementer.runCalls, len(implementer.resumeCalls))
	}
	assertContainsAll(t, implementer.runRequests[0].Prompt, "current diff content", rolloverTicket.Body)
	assertContainsAll(t, outcome.output, "fresh implementer session", "session no longer exists")
}

func TestRecoveryFallsBackWhenStalledResumeRecoveryFails(t *testing.T) {
	firstStall := &harness.SessionStalledError{
		SessionID: "codex-session", Limit: harness.NoProgressLimit, StateSummary: "predecessor resume stalled",
	}
	secondStall := &harness.SessionStalledError{
		SessionID: "codex-session", Limit: harness.NoProgressLimit, StateSummary: "stalled-session retry failed",
	}
	implementer := &scriptedConversationAdapter{
		runs: [][]harness.Event{implementerTurnEvents("fresh-after-stalled-resume")},
		resumes: [][]harness.Event{
			implementerTurnEvents("codex-session"),
			implementerTurnEvents("codex-session"),
		},
		resumeWaitErrors: []error{firstStall, secondStall},
	}
	outcome := runRolloverScenario(t, rolloverScenario{
		maxIterations: 1, implementer: implementer, verdicts: []string{approveVerdict}, gateResults: passingGates(1),
		recovery:   &RecoveryOptions{Iteration: 1, Activity: runrecord.Implementing, ImplementSession: "codex-session", ImplementHarness: "codex"},
		onWorkRoot: recoverySeedWorkRoot(t),
	})
	if outcome.err != nil || outcome.final.Status != verdict.Approve {
		t.Fatalf("Recovery result = (%q, %v), want approve after stalled-session fallback", outcome.final.Status, outcome.err)
	}
	if implementer.runCalls != 1 || len(implementer.resumeCalls) != 2 {
		t.Fatalf("implementer calls = (%d runs, %d resumes), want two stalled resumes then one fresh run", implementer.runCalls, len(implementer.resumeCalls))
	}
	assertContainsAll(t, implementer.runRequests[0].Prompt, rolloverTicket.Title, rolloverTicket.Body, "current diff content")
	assertContainsAll(t, outcome.output, "fresh implementer session", "stalled-session retry failed")
}

func TestRecoveryWithoutRecordedSessionStartsSeededFreshSession(t *testing.T) {
	implementer := &scriptedConversationAdapter{runs: [][]harness.Event{implementerTurnEvents("fresh-without-predecessor-session")}}
	outcome := runRolloverScenario(t, rolloverScenario{
		maxIterations: 1, implementer: implementer, verdicts: []string{approveVerdict}, gateResults: passingGates(1),
		recovery:   &RecoveryOptions{Iteration: 1, Activity: runrecord.Implementing, ImplementHarness: "codex"},
		onWorkRoot: recoverySeedWorkRoot(t),
	})
	if outcome.err != nil || outcome.final.Status != verdict.Approve {
		t.Fatalf("Recovery result = (%q, %v), want approve", outcome.final.Status, outcome.err)
	}
	if len(implementer.resumeCalls) != 0 || implementer.runCalls != 1 {
		t.Fatalf("implementer calls = (%d runs, %d resumes), want fresh session without resume", implementer.runCalls, len(implementer.resumeCalls))
	}
	assertContainsAll(t, outcome.output, "fresh implementer session", "no recorded implementer session ID")
	assertContainsAll(t, implementer.runRequests[0].Prompt, "current diff content", rolloverTicket.Body)
}

func TestRecoveryAfterReviewUsesCurrentHarnessOnNextIteration(t *testing.T) {
	implementer := &scriptedConversationAdapter{runs: [][]harness.Event{implementerTurnEvents("fresh-claude")}}
	outcome := runRolloverScenario(t, rolloverScenario{
		maxIterations: 2, claude: true, implementer: implementer,
		verdicts: []string{reviseVerdict, approveVerdict}, gateResults: passingGates(2),
		recovery:   &RecoveryOptions{Iteration: 1, Activity: runrecord.Reviewing, ImplementSession: "codex-session", ImplementHarness: "codex"},
		onWorkRoot: recoverySeedWorkRoot(t),
	})
	if outcome.err != nil || outcome.final.Status != verdict.Approve {
		t.Fatalf("Recovery result = (%q, %v), want approve", outcome.final.Status, outcome.err)
	}
	if len(implementer.resumeCalls) != 0 || implementer.runCalls != 1 {
		t.Fatalf("implementer calls = (%d runs, %d resumes), want fresh Claude turn after Recovery review", implementer.runCalls, len(implementer.resumeCalls))
	}
	assertContainsAll(t, implementer.runRequests[0].Prompt, rolloverTicket.Title, rolloverTicket.Body, "worker.go")
	assertContainsAll(t, outcome.output, "configured implementer Harness is \"claude\"")
}

func TestRecoveryGateAttemptsResumeOnlyTheFirstRecoverySession(t *testing.T) {
	red := GateExecution{ExitStatus: 1, Output: qualitySummary("FAIL")}
	for _, test := range []struct {
		name        string
		claude      bool
		wantRuns    int
		wantResumes []string
	}{
		{name: "same Harness", wantResumes: []string{"codex-session", "codex-session"}},
		{name: "changed Harness", claude: true, wantRuns: 1, wantResumes: []string{"fresh-claude"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			implementer := &scriptedConversationAdapter{
				runs:    [][]harness.Event{implementerTurnEvents("fresh-claude")},
				resumes: [][]harness.Event{implementerTurnEvents("codex-session"), implementerTurnEvents("codex-session")},
			}
			outcome := runRolloverScenario(t, rolloverScenario{
				maxIterations: 1, maxGateAttempts: 4, claude: test.claude, implementer: implementer,
				verdicts: []string{approveVerdict}, gateResults: []GateExecution{red, red, {Output: qualitySummary("PASS")}},
				recovery: &RecoveryOptions{Iteration: 1, Activity: runrecord.Gating, GateAttempt: 1, ImplementSession: "codex-session", ImplementHarness: "codex"},
			})
			if outcome.err != nil || outcome.final.Status != verdict.Approve {
				t.Fatalf("Recovery result = (%q, %v), want approve", outcome.final.Status, outcome.err)
			}
			if implementer.runCalls != test.wantRuns || len(implementer.resumeCalls) != len(test.wantResumes) {
				t.Fatalf("implementer calls = (%d runs, %#v resumes), want %d runs and %d resumes", implementer.runCalls, implementer.resumeCalls, test.wantRuns, len(test.wantResumes))
			}
			for index, want := range test.wantResumes {
				if got := implementer.resumeCalls[index].sessionID; got != want {
					t.Errorf("resume %d session = %q, want %q", index+1, got, want)
				}
			}
		})
	}
}

func recoverySeedWorkRoot(t *testing.T) func(string) {
	t.Helper()
	return func(root string) {
		if err := os.WriteFile(filepath.Join(root, "recovery-seed.txt"), []byte("current diff content\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
