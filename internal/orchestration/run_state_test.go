package orchestration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/harness"
	"github.com/igorrochap/syl/internal/harness/claude"
	"github.com/igorrochap/syl/internal/harness/claude/transcript"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/sylhome"
	"github.com/igorrochap/syl/internal/tracker"
)

func TestRunStateTrackerRejectsInvalidActivitySpanLifecycle(t *testing.T) {
	now := time.Date(2026, time.November, 23, 18, 0, 0, 0, time.UTC)
	newTracker := func() *runStateTracker {
		return newRunStateTracker(newMemoryRunRecorder(), newRunState(RunSpec{Kind: runrecord.Implement}))
	}

	t.Run("end with no open span", func(t *testing.T) {
		tracker := newTracker()
		err := tracker.endActivitySpan(runrecord.ActivitySpanEnd{SpanID: "span-000001", EndedAt: now, Outcome: string(activitySpanCompleted)})
		if err == nil || !strings.Contains(err.Error(), "no span is open") {
			t.Fatalf("endActivitySpan() error = %v, want no-open-span error", err)
		}
	})

	t.Run("end a non-innermost span", func(t *testing.T) {
		tracker := newTracker()
		opened, err := tracker.startActivitySpan(1, runrecord.Implementing, "1/1 — implementing", now)
		if err != nil {
			t.Fatal(err)
		}
		err = tracker.endActivitySpan(runrecord.ActivitySpanEnd{SpanID: "span-other", EndedAt: now, Outcome: string(activitySpanCompleted)})
		if err == nil || !strings.Contains(err.Error(), opened.SpanID) {
			t.Fatalf("endActivitySpan() error = %v, want innermost-open-span mismatch", err)
		}
	})

	t.Run("start after finalization", func(t *testing.T) {
		tracker := newTracker()
		tracker.finish(runrecord.Approved)
		_, err := tracker.startActivitySpan(1, runrecord.Implementing, "1/1 — implementing", now)
		if err == nil || !strings.Contains(err.Error(), "after Run finished") {
			t.Fatalf("startActivitySpan() error = %v, want finalized-Run error", err)
		}
	})
}

