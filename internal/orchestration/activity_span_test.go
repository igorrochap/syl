package orchestration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/harness"
	"github.com/igorrochap/syl/internal/harness/codex"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/sylhome"
)

func TestActivitySpanRecordsFailedAndCancelledOutcomes(t *testing.T) {
	for _, test := range []struct {
		name         string
		operationErr error
		want         activitySpanOutcome
	}{
		{name: "failed", operationErr: errors.New("operation failed"), want: activitySpanFailed},
		{name: "cancelled", operationErr: context.Canceled, want: activitySpanCancelled},
	} {
		t.Run(test.name, func(t *testing.T) {
			recorder := newMemoryRunRecorder()
			state := newRunStateTracker(recorder, newRunState(RunSpec{Kind: runrecord.Implement}))
			span, err := startActivitySpan(
				state, io.Discard, RawHarnessOutput, nil, 1, runrecord.Implementing, "1/1 — implementing", nil,
			)
			if err != nil {
				t.Fatalf("startActivitySpan() error = %v", err)
			}
			if err := span.finish(context.Background(), test.operationErr); !errors.Is(err, test.operationErr) {
				t.Fatalf("finish() error = %v, want original operation error %v", err, test.operationErr)
			}
			if len(recorder.activities) != 2 || recorder.activities[1].End == nil {
				t.Fatalf("Activity events = %#v, want start and end", recorder.activities)
			}
			if got := activitySpanOutcome(recorder.activities[1].End.Outcome); got != test.want {
				t.Fatalf("span outcome = %q, want %q", got, test.want)
			}
		})
	}
}

func TestActivitySpanContextRunDelegatesToDetails(t *testing.T) {
	recorder := newMemoryRunRecorder()
	state := newRunStateTracker(recorder, newRunState(RunSpec{Kind: runrecord.Implement}))
	spans := newActivitySpanContext(ImplementOptions{Output: io.Discard, Raw: true}, state, 1)
	called := false
	if err := spans.run(context.Background(), runrecord.Pushing, "approved — pushing", func() error {
		called = true
		return nil
	}); err != nil {
		t.Fatalf("activitySpanContext.run() error = %v", err)
	}
	if !called {
		t.Fatal("activitySpanContext.run() did not invoke the operation")
	}
	if len(recorder.activities) != 2 || recorder.activities[0].Start == nil || recorder.activities[1].End == nil {
		t.Fatalf("Activity events = %#v, want one completed span", recorder.activities)
	}
	if recorder.activities[0].Start.Activity != runrecord.Pushing || recorder.activities[1].End.Outcome != string(activitySpanCompleted) {
		t.Fatalf("Activity span = %#v/%#v, want completed pushing span", recorder.activities[0].Start, recorder.activities[1].End)
	}
}

