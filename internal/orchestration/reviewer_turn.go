package orchestration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/igorrochap/syl/internal/harness"
	"github.com/igorrochap/syl/internal/ui"
	"github.com/igorrochap/syl/internal/verdict"
)

// RunReviewExecution runs one reviewer turn and returns its parsed verdict and transcript.
func RunReviewExecution(ctx context.Context, adapter harness.Adapter, request harness.Request, output io.Writer, mode HarnessOutputMode, questions *QuestionHandler) (ReviewExecution, error) {
	return runReviewExecution(ctx, adapter, reviewExecutionOptions{
		request: request, output: output, mode: mode, questions: questions,
	})
}

func runReviewExecutionWithActivitySpan(ctx context.Context, adapter harness.Adapter, options reviewExecutionOptions) (ReviewExecution, error) {
	visibleOutput := newLiveHarnessOutput(options.output, options.mode, "review", options.span)
	options.output = visibleOutput
	if options.mode == RawHarnessOutput {
		return runReviewExecution(ctx, adapter, options)
	}
	progress := newReviewProgressWriter(visibleOutput, options.mode)
	options.output = progress
	options.turnOutput = progress
	return runReviewExecution(ctx, adapter, options)
}

type reviewTurnOutput interface {
	EndTurn() error
}

type reviewExecutionOptions struct {
	request          harness.Request
	freshRequest     harness.Request
	output           io.Writer
	mode             HarnessOutputMode
	questions        *QuestionHandler
	span             *ui.ActivitySpanView
	turnOutput       reviewTurnOutput
	initialSessionID string
	disableRecovery  bool
	start            harnessStreamStarter
	childSpans       subagentEventSink
}

type reviewResumeOptions struct {
	sessionID    string
	request      harness.Request
	resumePrompt string
	output       io.Writer
	mode         HarnessOutputMode
	questions    *QuestionHandler
	span         *ui.ActivitySpanView
	childSpans   subagentEventSink
}

func runReviewExecution(ctx context.Context, adapter harness.Adapter, options reviewExecutionOptions) (ReviewExecution, error) {
	options.freshRequest = options.request
	options.start = func(runContext context.Context) (harness.Stream, error) {
		return adapter.Run(runContext, options.request)
	}
	return runReviewExecutionFrom(ctx, adapter, options)
}

func runReviewExecutionWithResumeFallback(ctx context.Context, adapter harness.Adapter, options reviewResumeOptions) (ReviewExecution, error) {
	sessionID, hasSession := normalizeSessionID(options.sessionID)
	if !hasSession {
		return runReviewExecutionWithActivitySpan(ctx, adapter, reviewExecutionOptions{
			request: options.request, output: options.output, mode: options.mode,
			questions: options.questions, span: options.span, childSpans: options.childSpans,
		})
	}

	visibleOutput := newLiveHarnessOutput(options.output, options.mode, "review", options.span)
	progress := newReviewProgressWriter(visibleOutput, options.mode)
	resumeRequest := options.request
	resumeRequest.Prompt = options.resumePrompt
	review, err := runReviewExecutionFrom(ctx, adapter, reviewExecutionOptions{
		request:          resumeRequest,
		freshRequest:     options.request,
		output:           progress,
		mode:             options.mode,
		questions:        options.questions,
		turnOutput:       progress,
		childSpans:       options.childSpans,
		initialSessionID: sessionID,
		start: func(runContext context.Context) (harness.Stream, error) {
			stream, resumeErr := adapter.Resume(runContext, sessionID, resumeRequest)
			if resumeErr != nil {
				return nil, &reviewResumeStartError{cause: resumeErr}
			}
			return stream, nil
		},
	})
	if err == nil {
		return review, nil
	}

	var resumeErr *reviewResumeError
	if !errors.As(err, &resumeErr) {
		return review, err
	}
	if err := progress.EndTurn(); err != nil {
		return resumeErr.execution, fmt.Errorf("flush failed resumed review output: %w", err)
	}
	fresh, freshErr := runReviewExecutionFrom(ctx, adapter, reviewExecutionOptions{
		request:      options.request,
		freshRequest: options.request,
		output:       progress,
		mode:         options.mode,
		questions:    options.questions,
		turnOutput:   progress,
		childSpans:   options.childSpans,
		start: func(runContext context.Context) (harness.Stream, error) {
			return adapter.Run(runContext, options.request)
		},
	})
	if freshErr != nil {
		return appendReviewExecutions(resumeErr.execution, fresh), freshErr
	}
	return fresh, nil
}

