// Package orchestration coordinates Syl runs across harnesses and run records.
package orchestration

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/igorrochap/syl/internal/harness"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/ui"
)

type activitySpanOutcome string

const (
	activitySpanCompleted        activitySpanOutcome = "completed"
	activitySpanFailed           activitySpanOutcome = "failed"
	activitySpanCancelled        activitySpanOutcome = "cancelled"
	activitySpanSkipped          activitySpanOutcome = "skipped"
	activitySpanNoHandoffWritten activitySpanOutcome = "no-handoff-written"
	activitySpanGreen            activitySpanOutcome = "green"
	activitySpanRed              activitySpanOutcome = "red"
)

type activitySpan struct {
	start       runrecord.ActivitySpanStart
	view        *ui.ActivitySpanView
	clock       ui.Clock
	state       *runStateTracker
	iteration   int
	children    map[string]*childActivitySpan
	childOrder  []string
	question    *childActivitySpan
	ended       bool
	compactions int
	transcript  *spanTranscriptWriter
}

type childActivitySpan struct {
	start      runrecord.ActivitySpanStart
	parent     *activitySpan
	viewID     string
	ended      bool
	transcript *spanTranscriptWriter
}

type spanTranscriptWriter struct {
	state        *runStateTracker
	spanID       string
	atLineStart  bool
	lastTextKind spanTranscriptTextKind
}

type spanTranscriptTextKind uint8

const (
	spanTranscriptProse spanTranscriptTextKind = iota + 1
	spanTranscriptThinking
)

func newSpanTranscriptWriter(state *runStateTracker, start runrecord.ActivitySpanStart) *spanTranscriptWriter {
	if start.TranscriptPath == "" {
		return nil
	}
	return &spanTranscriptWriter{state: state, spanID: start.SpanID, atLineStart: true}
}

type timedActivityChild interface {
	finish(ctx context.Context, operationErr error) error
}

type subagentEventSink interface {
	SubagentStarted(id, label string) error
	SubagentTool(id, name, gist string)
	SubagentFinished(id string) error
	SessionCompacted()
	startTimedChild(label string) (timedActivityChild, error)
}

type spanTranscriptSink interface {
	SpanTranscriptEvent(event harness.Event) error
	SubagentTranscriptEvent(event harness.Event) error
}

func startActivitySpan(
	state *runStateTracker,
	output io.Writer,
	mode HarnessOutputMode,
	clock ui.Clock,
	iteration int,
	activity runrecord.Activity,
	label string,
	transcript *ui.CompactTranscript,
) (*activitySpan, error) {
	return startActivitySpanWithAttempt(
		state, output, mode, clock, iteration, activity, label, transcript, 0,
	)
}

func startActivitySpanWithAttempt(
	state *runStateTracker,
	output io.Writer,
	mode HarnessOutputMode,
	clock ui.Clock,
	iteration int,
	activity runrecord.Activity,
	label string,
	transcript *ui.CompactTranscript,
	attempt int,
) (*activitySpan, error) {
	startedAt := spanNow(clock)
	start, err := state.startActivitySpanWithAttempt(iteration, activity, label, startedAt, attempt)
	if err != nil {
		return nil, err
	}
	view, err := startActivitySpanView(output, mode, clock, label, startedAt, transcript)
	if err != nil {
		_ = state.endActivitySpan(runrecord.ActivitySpanEnd{
			SpanID: start.SpanID, EndedAt: spanNow(clock), Outcome: string(activitySpanFailed),
		})
		return nil, err
	}
	return &activitySpan{
		start: start, view: view, clock: clock, state: state, iteration: iteration,
		children: make(map[string]*childActivitySpan), transcript: newSpanTranscriptWriter(state, start),
	}, nil
}

func startUnrecordedActivitySpan(
	output io.Writer,
	mode HarnessOutputMode,
	clock ui.Clock,
	label string,
	transcript *ui.CompactTranscript,
) (*activitySpan, error) {
	startedAt := spanNow(clock)
	view, err := startActivitySpanView(output, mode, clock, label, startedAt, transcript)
	if err != nil {
		return nil, err
	}
	return &activitySpan{
		start: runrecord.ActivitySpanStart{StartedAt: startedAt}, view: view, clock: clock,
		children: make(map[string]*childActivitySpan),
	}, nil
}

func startActivitySpanView(
	output io.Writer,
	mode HarnessOutputMode,
	clock ui.Clock,
	label string,
	startedAt time.Time,
	transcript *ui.CompactTranscript,
) (*ui.ActivitySpanView, error) {
	if mode == RawHarnessOutput {
		return nil, nil
	}
	view := ui.NewActivitySpanView(
		output, ui.DetectCaps(output), clock, ui.DefaultActivityTickerInterval, ui.WithCompactTranscript(transcript),
	)
	if err := view.Start(label, startedAt); err != nil {
		return nil, err
	}
	return view, nil
}