func TestRoleSpanTranscriptIsLiveAndDeterministicSpanHasNone(t *testing.T) {
	originRoot := t.TempDir()
	recorder, err := openDiskRecorder(originRoot, RunSpec{
		Kind: runrecord.Implement, TicketRef: "#303", WorkRoot: originRoot, MaxIterations: 1,
	})
	if err != nil {
		t.Fatalf("open Run record: %v", err)
	}
	state := newRunStateTracker(recorder, newRunState(RunSpec{Kind: runrecord.Implement, TicketRef: "#303", MaxIterations: 1}))
	deterministic, err := startActivitySpan(state, io.Discard, RawHarnessOutput, nil, 1, runrecord.Gating, "running Gates", nil)
	if err != nil {
		t.Fatalf("start deterministic span: %v", err)
	}
	if deterministic.start.TranscriptPath != "" {
		t.Fatalf("deterministic span transcript path = %q, want empty", deterministic.start.TranscriptPath)
	}
	deterministicTranscript := filepath.Join(recorder.dir, runrecord.SpanTranscriptPath(deterministic.start.SpanID))
	if _, err := os.Stat(deterministicTranscript); !os.IsNotExist(err) {
		t.Fatalf("deterministic span transcript stat error = %v, want file not to exist", err)
	}
	if err := deterministic.finish(context.Background(), nil); err != nil {
		t.Fatalf("finish deterministic span: %v", err)
	}

	span, err := startActivitySpan(state, io.Discard, ParsedHarnessOutput, nil, 1, runrecord.Implementing, "implementing", nil)
	if err != nil {
		t.Fatalf("start Role span: %v", err)
	}
	if want := filepath.Join("spans", span.start.SpanID+".transcript"); span.start.TranscriptPath != want {
		t.Fatalf("Role span transcript path = %q, want %q", span.start.TranscriptPath, want)
	}
	transcriptPath := filepath.Join(recorder.dir, span.start.TranscriptPath)
	if contents, err := os.ReadFile(transcriptPath); err != nil || len(contents) != 0 {
		t.Fatalf("read empty live Role transcript = %q, error = %v", contents, err)
	}

	stream := &heldSpanTranscriptStream{events: make(chan harness.Event), done: make(chan error, 1)}
	adapter := &heldSpanTranscriptAdapter{stream: stream}
	result := make(chan harnessTranscript, 1)
	resultErr := make(chan error, 1)
	go func() {
		conversation, runErr := runHarnessConversation(context.Background(), adapter, func(ctx context.Context) (harness.Stream, error) {
			return adapter.Run(ctx, harness.Request{Prompt: "implement"})
		}, conversationOptions{
			request: harness.Request{Prompt: "implement"}, output: io.Discard,
			mode: ParsedHarnessOutput, role: "implement", childSpans: span,
		})
		result <- conversation
		resultErr <- runErr
	}()

	stream.events <- harness.Event{Type: harness.EventAssistantText, Text: "assistant prose\n"}
	waitForSpanTranscript(t, transcriptPath, "assistant prose\n")
	duringRun, err := os.ReadFile(transcriptPath)
	if err != nil || string(duringRun) != "assistant prose\n" {
		t.Fatalf("live transcript during Role turn = %q, error = %v", duringRun, err)
	}
	stream.events <- harness.Event{Type: harness.EventToolUse, ToolName: "Read", ArgumentGist: "file.go"}
	stream.events <- harness.Event{Type: harness.EventCompaction}
	stream.events <- harness.Event{Type: harness.EventCompaction}
	stream.events <- harness.Event{Type: harness.EventThinkingText, Text: "thinking text\n"}
	stream.events <- harness.Event{Type: harness.EventAssistantText, Text: "Trailing QUES"}
	waitForSpanTranscript(t, transcriptPath, "Trailing ")
	close(stream.events)
	stream.done <- nil

	conversation := <-result
	if err := <-resultErr; err != nil {
		t.Fatalf("run harness conversation: %v", err)
	}
	if conversation.Transcript != "assistant prose\nTrailing QUES" {
		t.Fatalf("iteration transcript = %q, want the assistant prose including flushed parser text", conversation.Transcript)
	}
	if err := span.finish(context.Background(), nil); err != nil {
		t.Fatalf("finish Role span: %v", err)
	}

	activities, err := runrecord.ReadActivities(recorder.dir, nil)
	if err != nil {
		t.Fatalf("read Activity log: %v", err)
	}
	var roleStart *runrecord.ActivitySpanStart
	var roleEnd *runrecord.ActivitySpanEnd
	for _, event := range activities {
		if event.Start != nil && event.Start.SpanID == span.start.SpanID {
			roleStart = event.Start
		}
		if event.End != nil && event.End.SpanID == span.start.SpanID {
			roleEnd = event.End
		}
	}
	if roleStart == nil || roleStart.TranscriptPath != span.start.TranscriptPath {
		t.Fatalf("Activity log Role start = %#v, want transcript path %q", roleStart, span.start.TranscriptPath)
	}
	if roleEnd == nil || roleEnd.Compactions != 2 {
		t.Fatalf("Activity log Role end = %#v, want two compactions", roleEnd)
	}
	contents, err := os.ReadFile(transcriptPath)
	if err != nil {
		t.Fatalf("read completed live transcript: %v", err)
	}
	if got, want := string(contents), "assistant prose\ntool: Read — file.go\nthinking text\nTrailing QUES"; got != want {
		t.Fatalf("Role transcript = %q, want ordered events %q", got, want)
	}
}