type reviewResumeError struct {
	cause     error
	execution ReviewExecution
}

func (e *reviewResumeError) Error() string {
	return fmt.Sprintf("resume reviewer session: %v", e.cause)
}

func (e *reviewResumeError) Unwrap() error { return e.cause }

type reviewResumeStartError struct {
	cause error
}

func (e *reviewResumeStartError) Error() string { return e.cause.Error() }

func (e *reviewResumeStartError) Unwrap() error { return e.cause }

func runReviewExecutionFrom(ctx context.Context, adapter harness.Adapter, options reviewExecutionOptions) (ReviewExecution, error) {
	var feed bytes.Buffer
	artifactOutput := newPlainHarnessOutput(&feed, options.mode)
	first, err := runHarnessConversation(ctx, adapter, options.start, conversationOptions{
		request:    options.request,
		output:     options.output,
		artifact:   artifactOutput,
		mode:       options.mode,
		questions:  options.questions,
		role:       "review",
		sessionID:  options.initialSessionID,
		childSpans: options.childSpans,
	})
	if err != nil {
		return handleReviewConversationError(ctx, adapter, options, first, &feed, artifactOutput, err)
	}
	if err := endReviewTurn(options.turnOutput); err != nil {
		return ReviewExecution{
			Transcript: first.Transcript, Feed: feed.String(), FailureTail: first.FailureTail,
			SessionIDs: first.SessionIDs,
		}, err
	}
	return finishReviewExecution(ctx, adapter, options, first, &feed, artifactOutput)
}

func handleReviewConversationError(
	ctx context.Context,
	adapter harness.Adapter,
	options reviewExecutionOptions,
	transcript harnessTranscript,
	feed *bytes.Buffer,
	artifact io.Writer,
	conversationErr error,
) (ReviewExecution, error) {
	execution := ReviewExecution{
		Transcript:  transcript.Transcript,
		Feed:        feed.String(),
		FailureTail: transcript.FailureTail,
		SessionIDs:  transcript.SessionIDs,
	}
	var resumeStartErr *reviewResumeStartError
	if errors.As(conversationErr, &resumeStartErr) {
		return execution, &reviewResumeError{cause: resumeStartErr.cause, execution: execution}
	}
	var stalled *harness.SessionStalledError
	if errors.As(conversationErr, &stalled) {
		if options.disableRecovery {
			return execution, fmt.Errorf("run review harness: %w", conversationErr)
		}
		execution.SessionIDs = appendSessionID(execution.SessionIDs, stalled.SessionID)
		if turnErr := endReviewTurn(options.turnOutput); turnErr != nil {
			return execution, errors.Join(fmt.Errorf("run review harness: %w", conversationErr), turnErr)
		}
		return recoverStalledReview(ctx, adapter, options, execution, stalled, feed, artifact)
	}
	reviewErr := fmt.Errorf("run review harness: %w", conversationErr)
	if options.initialSessionID == "" {
		return execution, reviewErr
	}
	return execution, &reviewResumeError{cause: reviewErr, execution: execution}
}

func finishReviewExecution(
	ctx context.Context,
	adapter harness.Adapter,
	options reviewExecutionOptions,
	first harnessTranscript,
	feed *bytes.Buffer,
	artifact io.Writer,
) (ReviewExecution, error) {
	reviewVerdict, parseErr := verdict.Parse(first.Transcript)
	if parseErr == nil {
		return ReviewExecution{
			Verdict: reviewVerdict, Transcript: first.Transcript, Feed: feed.String(),
			FailureTail: first.FailureTail, SessionIDs: first.SessionIDs,
		}, nil
	}
	if len(first.SessionIDs) == 0 {
		execution := ReviewExecution{
			Transcript: first.Transcript, Feed: feed.String(), FailureTail: first.FailureTail,
			SessionIDs: first.SessionIDs,
		}
		return execution, &UnparseableVerdictError{Execution: execution, Cause: parseErr}
	}

	retryOptions := conversationOptions{
		request:   options.request,
		output:    options.output,
		artifact:  artifact,
		mode:      options.mode,
		questions: options.questions,
		role:      "review",
		sessionID: first.SessionIDs[len(first.SessionIDs)-1],
	}
	retryOptions.request.Prompt = verdictRepairPrompt(parseErr)
	retry, err := retryReviewDetails(ctx, adapter, retryOptions)
	initial := ReviewExecution{
		Transcript: first.Transcript, Feed: feed.String(), FailureTail: first.FailureTail,
		SessionIDs: first.SessionIDs,
	}
	execution := mergeReviewExecution(initial, retry)
	if err != nil {
		var stalled *harness.SessionStalledError
		if !errors.As(err, &stalled) || options.disableRecovery {
			return execution, err
		}
		execution.SessionIDs = appendSessionID(execution.SessionIDs, stalled.SessionID)
		if turnErr := endReviewTurn(options.turnOutput); turnErr != nil {
			return execution, errors.Join(err, turnErr)
		}
		return recoverStalledReview(ctx, adapter, options, execution, stalled, feed, artifact)
	}
	if err := endReviewTurn(options.turnOutput); err != nil {
		return execution, err
	}
	reviewVerdict, parseErr = verdict.Parse(execution.Transcript)
	if parseErr == nil {
		execution.Verdict = reviewVerdict
		return execution, nil
	}
	return execution, &UnparseableVerdictError{Execution: execution, Cause: parseErr}
}