func TestRunImplementRecordsRunStateLifecycle(t *testing.T) {
	root := t.TempDir()
	var observations []runrecord.State
	readState := func() runrecord.State {
		t.Helper()
		path := onlyRunStatePath(t, root)
		state, err := runrecord.Read(path)
		if err != nil {
			t.Fatalf("read run state: %v", err)
		}
		return state
	}
	assertLatestActivitySpanOpen := func() {
		t.Helper()
		path := onlyRunStatePath(t, root)
		record, err := runrecord.NewReader(nil).Read(filepath.Dir(path))
		if err != nil {
			t.Fatalf("read Run activity log during Role turn: %v", err)
		}
		if len(record.Activities) == 0 || record.Activities[len(record.Activities)-1].Type != runrecord.ActivityStart {
			t.Fatalf("latest Activity log events = %#v, want a persisted open span before Role turn ends", record.Activities)
		}
	}
	implementer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "implement-1"},
			{Type: harness.EventAssistantText, Text: "implemented"},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "implement-1"},
			{Type: harness.EventAssistantText, Text: "revised"},
		}},
		runHooks: []func(harness.Request){func(request harness.Request) {
			assertLatestActivitySpanOpen()
			if request.SandboxMode != config.SandboxModeWorkspaceWrite {
				t.Fatalf("implementer sandbox = %q, want workspace-write", request.SandboxMode)
			}
			if request.Completion != harness.CompletionTurnEnd {
				t.Fatalf("implementer completion = %v, want turn end", request.Completion)
			}
			observations = append(observations, readState())
		}},
		resumeHooks: []func(harness.Request){func(request harness.Request) {
			assertLatestActivitySpanOpen()
			if request.SandboxMode != config.SandboxModeWorkspaceWrite {
				t.Fatalf("implementer sandbox = %q, want workspace-write", request.SandboxMode)
			}
			if request.Completion != harness.CompletionTurnEnd {
				t.Fatalf("implementer completion = %v, want turn end", request.Completion)
			}
			if !strings.Contains(request.Prompt, "file.go (location unverified)") {
				t.Fatalf("implementer prompt = %q, want checked blocking finding location", request.Prompt)
			}
			observations = append(observations, readState())
		}},
	}
	var recoveryState runrecord.State
	var nextReviewState runrecord.State
	reviewer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: "Standards and Spec reports are ready."},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: "VERDICT: revise\nSUMMARY: Fix required\nFINDINGS:\n- [blocking] file.go:1 — fix it\n"},
		}, {
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"},
		}},
		runWaitErrors: []error{&harness.SessionStalledError{
			SessionID:    "review-1",
			Limit:        harness.StallWindowLimit,
			StateSummary: "Task notifications: 2 enqueued, 0 dequeued or removed\nSubagents: 2 total, 2 finished",
			Reports: []harness.SubagentReport{
				{Path: "/claude/agent-standards.jsonl", Text: "No standards findings."},
				{Path: "/claude/agent-spec.jsonl", Text: "Validation is missing."},
			},
		}},
		runHooks: []func(harness.Request){func(request harness.Request) {
			assertLatestActivitySpanOpen()
			if request.SandboxMode != config.SandboxModeReadOnly {
				t.Fatalf("reviewer sandbox = %q, want read-only", request.SandboxMode)
			}
			if request.Completion != harness.CompletionReviewVerdict {
				t.Fatalf("reviewer completion = %v, want review verdict", request.Completion)
			}
			observations = append(observations, readState())
		}},
		resumeHooks: []func(harness.Request){
			func(request harness.Request) {
				assertLatestActivitySpanOpen()
				if request.SandboxMode != config.SandboxModeReadOnly || request.Completion != harness.CompletionReviewVerdict {
					t.Fatalf("review recovery request = %#v, want read-only review", request)
				}
				if !strings.Contains(request.Prompt, "No standards findings.") || !strings.Contains(request.Prompt, "Validation is missing.") {
					t.Fatalf("recovery prompt = %q, want both finished reports", request.Prompt)
				}
				recoveryState = readState()
			},
			func(request harness.Request) {
				assertLatestActivitySpanOpen()
				if request.SandboxMode != config.SandboxModeReadOnly || request.Completion != harness.CompletionReviewVerdict {
					t.Fatalf("review resume request = %#v, want read-only review", request)
				}
				if !strings.Contains(request.Prompt, "file.go (location unverified)") {
					t.Fatalf("review resume prompt = %q, want checked iteration finding", request.Prompt)
				}
				nextReviewState = readState()
				observations = append(observations, nextReviewState)
			},
		},
	}
	var output strings.Builder
	err := RunImplement(context.Background(), ImplementOptions{
		OriginRoot: root,
		WorkRoot:   root,
		OpenRun:    NewDiskRunOpener(root, sylhome.Dir{}, &output),
		ProjectConfig: config.Config{
			Roles: config.RolesConfig{
				Implement: config.RoleConfig{Harness: config.HarnessCodex, SandboxMode: config.SandboxModeWorkspaceWrite},
				Review:    config.RoleConfig{Harness: config.HarnessClaude, SandboxMode: config.SandboxModeReadOnly},
			},
			Loop: config.LoopConfig{MaxIterations: 2},
		},
		IssueTracker: branchSetupTracker{},
		Ticket:       tracker.Ticket{Number: 180, Title: "Run state"},
		Implementer:  implementer,
		Reviewer:     reviewer,
		Git:          &implementRunGit{},
		OriginGit:    &implementRunGit{},
		Input:        strings.NewReader(""),
		Output:       &output,
		IdentificationBanner: func(string) error {
			state := readState()
			if state.Status != runrecord.Running || state.Activity != runrecord.Preparing {
				t.Fatalf("initial state = %#v, want running/preparing", state)
			}
			if state.PID <= 0 || state.Hostname == "" || state.StartedAt.IsZero() {
				t.Fatalf("initial state = %#v, want process and start metadata", state)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}
	if len(observations) != 4 {
		t.Fatalf("observations = %d, want implement/review/implement/review stages", len(observations))
	}
	if observations[0].Activity != runrecord.Implementing || observations[0].Iteration != 1 || observations[0].MaxIterations != 2 {
		t.Fatalf("first implement state = %#v", observations[0])
	}
	if observations[1].Activity != runrecord.Reviewing || observations[1].Iteration != 1 {
		t.Fatalf("first review state = %#v", observations[1])
	}
	if observations[2].Activity != runrecord.Implementing || observations[2].Iteration != 2 {
		t.Fatalf("second implement state = %#v", observations[2])
	}
	if observations[3].Activity != runrecord.Reviewing || observations[3].Iteration != 2 {
		t.Fatalf("second review state = %#v", observations[3])
	}
	if recoveryState.Activity != runrecord.Reviewing || recoveryState.Iteration != 1 {
		t.Fatalf("recovery state = %#v, want review iteration 1", recoveryState)
	}
	if nextReviewState.Activity != runrecord.Reviewing || nextReviewState.Iteration != 2 {
		t.Fatalf("next review state = %#v, want review iteration 2", nextReviewState)
	}
	final := readState()
	if final.Status != runrecord.Approved || final.EndedAt == nil || final.Activity != "" || final.Question != "" {
		t.Fatalf("final state = %#v, want approved with ended time and no live activity", final)
	}
	if final.Kind != runrecord.Implement || final.TicketRef != "#180" {
		t.Fatalf("final identity = %#v", final)
	}
	runDir := filepath.Dir(onlyRunStatePath(t, root))
	activityRecord, err := runrecord.NewReader(nil).Read(runDir)
	if err != nil {
		t.Fatalf("read Run Activity log: %v", err)
	}
	if len(activityRecord.Activities) != 12 {
		t.Fatalf("Activity log has %d events, want preparation, four Role spans, and one recovery child span", len(activityRecord.Activities))
	}
	preparationStart, preparationEnd := activityRecord.Activities[0], activityRecord.Activities[1]
	if preparationStart.Type != runrecord.ActivityStart || preparationStart.Start == nil ||
		preparationStart.Start.Activity != runrecord.Preparing || preparationStart.Start.Label != "preparing worktree" ||
		preparationEnd.Type != runrecord.ActivityEnd || preparationEnd.End == nil ||
		preparationEnd.End.SpanID != preparationStart.Start.SpanID || preparationEnd.End.Outcome != "completed" {
		t.Fatalf("preparation Activity events = %#v, want completed preparing-worktree span", activityRecord.Activities[:2])
	}
	wantActivitySpans := []struct {
		startIndex int
		endIndex   int
		label      string
	}{
		{startIndex: 2, endIndex: 3, label: "1/2 — implementing"},
		{startIndex: 4, endIndex: 7, label: "1/2 — reviewing"},
		{startIndex: 8, endIndex: 9, label: "2/2 — revising 1 finding(s)"},
		{startIndex: 10, endIndex: 11, label: "2/2 — reviewing"},
	}
	for spanIndex, expected := range wantActivitySpans {
		start := activityRecord.Activities[expected.startIndex]
		end := activityRecord.Activities[expected.endIndex]
		if start.Type != runrecord.ActivityStart || start.Start == nil || end.Type != runrecord.ActivityEnd || end.End == nil {
			t.Fatalf("Activity events for span %d = %#v and %#v, want start then end", spanIndex, start, end)
		}
		if start.Start.Label != expected.label || start.Start.ParentSpanID != "" || start.Start.Iteration == "" {
			t.Errorf("Activity start %d = %#v, want label %q and loop metadata", spanIndex, *start.Start, expected.label)
		}
		if end.End.SpanID != start.Start.SpanID || end.End.Outcome != "completed" || start.Start.StartedAt.IsZero() || end.End.EndedAt.IsZero() {
			t.Errorf("Activity end %d = %#v, want matching completed span with times", spanIndex, *end.End)
		}
	}
	recoveryStart := activityRecord.Activities[5]
	recoveryEnd := activityRecord.Activities[6]
	if recoveryStart.Start == nil || recoveryEnd.End == nil ||
		recoveryStart.Start.Label != "recovering stalled session" ||
		recoveryStart.Start.ParentSpanID != activityRecord.Activities[4].Start.SpanID ||
		recoveryEnd.End.SpanID != recoveryStart.Start.SpanID {
		t.Fatalf("recovery Activity events = %#v and %#v, want child span under the first reviewer", recoveryStart, recoveryEnd)
	}
	verdictContents, err := os.ReadFile(filepath.Join(runDir, "iteration-01-verdict.txt"))
	if err != nil {
		t.Fatalf("read checked verdict artifact: %v", err)
	}
	if !strings.Contains(string(verdictContents), "file.go (location unverified)") {
		t.Fatalf("verdict artifact = %q, want checked location", verdictContents)
	}
	if !strings.Contains(output.String(), "file.go (location unverified)") {
		t.Fatalf("terminal output = %q, want checked location", output.String())
	}
	for _, name := range []string{"iteration-01-review.feed", "iteration-01-review.transcript"} {
		contents, err := os.ReadFile(filepath.Join(runDir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		for _, want := range []string{"Standards and Spec reports are ready.", "VERDICT: revise"} {
			if !strings.Contains(string(contents), want) {
				t.Errorf("%s = %q, want both review turns including %q", name, contents, want)
			}
		}
	}
}

func TestRunImplementFailedReviewWritesPartialArtifacts(t *testing.T) {
	root := t.TempDir()
	const partial = "Partial reviewer response."
	const summary = "Session state:\nTask notifications: 2 enqueued, 0 dequeued or removed\nSubagents: 2 total, 2 finished"
	err := RunImplement(context.Background(), ImplementOptions{
		OriginRoot: root, WorkRoot: root,
		OpenRun:      NewDiskRunOpener(root, sylhome.Dir{}, io.Discard),
		IssueTracker: branchSetupTracker{}, Ticket: tracker.Ticket{Number: 245},
		ProjectConfig: config.Config{
			Roles: config.RolesConfig{
				Implement: config.RoleConfig{Harness: config.HarnessCodex},
				Review:    config.RoleConfig{Harness: config.HarnessClaude},
			},
			Loop: config.LoopConfig{MaxIterations: 1},
		},
		Implementer: &capturingImplementAdapter{response: "Implemented the requested changes."},
		Reviewer: &failedConversationAdapter{
			events: []harness.Event{
				{Type: harness.EventSession, SessionID: "review-session"},
				{Type: harness.EventAssistantText, Text: partial},
			},
			err: errors.New("idle timeout\n" + summary),
		},
		Git: &implementRunGit{}, OriginGit: &implementRunGit{},
		Input: strings.NewReader(""), Output: io.Discard,
	})
	if err == nil || !strings.Contains(err.Error(), "Subagents: 2 total, 2 finished") {
		t.Fatalf("RunImplement() error = %v, want reviewer failure summary", err)
	}
	runDir := filepath.Dir(onlyRunStatePath(t, root))
	for name, want := range map[string]string{
		"iteration-01-review.feed":        partial,
		"iteration-01-review.transcript":  partial,
		"iteration-01-review.failure.txt": summary,
	} {
		contents, readErr := os.ReadFile(filepath.Join(runDir, name))
		if readErr != nil {
			t.Fatalf("read %s: %v", name, readErr)
		}
		if !strings.Contains(string(contents), want) {
			t.Fatalf("%s = %q, want %q", name, contents, want)
		}
	}
}

func TestRunImplementFailsAfterSecondStalledReviewTurn(t *testing.T) {
	root := t.TempDir()
	firstStall := &harness.SessionStalledError{
		SessionID: "review-session", Limit: harness.StallWindowLimit, StateSummary: "first stalled session summary",
	}
	secondStall := &harness.SessionStalledError{
		SessionID: "review-session", Limit: harness.StallWindowLimit, StateSummary: "second stalled session summary",
	}
	reviewer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: "First review turn."},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-session"},
			{Type: harness.EventAssistantText, Text: "Recovery review turn."},
		}},
		runWaitErrors:    []error{firstStall},
		resumeWaitErrors: []error{secondStall},
	}
	var output bytes.Buffer
	err := RunImplement(context.Background(), ImplementOptions{
		OriginRoot: root, WorkRoot: root,
		OpenRun:      NewDiskRunOpener(root, sylhome.Dir{}, io.Discard),
		IssueTracker: branchSetupTracker{}, Ticket: tracker.Ticket{Number: 246},
		ProjectConfig: config.Config{
			Roles: config.RolesConfig{
				Implement: config.RoleConfig{Harness: config.HarnessCodex},
				Review:    config.RoleConfig{Harness: config.HarnessClaude},
			},
			Loop: config.LoopConfig{MaxIterations: 1},
		},
		Implementer: &capturingImplementAdapter{response: "Implemented the requested changes."},
		Reviewer:    reviewer,
		Git:         &implementRunGit{}, OriginGit: &implementRunGit{},
		Input: strings.NewReader(""), Output: &output,
	})
	if err == nil || !strings.Contains(err.Error(), "stall window") || !strings.Contains(err.Error(), "second stalled session summary") {
		t.Fatalf("RunImplement() error = %v, want second stall-window error and session summary", err)
	}
	if len(reviewer.resumeCalls) != 1 || reviewer.resumeCalls[0].sessionID != "review-session" {
		t.Fatalf("reviewer resume calls = %#v, want one recovery resume of the stalled session", reviewer.resumeCalls)
	}
	state := mustReadRunState(t, onlyRunStatePath(t, root))
	if state.Status != runrecord.Failed || state.Iteration != 1 {
		t.Fatalf("final Run state = %#v, want failed at iteration 1", state)
	}
	if !regexp.MustCompile(`× recovering stalled session \(\d+\.\ds\)`).MatchString(output.String()) {
		t.Fatalf("terminal output = %q, want the recovery child span and its duration", output.String())
	}
	runDir := filepath.Dir(onlyRunStatePath(t, root))
	activities, err := runrecord.ReadActivities(runDir, nil)
	if err != nil {
		t.Fatalf("read activities.jsonl: %v", err)
	}
	starts := make(map[string]runrecord.ActivitySpanStart)
	ends := make(map[string]runrecord.ActivitySpanEnd)
	for _, event := range activities {
		if event.Start != nil {
			starts[event.Start.SpanID] = *event.Start
		}
		if event.End != nil {
			ends[event.End.SpanID] = *event.End
		}
	}
	var recoverySpan *runrecord.ActivitySpanStart
	for _, start := range starts {
		if start.Label == "recovering stalled session" {
			recoverySpan = &start
			break
		}
	}
	if recoverySpan == nil {
		t.Fatal("activities.jsonl has no recovering-stalled-session child span")
	}
	parent, parentExists := starts[recoverySpan.ParentSpanID]
	recoveryEnd, recoveryEnded := ends[recoverySpan.SpanID]
	if !parentExists || parent.Activity != runrecord.Reviewing || !recoveryEnded ||
		recoveryEnd.Outcome != string(activitySpanFailed) || recoveryEnd.EndedAt.IsZero() {
		t.Fatalf("recovery span = %#v end = %#v parent = %#v; want timed reviewer child span", recoverySpan, recoveryEnd, parent)
	}
	for name, want := range map[string]string{
		"iteration-01-review.feed":        "First review turn.\nRecovery review turn.",
		"iteration-01-review.transcript":  "First review turn.\nRecovery review turn.",
		"iteration-01-review.failure.txt": "second stalled session summary",
	} {
		contents, readErr := os.ReadFile(filepath.Join(runDir, name))
		if readErr != nil {
			t.Fatalf("read %s: %v", name, readErr)
		}
		if !strings.Contains(string(contents), want) {
			t.Errorf("%s = %q, want %q", name, contents, want)
		}
	}
}