func TestCodexRolloutCompactionReachesLiveSpanAndActivityLog(t *testing.T) {
	originRoot, recorder := openCodexActivityRecorder(t, "#307")
	home := t.TempDir()
	rolloutDirectory := filepath.Join(home, ".codex", "sessions", "2026", "12", "11")
	rolloutPath := filepath.Join(rolloutDirectory, "rollout-20261211T140000-runtime-compaction.jsonl")
	rolloutLine := `{"timestamp":"2026-12-11T14:00:00.000Z","ordinal":1,"type":"compacted","payload":{"message":"compacted"}}`
	script := "#!/bin/sh\n" +
		"printf '%s\\n' '{\"type\":\"thread.started\",\"thread_id\":\"runtime-compaction\"}'\n" +
		"mkdir -p " + fmt.Sprintf("%q", rolloutDirectory) + "\n" +
		"printf '%s\\n' " + fmt.Sprintf("%q", rolloutLine) + " > " + fmt.Sprintf("%q", rolloutPath) + "\n" +
		"printf '%s\\n' '{\"type\":\"item.completed\",\"item\":{\"id\":\"message-1\",\"type\":\"agent_message\",\"text\":\"Role completed.\"}}'\n" +
		"printf '%s\\n' '{\"type\":\"turn.completed\"}'\n"
	installFakeCodex(t, script)
	adapter := codex.New(originRoot, home)
	request := codexActivityRequest("smoke")
	master, terminal, err := pty.Open()
	if err != nil {
		t.Fatalf("open PTY: %v", err)
	}
	defer func() {
		if err := master.Close(); err != nil {
			t.Errorf("close PTY master: %v", err)
		}
	}()
	terminalClosed := false
	defer func() {
		if !terminalClosed {
			if err := terminal.Close(); err != nil {
				t.Errorf("close PTY terminal: %v", err)
			}
		}
	}()
	if err := pty.Setsize(terminal, &pty.Winsize{Rows: 24, Cols: 100}); err != nil {
		t.Fatalf("size PTY: %v", err)
	}
	var terminalOutput bytes.Buffer
	terminalOutputDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(&terminalOutput, master)
		close(terminalOutputDone)
	}()
	state := newRunStateTracker(recorder, newRunState(RunSpec{Kind: runrecord.Implement, TicketRef: "#307", MaxIterations: 1}))
	span, err := startActivitySpan(state, terminal, ParsedHarnessOutput, nil, 1, runrecord.Implementing, "1/1 — implementing", nil)
	if err != nil {
		t.Fatalf("start Role span: %v", err)
	}
	conversation, err := runHarnessConversation(context.Background(), adapter, func(ctx context.Context) (harness.Stream, error) {
		return adapter.Run(ctx, request)
	}, conversationOptions{
		request: request, output: io.Discard, mode: ParsedHarnessOutput, role: "implement", childSpans: span,
	})
	if err != nil {
		t.Fatalf("run Codex conversation: %v", err)
	}
	if !strings.Contains(conversation.Transcript, "Role completed.") {
		t.Fatalf("Codex transcript = %q; want assistant completion", conversation.Transcript)
	}
	if err := span.finish(context.Background(), nil); err != nil {
		t.Fatalf("finish Role span: %v", err)
	}
	if err := terminal.Close(); err != nil {
		t.Fatalf("close PTY: %v", err)
	}
	terminalClosed = true
	<-terminalOutputDone
	visible := terminalOutput.String()
	if !strings.Contains(visible, "1/1 — implementing · compacted ×1") {
		t.Fatalf("live/permanent terminal output = %q; want the compaction annotation", visible)
	}
	activities, err := runrecord.ReadActivities(recorder.dir, nil)
	if err != nil {
		t.Fatalf("read activities.jsonl: %v", err)
	}
	var recordedCompactions int
	for _, event := range activities {
		if event.End != nil && event.End.SpanID == span.start.SpanID {
			recordedCompactions = event.End.Compactions
		}
	}
	if recordedCompactions != 1 {
		t.Fatalf("activities.jsonl compactions = %d; want one; events=%#v", recordedCompactions, activities)
	}
	contents, err := os.ReadFile(filepath.Join(recorder.dir, "activities.jsonl"))
	if err != nil {
		t.Fatalf("read raw activities.jsonl: %v", err)
	}
	t.Logf("rendered terminal line: %s", strings.TrimSpace(strings.ReplaceAll(visible, "\r", " ")))
	t.Logf("activities.jsonl: %s", strings.TrimSpace(string(contents)))
	t.Logf("Codex rollout record: %s", rolloutLine)
	t.Logf("Codex rollout compaction was read from %s", rolloutPath)
}