func verdictRepairPrompt(parseErr error) string {
	return fmt.Sprintf(`The verdict parser rejected your response: %v

Return the complete corrected verdict block, not only the changed finding. Preserve the verdict status, severity, and substance of every finding, including findings that were already valid.

%s`, parseErr, reviewFindingFormatInstruction)
}

func recoverStalledReview(
	ctx context.Context,
	adapter harness.Adapter,
	options reviewExecutionOptions,
	first ReviewExecution,
	stalled *harness.SessionStalledError,
	feed *bytes.Buffer,
	artifact io.Writer,
) (ReviewExecution, error) {
	sessionID, ok := normalizeSessionID(stalled.SessionID)
	if !ok {
		sessionID = lastUsableSessionID(first.SessionIDs)
	}
	if sessionID == "" {
		return first, fmt.Errorf("review: stalled session has no session id: %w", stalled)
	}
	request := options.request
	request.Prompt = stalledReviewRecoveryPrompt(stalled.Reports, stalled.Limit)
	recoveryChild, err := startStalledSessionRecoveryChild(options.childSpans)
	if err != nil {
		return first, err
	}
	retryOptions := conversationOptions{
		request:    request,
		output:     options.output,
		artifact:   artifact,
		mode:       options.mode,
		questions:  options.questions,
		role:       "review",
		sessionID:  sessionID,
		childSpans: options.childSpans,
	}
	retry, retryErr := retryReviewDetails(ctx, adapter, retryOptions)
	recoverySpanErr := finishStalledSessionRecoveryChild(ctx, recoveryChild, retryErr)
	retryErr = errors.Join(retryErr, recoverySpanErr)
	turnErr := endReviewTurn(options.turnOutput)
	combined := mergeReviewExecution(first, retry)
	combined.Feed = feed.String()
	if retryErr != nil {
		if turnErr != nil {
			return combined, errors.Join(retryErr, turnErr)
		}
		var resumeStartErr *reviewResumeStartError
		if errors.As(retryErr, &resumeStartErr) {
			return rerunStalledReviewInFreshSession(ctx, adapter, options, first)
		}
		return combined, retryErr
	}
	if turnErr != nil {
		return combined, turnErr
	}

	reviewVerdict, parseErr := verdict.Parse(combined.Transcript)
	if parseErr != nil {
		return combined, &UnparseableVerdictError{Execution: combined, Cause: parseErr}
	}
	combined.Verdict = reviewVerdict
	return combined, nil
}

func rerunStalledReviewInFreshSession(
	ctx context.Context,
	adapter harness.Adapter,
	options reviewExecutionOptions,
	first ReviewExecution,
) (ReviewExecution, error) {
	request := options.freshRequest
	if strings.TrimSpace(request.Prompt) == "" {
		request = options.request
	}
	fresh, err := runReviewExecutionFrom(ctx, adapter, reviewExecutionOptions{
		request:         request,
		freshRequest:    request,
		output:          options.output,
		mode:            options.mode,
		questions:       options.questions,
		turnOutput:      options.turnOutput,
		childSpans:      options.childSpans,
		disableRecovery: true,
		start: func(runContext context.Context) (harness.Stream, error) {
			return adapter.Run(runContext, request)
		},
	})
	combined := appendReviewExecutions(first, fresh)
	combined.Verdict = fresh.Verdict
	return combined, err
}