func (span *activitySpan) finishUnrecorded(ctx context.Context, operationErr error) (activitySpanTiming, error) {
	endedAt := spanNow(span.clock)
	outcome := activitySpanOutcomeFor(ctx, operationErr, activitySpanCompleted)
	var viewErr error
	if span.view != nil {
		viewErr = span.view.End(endedAt, string(outcome))
	}
	return activitySpanTiming{startedAt: span.start.StartedAt, endedAt: endedAt, outcome: outcome}, errors.Join(operationErr, viewErr)
}

func (span *activitySpan) finish(ctx context.Context, operationErr error) error {
	return span.finishWithOutcome(ctx, operationErr, activitySpanCompleted)
}

func (span *activitySpan) finishWithOutcome(ctx context.Context, operationErr error, successOutcome activitySpanOutcome) error {
	return span.finishWithOutcomeAndDetails(ctx, operationErr, successOutcome, "")
}

func (span *activitySpan) finishWithDetails(ctx context.Context, operationErr error, details string) error {
	return span.finishWithOutcomeAndDetails(ctx, operationErr, activitySpanCompleted, details)
}

func (span *activitySpan) finishWithOutcomeAndDetails(
	ctx context.Context,
	operationErr error,
	successOutcome activitySpanOutcome,
	details string,
) error {
	if span == nil || span.ended {
		return operationErr
	}
	span.ended = true
	endedAt := spanNow(span.clock)
	outcome := activitySpanOutcomeFor(ctx, operationErr, successOutcome)
	childrenErr := span.finishOpenChildren(endedAt, outcome)
	stateErr := span.state.endActivitySpan(runrecord.ActivitySpanEnd{
		SpanID: span.start.SpanID, EndedAt: endedAt, Outcome: string(outcome), Details: details,
		Compactions: span.compactions,
	})
	var viewErr error
	if span.view != nil {
		viewErr = span.view.End(endedAt, string(outcome))
	}
	if stateErr != nil {
		stateErr = fmt.Errorf("close Activity span %q: %w", span.start.SpanID, stateErr)
	}
	if viewErr != nil {
		viewErr = fmt.Errorf("render Activity span %q: %w", span.start.SpanID, viewErr)
	}
	return errors.Join(operationErr, childrenErr, stateErr, viewErr)
}

func (span *activitySpan) SessionCompacted() {
	if span == nil || span.state == nil || span.ended {
		return
	}
	span.compactions++
	if span.view != nil {
		span.view.SetCompactions(span.compactions)
	}
}

func (span *activitySpan) SubagentStarted(id, label string) error {
	if span == nil || span.state == nil {
		return nil
	}
	if _, exists := span.children[id]; exists {
		return nil
	}
	startedAt := spanNow(span.clock)
	child, err := span.registerChild(span.start.Activity, label, startedAt, withSpanTranscript)
	if err != nil {
		return err
	}
	child.viewID = id
	span.children[id] = child
	span.childOrder = append(span.childOrder, id)
	if span.view == nil {
		return nil
	}
	if err := span.view.SubagentStarted(id, label, startedAt); err != nil {
		return errors.Join(err, span.finishChild(child, activitySpanFailed, spanNow(span.clock), ""))
	}
	return nil
}

func (span *activitySpan) startAwaitingAnswer(question string) (*childActivitySpan, error) {
	if span == nil || span.state == nil {
		return nil, nil
	}
	child, err := span.registerChild(
		runrecord.AwaitingAnswer, question, spanNow(span.clock), withoutSpanTranscript,
	)
	if err != nil {
		return nil, err
	}
	span.question = child
	return child, nil
}

func (span *activitySpan) registerChild(
	activity runrecord.Activity,
	label string,
	startedAt time.Time,
	transcript spanTranscriptMode,
) (*childActivitySpan, error) {
	start, err := span.state.startChildActivitySpan(
		span.start.SpanID, span.iteration, activity, label, startedAt, transcript,
	)
	if err != nil {
		return nil, err
	}
	return &childActivitySpan{
		start: start, parent: span, transcript: newSpanTranscriptWriter(span.state, start),
	}, nil
}

func (span *activitySpan) finishAwaitingAnswer(child *childActivitySpan, answer string, outcome activitySpanOutcome) error {
	if span == nil || span.state == nil || child == nil || child.ended {
		return nil
	}
	if err := span.finishChild(child, outcome, spanNow(span.clock), answer); err != nil {
		return fmt.Errorf("close awaiting-answer span %q: %w", child.start.SpanID, err)
	}
	span.question = nil
	return nil
}