func TestCodexSubagentFixtureRecordsChildActivitySpans(t *testing.T) {
	originRoot, recorder := openCodexActivityRecorder(t, "#299")
	home := t.TempDir()

	fixturePath, err := filepath.Abs("../harness/codex/testdata/subagent-session.jsonl")
	if err != nil {
		t.Fatalf("resolve Codex sub-agent fixture: %v", err)
	}
	installFakeCodex(t, "#!/bin/sh\ncat "+fmt.Sprintf("%q", fixturePath)+"\n")
	adapter := codex.New(originRoot, home)
	request := codexActivityRequest("implement")
	state := newRunStateTracker(recorder, newRunState(RunSpec{Kind: runrecord.Implement, TicketRef: "#299", MaxIterations: 1}))
	span, err := startActivitySpan(state, io.Discard, ParsedHarnessOutput, nil, 1, runrecord.Implementing, "1/1 — implementing", nil)
	if err != nil {
		t.Fatalf("start Role span: %v", err)
	}
	if _, err := runHarnessConversation(context.Background(), adapter, func(ctx context.Context) (harness.Stream, error) {
		return adapter.Run(ctx, request)
	}, conversationOptions{
		request: request, output: io.Discard, mode: ParsedHarnessOutput, role: "implement", childSpans: span,
	}); err != nil {
		t.Fatalf("run Codex fixture conversation: %v", err)
	}
	if err := span.finish(context.Background(), nil); err != nil {
		t.Fatalf("finish Role span: %v", err)
	}

	activities, err := runrecord.ReadActivities(recorder.dir, nil)
	if err != nil {
		t.Fatalf("read activities.jsonl: %v", err)
	}
	var childStart *runrecord.ActivitySpanStart
	var childEnd *runrecord.ActivitySpanEnd
	var roleEnd *runrecord.ActivitySpanEnd
	for _, activity := range activities {
		if activity.Start != nil && activity.Start.ParentSpanID == span.start.SpanID {
			childStart = activity.Start
		}
		if activity.End != nil && activity.End.SpanID == span.start.SpanID {
			roleEnd = activity.End
		}
		if activity.End != nil && childStart != nil && activity.End.SpanID == childStart.SpanID {
			childEnd = activity.End
		}
	}
	if childStart == nil || childEnd == nil || roleEnd == nil || childEnd.Outcome != roleEnd.Outcome || !childEnd.EndedAt.Equal(roleEnd.EndedAt) {
		t.Fatalf("child Activity span start/end = %#v/%#v, Role end = %#v; want the fixture's open child closed with the Role span", childStart, childEnd, roleEnd)
	}
}

func openCodexActivityRecorder(t *testing.T, ticketRef string) (string, *diskRunRecorder) {
	t.Helper()
	originRoot := t.TempDir()
	recorder, err := openDiskRecorder(originRoot, RunSpec{
		Kind: runrecord.Implement, TicketRef: ticketRef, WorkRoot: originRoot, MaxIterations: 1,
	})
	if err != nil {
		t.Fatalf("open Run record: %v", err)
	}
	return originRoot, recorder
}