func TestRunImplementFailedImplementerWritesPartialArtifacts(t *testing.T) {
	root := t.TempDir()
	const partial = "Partial implementer response."
	const summary = "Session state:\nUnanswered api-request age: 4m0s"
	options, _ := failedImplementOptions(t)
	options.OriginRoot = root
	options.WorkRoot = root
	options.OpenRun = NewDiskRunOpener(root, sylhome.Dir{}, io.Discard)
	options.Implementer = &failedConversationAdapter{
		events: []harness.Event{
			{Type: harness.EventSession, SessionID: "implement-session"},
			{Type: harness.EventAssistantText, Text: partial},
		},
		err: errors.New("idle timeout\n" + summary),
	}
	options.Reviewer = &capturingReviewAdapter{}
	if err := RunImplement(context.Background(), options); err == nil || !strings.Contains(err.Error(), summary) {
		t.Fatalf("RunImplement() error = %v, want implementer failure summary", err)
	}
	runDir := filepath.Dir(onlyRunStatePath(t, root))
	for name, want := range map[string]string{
		"iteration-01-implement.feed":        partial,
		"iteration-01-implement.transcript":  partial,
		"iteration-01-implement.failure.txt": summary,
	} {
		contents, err := os.ReadFile(filepath.Join(runDir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if !strings.Contains(string(contents), want) {
			t.Fatalf("%s = %q, want %q", name, contents, want)
		}
	}
}

func TestRunImplementRecordsLifecycleThroughMemoryOpenRun(t *testing.T) {
	recorder := newMemoryRunRecorder()
	implementer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "implement-1"},
			{Type: harness.EventAssistantText, Text: "implemented"},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "implement-1"},
			{Type: harness.EventAssistantText, Text: "revised"},
		}},
	}
	reviewer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: "VERDICT: revise\nSUMMARY: Fix required\nFINDINGS:\n- [blocking] file.go:1 — fix it\n"},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"},
		}},
	}
	err := RunImplement(context.Background(), ImplementOptions{
		OriginRoot: t.TempDir(), WorkRoot: t.TempDir(),
		OpenRun: func(RunSpec) (RunRecorder, error) {
			return recorder, nil
		},
		ProjectConfig: config.Config{
			Roles: config.RolesConfig{
				Implement: config.RoleConfig{Harness: config.HarnessCodex},
				Review:    config.RoleConfig{Harness: config.HarnessClaude},
			},
			Loop: config.LoopConfig{MaxIterations: 2},
		},
		IssueTracker: branchSetupTracker{}, Ticket: tracker.Ticket{Number: 203},
		Implementer: implementer, Reviewer: reviewer, Git: &implementRunGit{}, OriginGit: &implementRunGit{},
		Input: strings.NewReader(""), Output: io.Discard,
	})
	if err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}
	if len(recorder.states) != 12 {
		t.Fatalf("recorded states = %#v, want preparation and span start/end states between workflow activities", recorder.states)
	}
	want := []struct {
		activity  runrecord.Activity
		iteration int
		status    runrecord.Status
	}{
		{activity: runrecord.Preparing, status: runrecord.Running},
		{activity: runrecord.Preparing, status: runrecord.Running},
		{status: runrecord.Running},
		{activity: runrecord.Implementing, iteration: 1, status: runrecord.Running},
		{iteration: 1, status: runrecord.Running},
		{activity: runrecord.Reviewing, iteration: 1, status: runrecord.Running},
		{iteration: 1, status: runrecord.Running},
		{activity: runrecord.Implementing, iteration: 2, status: runrecord.Running},
		{iteration: 2, status: runrecord.Running},
		{activity: runrecord.Reviewing, iteration: 2, status: runrecord.Running},
		{iteration: 2, status: runrecord.Running},
		{iteration: 2, status: runrecord.Approved},
	}
	for index, expected := range want {
		got := recorder.states[index]
		if got.Activity != expected.activity || got.Iteration != expected.iteration || got.Status != expected.status {
			t.Errorf("state %d = %#v, want activity=%q iteration=%d status=%q", index, got, expected.activity, expected.iteration, expected.status)
		}
	}
}