func (span *activitySpan) pauseForQuestion() error {
	if span == nil || span.view == nil {
		return nil
	}
	return span.view.PauseForQuestion()
}

func (span *activitySpan) pauseForFramedQuestion() {
	if span == nil || span.view == nil {
		return
	}
	span.view.Pause()
}

func (span *activitySpan) resumeAfterQuestion() error {
	if span == nil || span.view == nil {
		return nil
	}
	return span.view.ResumeAfterQuestion()
}

func (span *activitySpan) resumeAfterFramedQuestion() {
	if span == nil || span.view == nil {
		return
	}
	span.view.Resume()
}

func (span *activitySpan) recordOutput(value string) {
	if span == nil || span.view == nil {
		return
	}
	span.view.RecordOutput(value)
}

func (span *activitySpan) finishChild(child *childActivitySpan, outcome activitySpanOutcome, endedAt time.Time, answer string) error {
	if child == nil || child.ended {
		return nil
	}
	child.ended = true
	return span.state.endChildActivitySpan(child.start.SpanID, outcome, endedAt, answer)
}

func (span *activitySpan) SubagentTool(id, name, gist string) {
	if span == nil || span.view == nil {
		return
	}
	span.view.SubagentTool(id, name, gist)
}

func (span *activitySpan) SpanTranscriptEvent(event harness.Event) error {
	if span == nil || span.transcript == nil {
		return nil
	}
	return span.transcript.append(event)
}

func (span *activitySpan) SubagentTranscriptEvent(event harness.Event) error {
	if span == nil {
		return nil
	}
	child, exists := span.children[event.SubagentID]
	if !exists || child.transcript == nil {
		return nil
	}
	return child.transcript.append(event)
}

func (writer *spanTranscriptWriter) append(event harness.Event) error {
	switch event.Type {
	case harness.EventAssistantText, harness.EventResult:
		return writer.appendText(event.Text, spanTranscriptProse)
	case harness.EventThinkingText:
		return writer.appendText(event.Text, spanTranscriptThinking)
	case harness.EventToolUse:
		return writer.appendTool(event.ToolName, event.ArgumentGist)
	default:
		return nil
	}
}

func (writer *spanTranscriptWriter) appendText(text string, kind spanTranscriptTextKind) error {
	if writer == nil || text == "" {
		return nil
	}
	contents := []byte(text)
	startsOnNewLine := text[0] == '\n' || text[0] == '\r'
	if !writer.atLineStart && writer.lastTextKind != kind && !startsOnNewLine {
		contents = append([]byte{'\n'}, contents...)
	}
	if err := writer.state.appendSpanTranscript(writer.spanID, contents); err != nil {
		return err
	}
	writer.atLineStart = endsWithLineBreak(contents)
	writer.lastTextKind = kind
	return nil
}

func (writer *spanTranscriptWriter) appendTool(name, gist string) error {
	if writer == nil {
		return nil
	}
	line := "tool: " + name
	if gist != "" {
		line += " — " + gist
	}
	if !writer.atLineStart {
		line = "\n" + line
	}
	line += "\n"
	if err := writer.state.appendSpanTranscript(writer.spanID, []byte(line)); err != nil {
		return err
	}
	writer.atLineStart = true
	writer.lastTextKind = 0
	return nil
}

func endsWithLineBreak(contents []byte) bool {
	last := contents[len(contents)-1]
	return last == '\n' || last == '\r'
}

func (span *activitySpan) SubagentFinished(id string) error {
	if span == nil || span.state == nil {
		return nil
	}
	child, exists := span.children[id]
	if !exists || child.ended {
		return nil
	}
	endedAt := spanNow(span.clock)
	return span.finishChildView(child, activitySpanCompleted, endedAt)
}

func (span *activitySpan) startTimedChild(label string) (timedActivityChild, error) {
	if span == nil || span.state == nil {
		return nil, nil
	}
	startedAt := spanNow(span.clock)
	child, err := span.registerChild(span.start.Activity, label, startedAt, withoutSpanTranscript)
	if err != nil {
		return nil, err
	}
	child.viewID = "activity-" + child.start.SpanID
	span.children[child.viewID] = child
	span.childOrder = append(span.childOrder, child.viewID)
	if span.view == nil {
		return child, nil
	}
	if err := span.view.SubagentStarted(child.viewID, label, startedAt); err != nil {
		return nil, errors.Join(err, span.finishTimedChild(context.Background(), child, err))
	}
	return child, nil
}

func (child *childActivitySpan) finish(ctx context.Context, operationErr error) error {
	return child.parent.finishTimedChild(ctx, child, operationErr)
}