func appendStalledReviewTurn(first ReviewExecution, retry harnessTranscript, feed string) ReviewExecution {
	combined := mergeReviewExecution(first, retry)
	combined.Feed = feed
	return combined
}

func stalledReviewRecoveryPrompt(reports []harness.SubagentReport, limit harness.SessionStallLimit) string {
	var prompt strings.Builder
	if limit == harness.NoProgressLimit {
		prompt.WriteString("The reviewer session exceeded its no-progress limit. ")
	} else {
		prompt.WriteString("The reviewer session stalled after its subagents finished. ")
	}
	prompt.WriteString("Continue from the existing session transcript, merge the finished subagent reports when available, and end with the mandatory verdict block from the code-review skill.\n")
	if len(reports) == 0 {
		return prompt.String()
	}
	useReportPaths := false
	var totalTextBytes int
	for _, report := range reports {
		totalTextBytes += len(report.Text)
		if report.TooLarge || report.Text == "" {
			useReportPaths = true
		}
	}
	if totalTextBytes > harness.StalledSessionReportTextLimit {
		useReportPaths = true
	}
	if useReportPaths {
		prompt.WriteString("Read and merge the finished subagent reports at these paths:\n")
		for _, report := range reports {
			prompt.WriteString("- ")
			prompt.WriteString(report.Path)
			prompt.WriteByte('\n')
		}
		return prompt.String()
	}

	prompt.WriteString("Finished subagent reports:\n")
	for index, report := range reports {
		fmt.Fprintf(&prompt, "\n--- Report %d (%s) ---\n%s\n", index+1, report.Path, report.Text)
	}
	prompt.WriteString("Merge the reports into the review.")
	return prompt.String()
}

func appendReviewExecutions(first, next ReviewExecution) ReviewExecution {
	combined := mergeReviewExecution(first, harnessTranscript{
		Transcript: next.Transcript, FailureTail: next.FailureTail, SessionIDs: next.SessionIDs,
	})
	combined.Feed = appendReviewTranscript(first.Feed, next.Feed)
	return combined
}

func mergeReviewExecution(first ReviewExecution, next harnessTranscript) ReviewExecution {
	return ReviewExecution{
		Transcript:  appendReviewTranscript(first.Transcript, next.Transcript),
		Feed:        first.Feed,
		FailureTail: appendReviewTranscript(first.FailureTail, next.FailureTail),
		SessionIDs:  append(append([]string(nil), first.SessionIDs...), next.SessionIDs...),
	}
}

func recordFailedReviewTurn(recorder RunRecorder, iteration int, execution ReviewExecution, failure error) error {
	if err := recorder.RecordReviewOutput(iteration, execution); err != nil {
		return err
	}
	if err := recorder.RecordFailure(iteration, "review", failure.Error()); err != nil {
		return err
	}
	return recorder.RecordSessions(iteration, "review", execution.SessionIDs)
}

func reviewTranscriptSavedError(err error, dir string) error {
	return fmt.Errorf("%w; full review transcript saved in run artifacts directory %s", err, dir)
}

func endReviewTurn(turnOutput reviewTurnOutput) error {
	if turnOutput == nil {
		return nil
	}
	if err := turnOutput.EndTurn(); err != nil {
		return fmt.Errorf("flush review output: %w", err)
	}
	return nil
}

func lastUsableSessionID(sessionIDs []string) string {
	for index := len(sessionIDs) - 1; index >= 0; index-- {
		if sessionID, ok := normalizeSessionID(sessionIDs[index]); ok {
			return sessionID
		}
	}
	return ""
}

func retryReviewDetails(ctx context.Context, adapter harness.Adapter, options conversationOptions) (harnessTranscript, error) {
	transcript, err := runHarnessConversation(ctx, adapter, func(resumeContext context.Context) (harness.Stream, error) {
		stream, resumeErr := adapter.Resume(resumeContext, options.sessionID, options.request)
		if resumeErr != nil {
			return nil, &reviewResumeStartError{cause: resumeErr}
		}
		return stream, nil
	}, options)
	if err != nil {
		return transcript, fmt.Errorf("re-ask reviewer for verdict: %w", err)
	}
	return transcript, nil
}

func appendReviewTranscript(first, retry string) string {
	// Keep both turns so the parser's last-block rule can select the retry's
	// corrected verdict while retaining the complete review transcript.
	if first != "" && retry != "" && !strings.HasSuffix(first, "\n") {
		first += "\n"
	}
	return first + retry
}