func TestRunImplementCarriesRepairedAndValidFindingsIntoNextIteration(t *testing.T) {
	root := t.TempDir()
	var nextIterationPrompt string
	implementer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "implement-1"},
			{Type: harness.EventAssistantText, Text: "implemented"},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "implement-1"},
			{Type: harness.EventAssistantText, Text: "revised"},
		}},
		resumeHooks: []func(harness.Request){func(request harness.Request) {
			nextIterationPrompt = request.Prompt
		}},
	}
	reviewer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: malformedFindingVerdict},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: correctedFindingVerdict},
		}, {
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"},
		}},
		resumeHooks: []func(harness.Request){func(request harness.Request) {
			assertContainsAll(t, request.Prompt,
				"invalid verdict finding \"- [blocking] (Spec) A required verification screenshot is missing.\"",
				"Format each finding as - [blocking|nit] location — description",
			)
		}},
	}
	err := runMalformedFindingImplement(t, root, implementer, reviewer)
	if err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}
	assertContainsAll(t, nextIterationPrompt,
		"- [blocking] Verification evidence — (Spec) A required verification screenshot is missing.",
		"- [nit] review.go (location unverified) — Keep this valid finding.",
	)
}

func TestRunImplementSavesMalformedVerdictAfterOneReask(t *testing.T) {
	root := t.TempDir()
	implementer := &scriptedConversationAdapter{runs: [][]harness.Event{{
		{Type: harness.EventSession, SessionID: "implement-1"},
		{Type: harness.EventAssistantText, Text: "implemented"},
	}}}
	reviewer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: malformedFindingVerdict},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "review-1"},
			{Type: harness.EventAssistantText, Text: malformedFindingVerdict},
		}},
	}
	err := runMalformedFindingImplement(t, root, implementer, reviewer)
	if err == nil || !strings.Contains(err.Error(), "reviewer produced no parseable verdict after one re-ask") ||
		!strings.Contains(err.Error(), "invalid verdict finding \"- [blocking] (Spec) A required verification screenshot is missing.\"") {
		t.Fatalf("RunImplement() error = %v, want saved malformed finding parser error", err)
	}
	if len(reviewer.resumeCalls) != 1 {
		t.Fatalf("reviewer resume calls = %d, want the single allowed re-ask", len(reviewer.resumeCalls))
	}
	if implementer.runCalls != 1 || len(implementer.resumeCalls) != 0 {
		t.Fatalf("implementer calls = %d run, %d resume; want no second implementation iteration", implementer.runCalls, len(implementer.resumeCalls))
	}
	state := mustReadRunState(t, onlyRunStatePath(t, root))
	if state.Status != runrecord.Failed || state.Iteration != 1 {
		t.Fatalf("final Run state = %#v, want failed at iteration 1", state)
	}
	failure, readErr := os.ReadFile(filepath.Join(filepath.Dir(onlyRunStatePath(t, root)), "iteration-01-review.failure.txt"))
	if readErr != nil {
		t.Fatalf("read review failure artifact: %v", readErr)
	}
	if !strings.Contains(string(failure), "invalid verdict finding \"- [blocking] (Spec) A required verification screenshot is missing.\"") {
		t.Fatalf("review failure artifact = %q, want offending finding parser error", failure)
	}
}

