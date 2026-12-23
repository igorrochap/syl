package orchestration

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/igorrochap/syl/internal/harness"
)

type harnessStreamStarter func(context.Context) (harness.Stream, error)

type harnessTranscript struct {
	Feed        string
	Transcript  string
	FailureTail string
	SessionIDs  []string
}

type conversationOptions struct {
	request    harness.Request
	output     io.Writer
	artifact   io.Writer
	mode       HarnessOutputMode
	questions  *QuestionHandler
	sessionID  string
	role       string
	childSpans subagentEventSink
}

func normalizeSessionID(value string) (string, bool) {
	value = strings.TrimSpace(value)
	return value, value != ""
}

func appendSessionID(sessionIDs []string, sessionID string) []string {
	sessionID, ok := normalizeSessionID(sessionID)
	if !ok {
		return sessionIDs
	}
	for _, recorded := range sessionIDs {
		if recorded == sessionID {
			return sessionIDs
		}
	}
	return append([]string{sessionID}, sessionIDs...)
}

type harnessStreamResult struct {
	Transcript string
	SessionIDs []string
	Question   string
	Blocked    bool
}

func runHarnessConversation(ctx context.Context, adapter harness.Adapter, start harnessStreamStarter, options conversationOptions) (harnessTranscript, error) {
	var transcript strings.Builder
	var failureTail strings.Builder
	var sessionIDs []string
	failureTailOutput := newPlainHarnessOutput(&failureTail, ParsedHarnessOutput)
	sessionID, _ := normalizeSessionID(options.sessionID)
	next := start
	questionPresentation := questionPresentationFor(options.mode)

	// Returning stops every harness this conversation started, so a
	// conversation that fails mid-stream cannot keep its harness running
	// alongside the caller's retry or fallback.
	conversationContext, stopConversation := context.WithCancel(ctx)
	defer stopConversation()

	for {
		stream, err := next(conversationContext)
		if err != nil {
			return currentConversationTranscript(&transcript, &failureTail, sessionIDs, sessionID), err
		}
		knownSessionID, known := knownStreamSession(stream)
		if known {
			sessionIDs = appendSessionID(sessionIDs, knownSessionID)
			sessionID = firstSessionID(sessionID, knownSessionID)
		}

		result, err := consumeHarnessStream(stream, streamEventOptions{
			output: options.output, artifact: options.artifact, failureTail: failureTailOutput,
			mode: options.mode, captureSessionEvents: !known, childSpans: options.childSpans,
		})
		appendTranscript(&transcript, result.Transcript)
		sessionIDs = append(sessionIDs, result.SessionIDs...)
		sessionID = firstSessionID(sessionID, result.SessionIDs...)
		if err != nil {
			go releaseAbandonedStream(stream)
			return currentConversationTranscript(&transcript, &failureTail, sessionIDs, sessionID), err
		}
		if !result.Blocked {
			return harnessTranscript{
				Transcript: transcript.String(), FailureTail: failureTail.String(),
				SessionIDs: appendSessionID(sessionIDs, sessionID),
			}, nil
		}
		if err := questionAnswerable(options.questions, sessionID); err != nil {
			return currentConversationTranscript(&transcript, &failureTail, sessionIDs, sessionID), err
		}

		answer, err := options.questions.handle(ctx, options.role, result.Question, questionPresentation)
		if err != nil {
			return currentConversationTranscript(&transcript, &failureTail, sessionIDs, sessionID), err
		}
		next = func(resumeContext context.Context) (harness.Stream, error) {
			resumeRequest := options.request
			resumeRequest.Prompt = answer
			return adapter.Resume(resumeContext, sessionID, resumeRequest)
		}
	}
}

func currentConversationTranscript(
	transcript *strings.Builder,
	failureTail *strings.Builder,
	sessionIDs []string,
	sessionID string,
) harnessTranscript {
	return harnessTranscript{
		Transcript: transcript.String(), FailureTail: failureTail.String(),
		SessionIDs: appendSessionID(sessionIDs, sessionID),
	}
}

// knownStreamSession reports the session a stream announced before emitting
// events, in which case its session events need not be captured.
func knownStreamSession(stream harness.Stream) (string, bool) {
	knownSession, ok := stream.(harness.SessionStream)
	if !ok {
		return "", false
	}
	return normalizeSessionID(knownSession.SessionID())
}

// firstSessionID keeps the conversation's current session once one is known,
// otherwise it adopts the first candidate.
func firstSessionID(current string, candidates ...string) string {
	if current != "" {
		return current
	}
	for _, candidate := range candidates {
		if candidate != "" {
			return candidate
		}
	}
	return ""
}

func appendTranscript(transcript *strings.Builder, text string) {
	if text == "" {
		return
	}
	if transcript.Len() > 0 && !strings.HasSuffix(transcript.String(), "\n") {
		transcript.WriteString("\n")
	}
	transcript.WriteString(text)
}