func (span *activitySpan) finishTimedChild(ctx context.Context, child *childActivitySpan, operationErr error) error {
	if child.ended {
		return nil
	}
	endedAt := spanNow(span.clock)
	outcome := activitySpanOutcomeFor(ctx, operationErr, activitySpanCompleted)
	return span.finishChildView(child, outcome, endedAt)
}

func (span *activitySpan) finishChildView(child *childActivitySpan, outcome activitySpanOutcome, endedAt time.Time) error {
	child.ended = true
	stateErr := span.state.endChildActivitySpan(child.start.SpanID, outcome, endedAt, "")
	var viewErr error
	if span.view != nil && child.viewID != "" {
		viewErr = span.view.SubagentFinished(child.viewID, endedAt, string(outcome))
	}
	return errors.Join(stateErr, viewErr)
}

func (span *activitySpan) finishOpenChildren(endedAt time.Time, outcome activitySpanOutcome) error {
	var childErrors []error
	for _, id := range span.childOrder {
		child := span.children[id]
		if child.ended {
			continue
		}
		child.ended = true
		if err := span.state.endChildActivitySpan(child.start.SpanID, outcome, endedAt, ""); err != nil {
			childErrors = append(childErrors, err)
		}
		if span.view != nil {
			if err := span.view.SubagentFinished(child.viewID, endedAt, string(outcome)); err != nil {
				childErrors = append(childErrors, err)
			}
		}
	}
	if span.question != nil && !span.question.ended {
		if err := span.finishChild(span.question, outcome, endedAt, ""); err != nil {
			childErrors = append(childErrors, err)
		}
	}
	return errors.Join(childErrors...)
}

func startStalledSessionRecoveryChild(sink subagentEventSink) (timedActivityChild, error) {
	if sink == nil {
		return nil, nil
	}
	return sink.startTimedChild("recovering stalled session")
}

func finishStalledSessionRecoveryChild(
	ctx context.Context,
	child timedActivityChild,
	operationErr error,
) error {
	if child == nil {
		return nil
	}
	return child.finish(ctx, operationErr)
}

type activitySpanContext struct {
	state      *runStateTracker
	output     io.Writer
	mode       HarnessOutputMode
	clock      ui.Clock
	iteration  int
	transcript *ui.CompactTranscript
}

func newActivitySpanContext(options ImplementOptions, state *runStateTracker, iteration int) activitySpanContext {
	return activitySpanContext{
		state: state, output: options.Output, mode: harnessOutputMode(options.Verbose, options.Raw),
		clock: options.Clock, iteration: iteration, transcript: options.CompactTranscript,
	}
}

func (spans activitySpanContext) run(
	ctx context.Context,
	activity runrecord.Activity,
	label string,
	operation func() error,
) error {
	return spans.runWithDetails(ctx, activity, label, func() (string, error) {
		return "", operation()
	})
}

func (spans activitySpanContext) runWithDetails(
	ctx context.Context,
	activity runrecord.Activity,
	label string,
	operation func() (string, error),
) error {
	span, err := startActivitySpan(
		spans.state, spans.output, spans.mode, spans.clock, spans.iteration, activity, label, spans.transcript,
	)
	if err != nil {
		return err
	}
	details, operationErr := operation()
	return span.finishWithDetails(ctx, operationErr, details)
}

type activitySpanTiming struct {
	startedAt time.Time
	endedAt   time.Time
	outcome   activitySpanOutcome
}

func activitySpanOutcomeFor(
	ctx context.Context,
	operationErr error,
	successOutcome activitySpanOutcome,
) activitySpanOutcome {
	if operationErr == nil {
		return successOutcome
	}
	if errors.Is(operationErr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return activitySpanCancelled
	}
	return activitySpanFailed
}

func recordActivitySpan(
	state *runStateTracker,
	iteration int,
	activity runrecord.Activity,
	label string,
	timing activitySpanTiming,
) error {
	start, err := state.startActivitySpan(iteration, activity, label, timing.startedAt)
	if err != nil {
		return err
	}
	return state.endActivitySpan(runrecord.ActivitySpanEnd{
		SpanID: start.SpanID, EndedAt: timing.endedAt, Outcome: string(timing.outcome),
	})
}

type activitySpanOutput struct {
	output io.Writer
	view   *ui.ActivitySpanView
}

func (writer activitySpanOutput) Write(contents []byte) (int, error) {
	output := writer.output
	if output == nil {
		output = io.Discard
	}
	if writer.view == nil {
		return output.Write(contents)
	}
	writer.view.Pause()
	written, err := output.Write(contents)
	if written > 0 {
		writer.view.RecordOutput(string(contents[:written]))
	}
	writer.view.Resume()
	if written < len(contents) && err == nil {
		err = io.ErrShortWrite
	}
	return written, err
}

func spanNow(clock ui.Clock) time.Time {
	return ui.ClockNow(clock)
}