func runMalformedFindingImplement(
	t *testing.T,
	root string,
	implementer, reviewer harness.Adapter,
) error {
	t.Helper()
	return RunImplement(context.Background(), ImplementOptions{
		OriginRoot: root,
		WorkRoot:   root,
		OpenRun:    NewDiskRunOpener(root, sylhome.Dir{}, io.Discard),
		ProjectConfig: config.Config{
			Roles: config.RolesConfig{
				Implement: config.RoleConfig{Harness: config.HarnessCodex},
				Review:    config.RoleConfig{Harness: config.HarnessClaude},
			},
			Loop: config.LoopConfig{MaxIterations: 2},
		},
		IssueTracker: branchSetupTracker{},
		Ticket:       tracker.Ticket{Number: 294, Title: "Recover malformed findings"},
		Implementer:  implementer,
		Reviewer:     reviewer,
		Git:          &implementRunGit{},
		OriginGit:    &implementRunGit{},
		Input:        strings.NewReader(""),
		Output:       io.Discard,
	})
}

func TestRunImplementRecordsQuestionPauseAndResume(t *testing.T) {
	root := t.TempDir()
	statePath := func() string { return onlyRunStatePath(t, root) }
	var questionState runrecord.State
	var resumedState runrecord.State
	implementer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "implement-1"},
			{Type: harness.EventAssistantText, Text: "QUESTION:\nWhich option?\nEND QUESTION"},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventAssistantText, Text: "implemented after answer"},
		}},
		resumeHooks: []func(harness.Request){func(request harness.Request) {
			if request.Completion != harness.CompletionTurnEnd {
				t.Fatalf("answered implementer completion = %v, want turn end", request.Completion)
			}
			resumedState = mustReadRunState(t, statePath())
		}},
	}
	input := &stateObservingReader{
		reader: strings.NewReader("Use option A\n"),
		onRead: func() { questionState = mustReadRunState(t, statePath()) },
	}
	reviewer := &scriptedConversationAdapter{runs: [][]harness.Event{{
		{Type: harness.EventSession, SessionID: "review-1"},
		{Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"},
	}}}
	err := RunImplement(context.Background(), ImplementOptions{
		OriginRoot: root, WorkRoot: root,
		OpenRun: NewDiskRunOpener(root, sylhome.Dir{}, io.Discard),
		ProjectConfig: config.Config{
			Roles: config.RolesConfig{
				Implement: config.RoleConfig{Harness: config.HarnessCodex},
				Review:    config.RoleConfig{Harness: config.HarnessClaude},
			},
			Loop: config.LoopConfig{MaxIterations: 1},
		},
		IssueTracker: branchSetupTracker{}, Ticket: tracker.Ticket{Number: 180},
		Implementer: implementer, Reviewer: reviewer, Git: &implementRunGit{}, OriginGit: &implementRunGit{},
		Input: input, Output: io.Discard,
	})
	if err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}
	if questionState.Activity != runrecord.AwaitingAnswer || questionState.Question != "Which option?" || questionState.QuestionID == "" {
		t.Fatalf("question state = %#v, want awaiting-answer while the implementing span remains open", questionState)
	}
	if resumedState.Activity != runrecord.Implementing || resumedState.Question != "" || resumedState.QuestionID != "" {
		t.Fatalf("resumed state = %#v, want implementing without question", resumedState)
	}

	activities, err := runrecord.ReadActivities(filepath.Dir(statePath()), nil)
	if err != nil {
		t.Fatalf("read Activity log: %v", err)
	}
	starts := make(map[string]runrecord.ActivitySpanStart)
	ends := make(map[string]runrecord.ActivitySpanEnd)
	for _, event := range activities {
		if event.Start != nil {
			starts[event.Start.SpanID] = *event.Start
		}
		if event.End != nil {
			ends[event.End.SpanID] = *event.End
		}
	}
	var questionSpan *runrecord.ActivitySpanStart
	for _, start := range starts {
		if start.Activity == runrecord.AwaitingAnswer {
			questionSpan = &start
			break
		}
	}
	if questionSpan == nil {
		t.Fatal("Activity log has no awaiting-answer child span")
	}
	parent, parentExists := starts[questionSpan.ParentSpanID]
	if !parentExists || parent.Activity != runrecord.Implementing {
		t.Fatalf("question span parent = %#v, want implementing Role span", parent)
	}
	if questionSpan.Label != "Which option?" || questionSpan.StartedAt.IsZero() {
		t.Fatalf("question span = %#v, want full question and start time", questionSpan)
	}
	end, ended := ends[questionSpan.SpanID]
	if !ended || end.Answer != "Use option A" || end.EndedAt.IsZero() || end.EndedAt.Before(questionSpan.StartedAt) {
		t.Fatalf("question span end = %#v, want answer and end time after start", end)
	}
}