func consumeHarnessStream(stream harness.Stream, options streamEventOptions) (harnessStreamResult, error) {
	startHarnessTurn(options.output)
	var transcript strings.Builder
	var sessionIDs []string
	var pendingRaw []harness.Event
	var artifactPendingRaw []harness.Event
	options.parser = newQuestionParser()
	options.pendingRaw = &pendingRaw
	options.artifactPendingRaw = &artifactPendingRaw
	options.artifactMode = artifactHarnessOutputMode(options.mode)
	state := harnessStreamState{
		transcript:           &transcript,
		sessionIDs:           &sessionIDs,
		captureSessionEvents: options.captureSessionEvents,
		assistantTextSeen:    false,
	}
	events := stream.Events()
	if blocked, err := consumeHarnessEvents(events, stream, &state, options); err != nil {
		return currentHarnessStreamResult(&state, sessionIDs), err
	} else if blocked {
		return harnessStreamResult{
			Transcript: state.transcript.String(), SessionIDs: sessionIDs,
			Question: state.question, Blocked: true,
		}, nil
	}

	if err := flushHarnessStream(&state, options); err != nil {
		return currentHarnessStreamResult(&state, sessionIDs), err
	}
	if err := finishHarnessOutput(options.output); err != nil {
		return currentHarnessStreamResult(&state, sessionIDs), err
	}
	if err := finishHarnessOutput(options.artifact); err != nil {
		return currentHarnessStreamResult(&state, sessionIDs), err
	}
	if err := finishHarnessOutput(options.failureTail); err != nil {
		return currentHarnessStreamResult(&state, sessionIDs), err
	}
	if err := stream.Wait(); err != nil {
		return currentHarnessStreamResult(&state, sessionIDs), fmt.Errorf("read harness: %w", err)
	}
	return currentHarnessStreamResult(&state, sessionIDs), nil
}

func currentHarnessStreamResult(state *harnessStreamState, sessionIDs []string) harnessStreamResult {
	return harnessStreamResult{Transcript: state.transcript.String(), SessionIDs: sessionIDs}
}