func installFakeCodex(t *testing.T, script string) {
	t.Helper()
	commandDirectory := t.TempDir()
	command := filepath.Join(commandDirectory, "codex")
	if err := os.WriteFile(command, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake Codex command: %v", err)
	}
	t.Setenv("PATH", commandDirectory+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func codexActivityRequest(prompt string) harness.Request {
	return harness.Request{
		Model: "smoke-model", Effort: config.EffortMedium, Prompt: prompt,
		SandboxMode: config.SandboxModeFullAccess,
	}
}

func TestActivitySpanTranscriptSkipsIrrelevantEventsAndReportsWriteErrors(t *testing.T) {
	nilSpan := (*activitySpan)(nil)
	if err := nilSpan.SpanTranscriptEvent(harness.Event{}); err != nil {
		t.Fatalf("nil span transcript event error = %v", err)
	}
	if err := nilSpan.SubagentTranscriptEvent(harness.Event{}); err != nil {
		t.Fatalf("nil span subagent transcript event error = %v", err)
	}

	recorder := newMemoryRunRecorder()
	state := newRunStateTracker(recorder, newRunState(RunSpec{Kind: runrecord.Implement}))
	start := runrecord.ActivitySpanStart{SpanID: "span", TranscriptPath: "spans/span.transcript"}
	span := &activitySpan{
		state: state, start: start, transcript: newSpanTranscriptWriter(state, start),
		children: map[string]*childActivitySpan{},
	}
	if err := span.SubagentTranscriptEvent(harness.Event{SubagentID: "missing"}); err != nil {
		t.Fatalf("missing child transcript event error = %v", err)
	}
	if err := span.SpanTranscriptEvent(harness.Event{Type: harness.EventRaw}); err != nil {
		t.Fatalf("irrelevant event error = %v", err)
	}
	for _, event := range []harness.Event{
		{Type: harness.EventAssistantText, Text: "prose."},
		{Type: harness.EventThinkingText, Text: "thought."},
		{Type: harness.EventToolUse, ToolName: "Bash"},
		{Type: harness.EventResult, Text: "result\n"},
	} {
		if err := span.SpanTranscriptEvent(event); err != nil {
			t.Fatalf("SpanTranscriptEvent(%s) error = %v", event.Type, err)
		}
	}
	if got, want := recorder.files["spans/span.transcript"], "prose.\nthought.\ntool: Bash\nresult\n"; got != want {
		t.Fatalf("rendered span transcript = %q, want %q", got, want)
	}

	writeErr := errors.New("write transcript failed")
	failingRecorder := &errorSpanTranscriptRecorder{memoryRunRecorder: newMemoryRunRecorder(), err: writeErr}
	failingState := newRunStateTracker(failingRecorder, newRunState(RunSpec{Kind: runrecord.Implement}))
	failingStart := runrecord.ActivitySpanStart{SpanID: "span-fail", TranscriptPath: "spans/span-fail.transcript"}
	failingSpan := &activitySpan{
		state: failingState, start: failingStart, transcript: newSpanTranscriptWriter(failingState, failingStart),
	}
	if err := failingSpan.SpanTranscriptEvent(harness.Event{Type: harness.EventAssistantText, Text: "text"}); !errors.Is(err, writeErr) {
		t.Fatalf("failed SpanTranscriptEvent() error = %v, want %v", err, writeErr)
	}
	var transcript strings.Builder
	streamState := harnessStreamState{transcript: &transcript}
	if _, err := streamState.process(harness.Event{Type: harness.EventAssistantText, Text: "text"}, streamEventOptions{
		output: io.Discard, mode: ParsedHarnessOutput, parser: newQuestionParser(), childSpans: failingSpan,
	}); !errors.Is(err, writeErr) {
		t.Fatalf("harness process transcript error = %v, want %v", err, writeErr)
	}
}

type errorSpanTranscriptRecorder struct {
	*memoryRunRecorder
	err error
}

func (recorder *errorSpanTranscriptRecorder) AppendSpanTranscript(string, []byte) error {
	return recorder.err
}

func waitForSpanTranscript(t *testing.T, path, want string) {
	t.Helper()
	deadline := time.After(time.Second)
	for {
		contents, err := os.ReadFile(path)
		if err == nil && strings.Contains(string(contents), want) {
			return
		}
		select {
		case <-deadline:
			t.Fatalf("live transcript %s did not contain %q; contents = %q, error = %v", path, want, contents, err)
		case <-time.After(time.Millisecond):
		}
	}
}

type heldSpanTranscriptAdapter struct {
	stream *heldSpanTranscriptStream
}

func (adapter *heldSpanTranscriptAdapter) Run(context.Context, harness.Request) (harness.Stream, error) {
	return adapter.stream, nil
}

func (adapter *heldSpanTranscriptAdapter) Resume(context.Context, string, harness.Request) (harness.Stream, error) {
	return adapter.stream, nil
}

func (*heldSpanTranscriptAdapter) Attach(context.Context, harness.Request) error { return nil }

func (*heldSpanTranscriptAdapter) AttachSession(context.Context, string, harness.Request) error {
	return nil
}

type heldSpanTranscriptStream struct {
	events chan harness.Event
	done   chan error
}

func (stream *heldSpanTranscriptStream) Events() <-chan harness.Event { return stream.events }

func (stream *heldSpanTranscriptStream) Wait() error { return <-stream.done }

func TestRunRecordsSubagentEventsUnderEachRoleParent(t *testing.T) {
	root := t.TempDir()
	recorder, err := openDiskRun(root, sylhome.Dir{}, io.Discard, RunSpec{
		Kind: runrecord.Implement, TicketRef: "#298", WorkRoot: root, MaxIterations: 1,
	})
	if err != nil {
		t.Fatalf("open Run record: %v", err)
	}
	state := newRunStateTracker(recorder, newRunState(RunSpec{Kind: runrecord.Implement, TicketRef: "#298", MaxIterations: 1}))
	runRole := func(activity runrecord.Activity, label string, events []harness.Event, operationErr error) (*activitySpan, harnessTranscript) {
		t.Helper()
		span, err := startActivitySpan(state, io.Discard, RawHarnessOutput, nil, 1, activity, label, nil)
		if err != nil {
			t.Fatalf("start %s span: %v", label, err)
		}
		adapter := &scriptedConversationAdapter{runs: [][]harness.Event{events}}
		conversation, err := runHarnessConversation(context.Background(), adapter, func(ctx context.Context) (harness.Stream, error) {
			return adapter.Run(ctx, harness.Request{Prompt: label})
		}, conversationOptions{
			request: harness.Request{Prompt: label}, output: io.Discard, mode: RawHarnessOutput,
			role: "test", childSpans: span,
		})
		if err != nil {
			t.Fatalf("run %s harness conversation: %v", label, err)
		}
		if err := span.finish(context.Background(), operationErr); !errors.Is(err, operationErr) {
			t.Fatalf("finish %s span error = %v, want %v", label, err, operationErr)
		}
		return span, conversation
	}

	failedReviewer := errors.New("review turn failed")
	reviewSpan, reviewConversation := runRole(runrecord.Reviewing, "reviewing", []harness.Event{
		{Type: harness.EventAssistantText, Text: "Reviewer prose."},
		{Type: harness.EventSubagentStarted, SubagentID: "standards", SubagentLabel: "Standards review"},
		{Type: harness.EventAssistantText, Text: "Child prose.", SubagentID: "standards"},
		{Type: harness.EventThinkingText, Text: "Child thinking.", SubagentID: "standards"},
		{Type: harness.EventToolUse, ToolName: "Read", ArgumentGist: "review.go", SubagentID: "standards"},
		{Type: harness.EventSubagentStarted, SubagentID: "spec", SubagentLabel: "Spec review"},
		{Type: harness.EventSubagentFinished, SubagentID: "spec"},
	}, failedReviewer)
	if reviewConversation.Transcript != "Reviewer prose." {
		t.Fatalf("review conversation transcript = %q, want parent prose only", reviewConversation.Transcript)
	}
	runRole(runrecord.Implementing, "implementing", []harness.Event{
		{Type: harness.EventSubagentStarted, SubagentID: "helper", SubagentLabel: "Implement helper"},
		{Type: harness.EventSubagentFinished, SubagentID: "helper"},
	}, nil)

	var codexOutput bytes.Buffer
	codexSpan, err := startActivitySpan(state, &codexOutput, ProgressHarnessOutput, nil, 1, runrecord.Implementing, "Codex implementer", nil)
	if err != nil {
		t.Fatalf("start fake Codex span: %v", err)
	}
	codex := &scriptedConversationAdapter{runs: [][]harness.Event{{{Type: harness.EventAssistantText, Text: "Codex worked."}}}}
	_, err = runHarnessConversation(context.Background(), codex, func(ctx context.Context) (harness.Stream, error) {
		return codex.Run(ctx, harness.Request{Prompt: "Codex implementer"})
	}, conversationOptions{
		request: harness.Request{Prompt: "Codex implementer"},
		output:  newLiveHarnessOutput(&codexOutput, ProgressHarnessOutput, "implement", codexSpan.view),
		mode:    ProgressHarnessOutput, role: "implement", childSpans: codexSpan,
	})
	if err != nil {
		t.Fatalf("run fake Codex conversation: %v", err)
	}
	if err := codexSpan.finish(context.Background(), nil); err != nil {
		t.Fatalf("finish fake Codex span: %v", err)
	}
	if strings.Contains(codexOutput.String(), "    ") || strings.Contains(codexOutput.String(), "sub-agent") {
		t.Fatalf("fake Codex output = %q, want no child lines", codexOutput.String())
	}

	activities, err := runrecord.ReadActivities(recorder.dir, nil)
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
	childStart, exists := starts["span-000002"]
	if !exists || childStart.ParentSpanID != reviewSpan.start.SpanID || childStart.TranscriptPath == "" {
		t.Fatalf("subagent span start = %#v, want transcript under reviewer Role", childStart)
	}
	childTranscript, err := os.ReadFile(filepath.Join(recorder.dir, childStart.TranscriptPath))
	if err != nil {
		t.Fatalf("read subagent transcript: %v", err)
	}
	if got, want := string(childTranscript), "Child prose.\nChild thinking.\ntool: Read — review.go\n"; got != want {
		t.Fatalf("subagent transcript = %q, want %q", got, want)
	}
	childrenByParent := make(map[string][]runrecord.ActivitySpanStart)
	for _, event := range activities {
		if event.Start != nil && event.Start.ParentSpanID != "" {
			childrenByParent[event.Start.ParentSpanID] = append(childrenByParent[event.Start.ParentSpanID], *event.Start)
		}
	}
	for _, start := range starts {
		if start.Label == "reviewing" {
			children := childrenByParent[start.SpanID]
			if len(children) != 2 || children[0].Label != "Standards review" || children[1].Label != "Spec review" {
				t.Fatalf("reviewer children = %#v, want both children in start order", children)
			}
			if ends[children[0].SpanID].Outcome != string(activitySpanFailed) || ends[children[1].SpanID].Outcome != string(activitySpanCompleted) {
				t.Fatalf("reviewer child outcomes = %#v and %#v, want parent failure and completed sibling", ends[children[0].SpanID], ends[children[1].SpanID])
			}
		}
		if start.Label == "implementing" {
			children := childrenByParent[start.SpanID]
			if len(children) != 1 || children[0].Label != "Implement helper" {
				t.Fatalf("implementer children = %#v, want helper child", children)
			}
		}
		if start.Label == "Codex implementer" && len(childrenByParent[start.SpanID]) != 0 {
			t.Fatalf("Codex Activity children = %#v, want no child spans", childrenByParent[start.SpanID])
		}
	}
}