func TestRunImplementRecordsQuestionPauseThroughMemoryOpenRun(t *testing.T) {
	recorder := newMemoryRunRecorder()
	implementer := &scriptedConversationAdapter{
		runs: [][]harness.Event{{
			{Type: harness.EventSession, SessionID: "implement-1"},
			{Type: harness.EventAssistantText, Text: "QUESTION:\nWhich option?\nEND QUESTION"},
		}},
		resumes: [][]harness.Event{{
			{Type: harness.EventAssistantText, Text: "implemented after answer"},
		}},
	}
	reviewer := &scriptedConversationAdapter{runs: [][]harness.Event{{
		{Type: harness.EventSession, SessionID: "review-1"},
		{Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"},
	}}}
	err := RunImplement(context.Background(), ImplementOptions{
		OriginRoot: t.TempDir(), WorkRoot: t.TempDir(),
		OpenRun: func(RunSpec) (RunRecorder, error) {
			return recorder, nil
		},
		ProjectConfig: config.Config{
			Roles: config.RolesConfig{
				Implement: config.RoleConfig{Harness: config.HarnessCodex},
				Review:    config.RoleConfig{Harness: config.HarnessClaude},
			},
			Loop: config.LoopConfig{MaxIterations: 1},
		},
		IssueTracker: branchSetupTracker{}, Ticket: tracker.Ticket{Number: 203},
		Implementer: implementer, Reviewer: reviewer, Git: &implementRunGit{}, OriginGit: &implementRunGit{},
		Input: strings.NewReader("Use option A\n"), Output: io.Discard,
	})
	if err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}
	var questionRecorded, restored bool
	for _, state := range recorder.states {
		if state.Activity == runrecord.AwaitingAnswer && state.Question == "Which option?" {
			questionRecorded = true
		}
		if questionRecorded && state.Activity == runrecord.Implementing && state.Question == "" {
			restored = true
		}
	}
	if !questionRecorded || !restored {
		t.Fatalf("recorded states = %#v, want question and open-span Activity states", recorder.states)
	}
}