func consumeHarnessEvents(events <-chan harness.Event, stream harness.Stream, state *harnessStreamState, options streamEventOptions) (bool, error) {
	for event := range events {
		blocked, err := state.process(event, options)
		if err != nil {
			err = errors.Join(err, finishHarnessOutput(options.failureTail))
			return false, err
		}
		if !blocked {
			continue
		}
		if err := drainHarnessStream(events, stream); err != nil {
			return false, fmt.Errorf("finish harness turn after QUESTION: %w", err)
		}
		if err := finishHarnessOutput(options.output); err != nil {
			return false, err
		}
		if err := finishHarnessOutput(options.artifact); err != nil {
			return false, err
		}
		if err := finishHarnessOutput(options.failureTail); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

func flushHarnessStream(state *harnessStreamState, options streamEventOptions) error {
	if err := flushRawEvents(options.output, *options.pendingRaw); err != nil {
		return err
	}
	if err := flushRawEvents(options.artifact, *options.artifactPendingRaw); err != nil {
		return err
	}
	flush := options.parser.Flush()
	if flush == "" {
		return nil
	}
	flushEvent := harness.Event{Type: harness.EventAssistantText, Text: flush}
	if err := recordSpanTranscriptEvent(options.childSpans, flushEvent, flush, true); err != nil {
		return err
	}
	state.transcript.WriteString(flush)
	if options.mode != RawHarnessOutput {
		if err := writeParsedEvent(options.output, flushEvent); err != nil {
			return err
		}
	}
	if options.artifact != nil && options.artifactMode != RawHarnessOutput {
		if err := writeParsedEvent(options.artifact, flushEvent); err != nil {
			return err
		}
	}
	return renderFailureTail(options.failureTail, flushEvent, questionParseResult{VisibleText: flush})
}

type streamEventOptions struct {
	output               io.Writer
	artifact             io.Writer
	failureTail          io.Writer
	mode                 HarnessOutputMode
	artifactMode         HarnessOutputMode
	parser               *questionParser
	pendingRaw           *[]harness.Event
	artifactPendingRaw   *[]harness.Event
	childSpans           subagentEventSink
	captureSessionEvents bool
}

type harnessStreamState struct {
	transcript           *strings.Builder
	sessionIDs           *[]string
	captureSessionEvents bool
	assistantTextSeen    bool
	question             string
}

func (s *harnessStreamState) process(event harness.Event, options streamEventOptions) (bool, error) {
	s.captureSessionID(event)
	useEventText := eventCarriesTranscriptText(event, s.assistantTextSeen)
	parsed := questionParseResult{}
	if useEventText {
		parsed = options.parser.Feed(event.Text)
	}
	if err := processSubagentEvent(event, options.childSpans); err != nil {
		return false, err
	}
	if err := recordSpanTranscriptEvent(options.childSpans, event, parsed.VisibleText, useEventText); err != nil {
		return false, err
	}
	if event.SubagentID != "" && isSubagentContentEvent(event) {
		return false, nil
	}
	if err := s.renderEvent(event, parsed, options); err != nil {
		return false, err
	}
	s.recordEventText(event, parsed, useEventText)
	if parsed.Found {
		s.question = parsed.Question
		return true, nil
	}
	return false, harnessResultError(event)
}

func (s *harnessStreamState) captureSessionID(event harness.Event) {
	if s.captureSessionEvents && event.SessionID != "" {
		*s.sessionIDs = append(*s.sessionIDs, event.SessionID)
	}
}

func (s *harnessStreamState) renderEvent(event harness.Event, parsed questionParseResult, options streamEventOptions) error {
	if err := renderHarnessEvent(options.output, options.mode, event, parsed, options.parser, options.pendingRaw); err != nil {
		return err
	}
	if options.artifact == nil {
		return renderFailureTail(options.failureTail, event, parsed)
	}
	if err := renderHarnessEvent(options.artifact, options.artifactMode, event, parsed, options.parser, options.artifactPendingRaw); err != nil {
		return err
	}
	return renderFailureTail(options.failureTail, event, parsed)
}

func (s *harnessStreamState) recordEventText(event harness.Event, parsed questionParseResult, useEventText bool) {
	if useEventText {
		s.transcript.WriteString(parsed.VisibleText)
	}
	if event.Type == harness.EventAssistantText {
		s.assistantTextSeen = true
	}
}

func processSubagentEvent(event harness.Event, spans subagentEventSink) error {
	if spans == nil {
		return nil
	}
	switch event.Type {
	case harness.EventCompaction:
		spans.SessionCompacted()
	case harness.EventSubagentStarted:
		return processSubagentStarted(event, spans)
	case harness.EventSubagentFinished:
		return processSubagentFinished(event, spans)
	case harness.EventToolUse:
		processSubagentTool(event, spans)
	}
	return nil
}

func processSubagentStarted(event harness.Event, spans subagentEventSink) error {
	id := strings.TrimSpace(event.SubagentID)
	label := strings.TrimSpace(event.SubagentLabel)
	if id == "" || label == "" {
		return errors.New("record subagent start: id and label are required")
	}
	if err := spans.SubagentStarted(id, label); err != nil {
		return fmt.Errorf("record subagent start: %w", err)
	}
	return nil
}

func processSubagentFinished(event harness.Event, spans subagentEventSink) error {
	id := strings.TrimSpace(event.SubagentID)
	if id == "" {
		return nil
	}
	if err := spans.SubagentFinished(id); err != nil {
		return fmt.Errorf("record subagent finish: %w", err)
	}
	return nil
}

func processSubagentTool(event harness.Event, spans subagentEventSink) {
	if id := strings.TrimSpace(event.SubagentID); id != "" {
		spans.SubagentTool(id, event.ToolName, event.ArgumentGist)
	}
}

func eventCarriesTranscriptText(event harness.Event, assistantTextSeen bool) bool {
	if event.SubagentID != "" {
		return false
	}
	if event.Type == harness.EventAssistantText {
		return true
	}
	return event.Type == harness.EventResult && !assistantTextSeen
}

func recordSpanTranscriptEvent(
	spans subagentEventSink,
	event harness.Event,
	visibleText string,
	useEventText bool,
) error {
	sink, ok := spans.(spanTranscriptSink)
	if !ok {
		return nil
	}
	if event.SubagentID != "" {
		if isSubagentContentEvent(event) {
			return sink.SubagentTranscriptEvent(event)
		}
		return nil
	}
	if event.Type == harness.EventThinkingText {
		return sink.SpanTranscriptEvent(event)
	}
	if useEventText {
		event.Text = visibleText
		return sink.SpanTranscriptEvent(event)
	}
	if event.Type == harness.EventToolUse {
		return sink.SpanTranscriptEvent(event)
	}
	return nil
}

func isSubagentContentEvent(event harness.Event) bool {
	switch event.Type {
	case harness.EventAssistantText, harness.EventThinkingText, harness.EventToolUse:
		return true
	default:
		return false
	}
}

func harnessResultError(event harness.Event) error {
	if event.Type != harness.EventResult || !event.IsError {
		return nil
	}
	harnessError := event.Text
	if harnessError == "" {
		harnessError = "unknown harness error"
	}
	return fmt.Errorf("harness returned an error: %s", harnessError)
}

func drainHarnessStream(events <-chan harness.Event, stream harness.Stream) error {
	for range events {
	}
	return stream.Wait()
}

// releaseAbandonedStream reads what remains of a stopped stream so the adapter
// can finish and reap its harness process. The stream already failed, so its
// exit error carries nothing new.
func releaseAbandonedStream(stream harness.Stream) {
	_ = drainHarnessStream(stream.Events(), stream)
}
