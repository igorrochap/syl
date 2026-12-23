package orchestration

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/igorrochap/syl/internal/harness"
	"github.com/igorrochap/syl/internal/ui"
)

type implementExecution struct {
	harnessTranscript
	freshSession bool
}

type implementExecutionOptions struct {
	request              harness.Request
	freshRecoveryRequest func(context.Context) (harness.Request, error)
	fallbackIteration    int
	output               io.Writer
	mode                 HarnessOutputMode
	questions            *QuestionHandler
	span                 *ui.ActivitySpanView
	childSpans           subagentEventSink
	initialSessionID     string
	start                harnessStreamStarter
}

func runImplementRole(ctx context.Context, adapter harness.Adapter, options implementExecutionOptions) (implementExecution, error) {
	options.initialSessionID = ""
	options.start = func(runContext context.Context) (harness.Stream, error) {
		return adapter.Run(runContext, options.request)
	}
	return runImplementRoleFrom(ctx, adapter, options)
}

func runImplementRoleWithResumeFallback(ctx context.Context, adapter harness.Adapter, options implementExecutionOptions) (implementExecution, error) {
	sessionID, hasSession := normalizeSessionID(options.initialSessionID)
	if !hasSession {
		return runImplementRole(ctx, adapter, options)
	}

	options.initialSessionID = sessionID
	options.start = func(runContext context.Context) (harness.Stream, error) {
		stream, resumeErr := adapter.Resume(runContext, sessionID, options.request)
		if resumeErr != nil {
			return nil, &implementResumeError{cause: resumeErr}
		}
		return stream, nil
	}
	result, err := runImplementRoleFrom(ctx, adapter, options)
	if err == nil {
		return result, nil
	}
	if errors.Is(err, harness.ErrWorkspaceTrustRequired) {
		return result, err
	}

	var resumeErr *implementResumeError
	if !errors.As(err, &resumeErr) {
		return result, err
	}
	return runImplementResumeFallback(ctx, adapter, options, result, resumeErr)
}

func runImplementResumeFallback(
	ctx context.Context,
	adapter harness.Adapter,
	options implementExecutionOptions,
	previous implementExecution,
	resumeErr *implementResumeError,
) (implementExecution, error) {
	if options.freshRecoveryRequest != nil {
		request, err := options.freshRecoveryRequest(ctx)
		if err != nil {
			return previous, err
		}
		options.request = request
		printRecoveryFreshSession(options.output, options.fallbackIteration, fmt.Sprintf("resume failed: %v", resumeErr.cause))
	}
	fresh, freshErr := runImplementRole(ctx, adapter, options)
	if freshErr != nil {
		return appendImplementExecutions(previous, fresh), freshErr
	}
	fresh.freshSession = options.freshRecoveryRequest != nil
	return fresh, nil
}

// runImplementRoleResumeOnly continues the reported session and fails rather
// than start a fresh one, because the turn depends on that session's context.
func runImplementRoleResumeOnly(ctx context.Context, adapter harness.Adapter, options implementExecutionOptions) (implementExecution, error) {
	sessionID, hasSession := normalizeSessionID(options.initialSessionID)
	if !hasSession {
		return implementExecution{}, errors.New("resume implementer session: the previous implementer turn reported no session")
	}
	options.initialSessionID = sessionID
	options.start = func(runContext context.Context) (harness.Stream, error) {
		return adapter.Resume(runContext, sessionID, options.request)
	}
	return runImplementRoleFrom(ctx, adapter, options)
}

type implementResumeError struct {
	cause error
}

func (e *implementResumeError) Error() string {
	return fmt.Sprintf("resume implementer session: %v", e.cause)
}

func (e *implementResumeError) Unwrap() error { return e.cause }