func TestRunReviewRecordsStandaloneRunState(t *testing.T) {
	root := t.TempDir()
	var reviewingState runrecord.State
	git := &reviewDiffGit{responses: map[string]reviewDiffResponse{
		"rev-parse HEAD":                          {output: "branch-point\n"},
		"diff branch-point":                       {output: "diff --git a/change.txt b/change.txt\n+reviewed\n"},
		"ls-files --others --exclude-standard -z": {},
	}}
	err := RunReview(context.Background(), ReviewOptions{
		OriginRoot: root, WorkRoot: root, Git: git, Input: strings.NewReader(""), Output: io.Discard,
		OpenRun:       NewDiskRunOpener(root, sylhome.Dir{}, io.Discard),
		ProjectConfig: config.Config{Roles: config.RolesConfig{Review: config.RoleConfig{Harness: config.HarnessClaude}}},
		Adapter: &capturingReviewAdapter{runHook: func() {
			reviewingState = mustReadRunState(t, onlyRunStatePath(t, root))
		}},
	})
	if err != nil {
		t.Fatalf("RunReview() error = %v", err)
	}
	if reviewingState.Status != runrecord.Running || reviewingState.Activity != runrecord.Reviewing || reviewingState.Iteration != 1 || reviewingState.MaxIterations != 1 {
		t.Fatalf("active standalone review state = %#v, want running/reviewing at iteration 1/1", reviewingState)
	}
	state := mustReadRunState(t, onlyRunStatePath(t, root))
	if state.Kind != runrecord.Review || state.Iteration != 1 || state.MaxIterations != 1 || state.Status != runrecord.Approved || state.EndedAt == nil {
		t.Fatalf("standalone review state = %#v", state)
	}
	record, err := runrecord.NewReader(nil).Read(filepath.Dir(onlyRunStatePath(t, root)))
	if err != nil {
		t.Fatalf("read standalone review Activity log: %v", err)
	}
	if len(record.Activities) != 2 || record.Activities[0].Start == nil || record.Activities[1].End == nil {
		t.Fatalf("standalone review Activity events = %#v, want one start/end pair", record.Activities)
	}
	if record.Activities[0].Start.Label != "reviewing" || record.Activities[0].Start.Iteration != "" {
		t.Fatalf("standalone review Activity start = %#v, want unprefixed label and empty iteration", record.Activities[0].Start)
	}
}

func TestRunReviewRecordsLifecycleThroughMemoryOpenRun(t *testing.T) {
	recorder := newMemoryRunRecorder()
	git := &reviewDiffGit{responses: map[string]reviewDiffResponse{
		"rev-parse HEAD":                          {output: "branch-point\n"},
		"diff branch-point":                       {output: "diff --git a/change.txt b/change.txt\n+reviewed\n"},
		"ls-files --others --exclude-standard -z": {},
	}}
	err := RunReview(context.Background(), ReviewOptions{
		OriginRoot: t.TempDir(), WorkRoot: t.TempDir(),
		OpenRun: func(RunSpec) (RunRecorder, error) {
			return recorder, nil
		},
		Git: git, Input: strings.NewReader(""), Output: io.Discard,
		ProjectConfig: config.Config{Roles: config.RolesConfig{Review: config.RoleConfig{Harness: config.HarnessClaude}}},
		Adapter:       &capturingReviewAdapter{},
	})
	if err != nil {
		t.Fatalf("RunReview() error = %v", err)
	}
	if len(recorder.states) != 4 {
		t.Fatalf("recorded states = %#v, want preparing, reviewing span, span end, approved", recorder.states)
	}
	if got := recorder.states[1]; got.Activity != runrecord.Reviewing || got.Iteration != 1 || got.MaxIterations != 1 {
		t.Fatalf("reviewing state = %#v, want reviewing at iteration 1/1", got)
	}
	if got := recorder.states[2]; got.Activity != "" || got.Status != runrecord.Running {
		t.Fatalf("span end state = %#v, want running without an open Activity", got)
	}
	if got := recorder.states[3]; got.Status != runrecord.Approved || got.Activity != "" {
		t.Fatalf("final state = %#v, want approved without activity", got)
	}
}

func TestRunImplementRecordsExhaustedAndCancelledStates(t *testing.T) {
	tests := []struct {
		name       string
		ctx        func() context.Context
		reviewer   harness.Adapter
		wantStatus runrecord.Status
		wantError  string
	}{
		{
			name: "exhausted",
			ctx:  context.Background,
			reviewer: &scriptedConversationAdapter{runs: [][]harness.Event{{
				{Type: harness.EventSession, SessionID: "review-1"},
				{Type: harness.EventAssistantText, Text: "VERDICT: revise\nSUMMARY: More work\nFINDINGS:\n"},
			}}},
			wantStatus: runrecord.Exhausted,
			wantError:  "max iterations",
		},
		{
			name:       "cancelled",
			ctx:        context.Background,
			reviewer:   &errorHarnessAdapter{err: context.Canceled},
			wantStatus: runrecord.Cancelled,
			wantError:  "run review harness",
		},
		{
			name:       "failed",
			ctx:        context.Background,
			reviewer:   &errorHarnessAdapter{err: errors.New("harness failed")},
			wantStatus: runrecord.Failed,
			wantError:  "run review harness",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			sylHome := t.TempDir()
			var output bytes.Buffer
			err := RunImplement(test.ctx(), ImplementOptions{
				OriginRoot: root, WorkRoot: root, Git: &implementRunGit{}, OriginGit: &implementRunGit{},
				OpenRun:      NewDiskRunOpener(root, testSylHome(t, sylHome), io.Discard),
				IssueTracker: branchSetupTracker{}, Ticket: tracker.Ticket{Number: 180},
				ProjectConfig: config.Config{
					Roles: config.RolesConfig{
						Implement: config.RoleConfig{Harness: config.HarnessCodex},
						Review:    config.RoleConfig{Harness: config.HarnessClaude},
					},
					Loop: config.LoopConfig{MaxIterations: 1},
				},
				Implementer: &capturingImplementAdapter{response: "implemented"}, Reviewer: test.reviewer,
				Input: strings.NewReader(""), Output: &output,
			})
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("RunImplement() error = %v, want %q", err, test.wantError)
			}
			state := mustReadRunState(t, onlyRunStatePath(t, root))
			if state.Status != test.wantStatus || state.EndedAt == nil {
				t.Fatalf("state = %#v, want %s with ended time", state, test.wantStatus)
			}
			wantRecoverCommand := test.wantStatus == runrecord.Failed || test.wantStatus == runrecord.Cancelled
			if hasRecoverCommand := strings.Contains(output.String(), "Recover with: syl recover #180"); hasRecoverCommand != wantRecoverCommand {
				t.Fatalf("terminal output = %q, recover command present = %t, want %t", output.String(), hasRecoverCommand, wantRecoverCommand)
			}
			markers, markerErr := testSylHome(t, sylHome).LiveRuns()
			if markerErr != nil {
				t.Fatalf("List() after %s Run: %v", test.name, markerErr)
			}
			if len(markers) != 0 {
				t.Fatalf("markers after %s Run = %#v, want none", test.name, markers)
			}
		})
	}
}

func TestRunContinuesWhenRunStateWritesFail(t *testing.T) {
	root := t.TempDir()
	var output strings.Builder
	var runDir string
	err := RunImplement(context.Background(), ImplementOptions{
		OriginRoot: root, WorkRoot: root, Git: &implementRunGit{}, OriginGit: &implementRunGit{},
		OpenRun:      NewDiskRunOpener(root, sylhome.Dir{}, &output),
		IssueTracker: branchSetupTracker{}, Ticket: tracker.Ticket{Number: 180},
		ProjectConfig: config.Config{
			Roles: config.RolesConfig{
				Implement: config.RoleConfig{Harness: config.HarnessCodex},
				Review:    config.RoleConfig{Harness: config.HarnessClaude},
			},
			Loop: config.LoopConfig{MaxIterations: 1},
		},
		Implementer: &capturingImplementAdapter{response: "implemented"},
		Reviewer:    &capturingImplementAdapter{response: conversationTestVerdict},
		Input:       strings.NewReader(""), Output: &output,
		IdentificationBanner: func(artifactDir string) error {
			runDir = artifactDir
			if err := os.Remove(runrecord.Path(runDir)); err != nil {
				t.Fatalf("remove run state: %v", err)
			}
			return os.Mkdir(runrecord.Path(runDir), 0o755)
		},
	})
	if err != nil {
		t.Fatalf("RunImplement() error = %v, want normal completion", err)
	}
	if !strings.Contains(output.String(), "warning: write run state") {
		t.Fatalf("output = %q, want run-state warning", output.String())
	}
}

func onlyRunStatePath(t *testing.T, root string) string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(root, ".syl", "runs", "*", "run-state.json"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("run state paths = %v, error = %v", matches, err)
	}
	return matches[0]
}

func mustReadRunState(t *testing.T, path string) runrecord.State {
	t.Helper()
	state, err := runrecord.Read(path)
	if err != nil {
		t.Fatalf("read run state: %v", err)
	}
	return state
}

type stateObservingReader struct {
	reader io.Reader
	onRead func()
	seen   bool
}

func (r *stateObservingReader) Read(p []byte) (int, error) {
	if !r.seen {
		r.seen = true
		r.onRead()
	}
	return r.reader.Read(p)
}

type errorHarnessAdapter struct {
	err error
}

func (a *errorHarnessAdapter) Run(context.Context, harness.Request) (harness.Stream, error) {
	return nil, a.err
}

func (*errorHarnessAdapter) Resume(context.Context, string, harness.Request) (harness.Stream, error) {
	return nil, errors.New("unexpected resume")
}

func (*errorHarnessAdapter) Attach(context.Context, harness.Request) error { return nil }

func (*errorHarnessAdapter) AttachSession(context.Context, string, harness.Request) error { return nil }

var _ harness.Adapter = (*errorHarnessAdapter)(nil)

var _ io.Reader = (*stateObservingReader)(nil)

func TestRunImplementClaudeProseTurnContinuesToReviewer(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	transcriptPath, err := transcript.New(home, "").Find(root, "session")
	if err != nil {
		t.Fatal(err)
	}
	transcriptDir := filepath.Dir(transcriptPath)
	commandDir := t.TempDir()
	script := fmt.Sprintf(`#!/bin/sh
while [ "$#" -gt 0 ]; do
 if [ "$1" = '--session-id' ]; then session_id="$2"; break; fi
 shift
done
mkdir -p %q
trap 'exit 0' TERM
printf '%%s\n' '{"type":"assistant","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"Implemented the ticket and verified the changes."}]}}' >> %q/"$session_id".jsonl
while :; do sleep 0.05; done
`, transcriptDir, transcriptDir)
	if err := os.WriteFile(filepath.Join(commandDir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", commandDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	reviewer := &scriptedConversationAdapter{runs: [][]harness.Event{{
		{Type: harness.EventAssistantText, Text: "VERDICT: approve\nSUMMARY: Ready\nFINDINGS:\n"},
	}}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = RunImplement(ctx, ImplementOptions{
		OriginRoot: root, WorkRoot: root,
		OpenRun: NewDiskRunOpener(root, sylhome.Dir{}, io.Discard),
		ProjectConfig: config.Config{
			Roles: config.RolesConfig{
				Implement: config.RoleConfig{Harness: config.HarnessClaude, Model: "claude-sonnet-5", Effort: config.EffortMedium},
				Review:    config.RoleConfig{Harness: config.HarnessClaude},
			}, Loop: config.LoopConfig{MaxIterations: 1},
		},
		IssueTracker: branchSetupTracker{}, Ticket: tracker.Ticket{Number: 212},
		Implementer: claude.New(root, ""), Reviewer: reviewer, Git: &implementRunGit{}, OriginGit: &implementRunGit{},
		Input: strings.NewReader(""), Output: io.Discard,
	})
	if err != nil {
		t.Fatalf("RunImplement() error = %v", err)
	}
	if reviewer.runCalls != 1 {
		t.Fatalf("reviewer runs = %d, want 1", reviewer.runCalls)
	}
	state := mustReadRunState(t, onlyRunStatePath(t, root))
	if state.Status != runrecord.Approved || state.Iteration != 1 {
		t.Fatalf("final state = %#v, want approved in iteration 1", state)
	}
}