func runImplementRoleFrom(
	ctx context.Context,
	adapter harness.Adapter,
	options implementExecutionOptions,
) (implementExecution, error) {
	visibleOutput := options.output
	if options.mode != RawHarnessOutput {
		visibleOutput = newLiveHarnessOutput(options.output, options.mode, implementRole, options.span)
	}
	result, err := captureConversation(ctx, adapter, options.start, conversationOptions{
		request:    options.request,
		output:     visibleOutput,
		mode:       options.mode,
		questions:  options.questions,
		role:       implementRole,
		sessionID:  options.initialSessionID,
		childSpans: options.childSpans,
	}, nil)
	if err != nil {
		execution := implementExecution{harnessTranscript: result}
		if errors.Is(err, harness.ErrSessionStalled) {
			recovered, recoveryErr := recoverStalledImplementer(ctx, adapter, options, execution, err, visibleOutput)
			if recoveryErr != nil && options.initialSessionID != "" && options.freshRecoveryRequest != nil {
				return recovered, &implementResumeError{cause: recoveryErr}
			}
			return recovered, recoveryErr
		}
		implementErr := fmt.Errorf("run implement harness: %w", err)
		if options.initialSessionID != "" {
			return execution, &implementResumeError{cause: implementErr}
		}
		return execution, implementErr
	}
	return implementExecution{harnessTranscript: result}, nil
}

func recoverStalledImplementer(
	ctx context.Context,
	adapter harness.Adapter,
	options implementExecutionOptions,
	first implementExecution,
	stallErr error,
	output io.Writer,
) (implementExecution, error) {
	var stalled *harness.SessionStalledError
	if !errors.As(stallErr, &stalled) {
		return first, fmt.Errorf("run implement harness: %w", stallErr)
	}
	sessionID := stalled.SessionID
	if sessionID == "" {
		sessionID = options.initialSessionID
	}
	if sessionID == "" {
		sessionID = lastUsableSessionID(first.SessionIDs)
	}
	if sessionID == "" {
		return first, fmt.Errorf("run implement harness: stalled session has no session id: %w", stallErr)
	}

	request := options.request
	request.Prompt = "The implementer session stopped making progress. "
	if stalled.Limit != "" {
		request.Prompt = fmt.Sprintf("The implementer session hit its %s. ", stalled.Limit)
	}
	request.Prompt += "Continue the requested implementation from the existing session. End your turn normally when the work is complete."
	request.Prompt = appendImplementerReports(request.Prompt, stalled.Reports)
	recoveryChild, err := startStalledSessionRecoveryChild(options.childSpans)
	if err != nil {
		return first, err
	}
	recovery, err := captureConversation(ctx, adapter, func(runContext context.Context) (harness.Stream, error) {
		return adapter.Resume(runContext, sessionID, request)
	}, conversationOptions{
		request:    request,
		output:     output,
		mode:       options.mode,
		questions:  options.questions,
		role:       implementRole,
		sessionID:  sessionID,
		childSpans: options.childSpans,
	}, nil)
	recoverySpanErr := finishStalledSessionRecoveryChild(ctx, recoveryChild, err)
	err = errors.Join(err, recoverySpanErr)
	resumed := implementExecution{harnessTranscript: recovery}
	combined := appendImplementExecutions(first, resumed)
	if err != nil {
		return combined, fmt.Errorf("resume stalled implementer session: %w", err)
	}
	return combined, nil
}

func appendImplementerReports(prompt string, reports []harness.SubagentReport) string {
	return formatSubagentReports(
		prompt,
		reports,
		subagentReportWording{
			paths:  "Read the finished subagent reports at these paths before continuing:",
			inline: "Use these reports when continuing the implementation.",
		},
	)
}

func recordFailedImplementTurn(recorder RunRecorder, iteration int, execution implementExecution, failure error) error {
	if err := recorder.RecordImplementTurn(iteration, execution.Feed, execution.Transcript); err != nil {
		return err
	}
	if err := recorder.RecordFailure(iteration, implementRole, failure.Error()); err != nil {
		return err
	}
	return recorder.RecordSessions(iteration, implementRole, execution.SessionIDs)
}

func appendImplementExecutions(first, next implementExecution) implementExecution {
	joined := joinConversations(first.harnessTranscript, next.harnessTranscript)
	return implementExecution{harnessTranscript: joined}
}
