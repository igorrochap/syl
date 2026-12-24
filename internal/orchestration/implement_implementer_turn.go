package orchestration

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/harness"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/tracker"
	"github.com/igorrochap/syl/internal/ui"
	"github.com/igorrochap/syl/internal/usage"
	"github.com/igorrochap/syl/internal/verdict"
)

// implementImplementerTurn owns the dependencies and artifacts for one implementer turn.
type implementImplementerTurn struct {
	claudeConfigDir   string
	git               GitRunner
	workRoot          string
	implementer       harness.Adapter
	projectConfig     config.Config
	ticket            tracker.Ticket
	branchPoint       string
	recorder          RunRecorder
	questions         *QuestionHandler
	runState          *runStateTracker
	shared            *implementLoopShared
	transcript        *ui.CompactTranscript
	additionalContext string
	clock             ui.Clock
	verbose           bool
	raw               bool
}

func (turn implementImplementerTurn) run(ctx context.Context, options implementTurnParams) (implementExecution, error) {
	request, policy, err := turn.recoveryRequest(ctx, options)
	if err != nil {
		return implementExecution{}, err
	}
	label := fmt.Sprintf("%d/%d — %s", options.iteration, turn.projectConfig.Loop.MaxIterations, turn.activityLabel(options))
	var freshRequest func(context.Context) (harness.Request, error)
	if policy == resumeRecoverySessionWithFallback {
		freshRequest = func(ctx context.Context) (harness.Request, error) {
			return turn.freshSessionRequest(ctx, options, request)
		}
	}
	execution, err := turn.runActivity(ctx, implementerActivityTurn{
		iteration: options.iteration, label: label, mode: options.mode, request: request,
		sessionID: options.previousSession, sessionPolicy: policy,
		freshRecoveryRequest: freshRequest, usageStartedAt: options.usageStartedAt,
		usageTurn: options.usageTurn, activity: runrecord.Implementing,
	})
	if err != nil {
		failure := recordFailedImplementExecution(turn.recorder, options.iteration, execution, err)
		return implementExecution{}, reportRoleFailure(ctx, failure, execution.FailureTail, turn.implementer, execution.SessionIDs, turn.recorder)
	}
	if policy == resumeRecoverySessionWithFallback && !execution.freshSession {
		printRecoveryResumedSession(turn.shared.output, options.iteration, options.previousSession)
	}
	if err := turn.recordSuccessful(ctx, options.iteration, execution); err != nil {
		return implementExecution{}, err
	}
	return execution, nil
}

type implementerActivityTurn struct {
	iteration            int
	label                string
	mode                 HarnessOutputMode
	request              harness.Request
	sessionID            string
	sessionPolicy        implementerSessionPolicy
	freshRecoveryRequest func(context.Context) (harness.Request, error)
	usageStartedAt       time.Time
	usageTurn            int
	activity             runrecord.Activity
	finishSpan           func(context.Context, *activitySpan, error) error
}

func (turn implementImplementerTurn) runActivity(ctx context.Context, options implementerActivityTurn) (implementExecution, error) {
	if options.mode != RawHarnessOutput {
		if err := writeRoleSection(turn.shared.output, "Implementer", turn.transcript); err != nil {
			return implementExecution{}, err
		}
	}
	span, err := startActivitySpan(turn.runState, turn.shared.output, options.mode, turn.clock, options.iteration, options.activity, options.label, turn.transcript)
	if err != nil {
		return implementExecution{}, err
	}
	execution, err := turn.runRoleInSpan(ctx, options, span)
	var spanErr error
	if options.finishSpan != nil {
		spanErr = options.finishSpan(ctx, span, err)
	} else {
		spanErr = span.finish(ctx, err)
	}
	usageStartedAt := options.usageStartedAt
	if usageStartedAt.IsZero() {
		usageStartedAt = span.start.StartedAt
	}
	turn.recordUsage(options.iteration, options.usageTurn, execution, usageStartedAt, spanNow(turn.clock))
	return execution, spanErr
}

func (turn implementImplementerTurn) runRoleInSpan(ctx context.Context, options implementerActivityTurn, span *activitySpan) (implementExecution, error) {
	turn.questions.setActivitySpan(span)
	defer turn.questions.setActivitySpan(nil)
	executionOptions := implementExecutionOptions{
		request: options.request, initialSessionID: options.sessionID, output: turn.shared.output,
		mode: options.mode, questions: turn.questions, span: span.view, childSpans: span,
	}
	if options.sessionPolicy == resumeRecoverySessionWithFallback {
		executionOptions.freshRecoveryRequest = options.freshRecoveryRequest
		executionOptions.fallbackIteration = options.iteration
	}
	var execution implementExecution
	var err error
	switch options.sessionPolicy {
	case resumeFreshRecoverySession:
		execution, err = runImplementRole(ctx, turn.implementer, executionOptions)
	case resumeImplementerSessionOnly:
		execution, err = runImplementRoleResumeOnly(ctx, turn.implementer, executionOptions)
	default:
		execution, err = runImplementRoleWithResumeFallback(ctx, turn.implementer, executionOptions)
	}
	return execution, err
}

func (turn implementImplementerTurn) handoff(ctx context.Context, handoff iterationHandoff, handoffPath string) (bool, error) {
	written := false
	execution, err := turn.runActivity(ctx, implementerActivityTurn{
		iteration: handoff.iteration,
		label:     fmt.Sprintf("%d/%d — writing handoff", handoff.iteration, turn.projectConfig.Loop.MaxIterations),
		mode:      handoff.mode, request: turn.request(composeHandoffTurnPrompt(handoffPath)),
		sessionID: handoff.sessionID, sessionPolicy: resumeImplementerSessionOnly,
		usageTurn: handoff.usageTurn, activity: runrecord.HandingOff,
		finishSpan: func(ctx context.Context, span *activitySpan, operationErr error) error {
			if operationErr == nil {
				written, operationErr = handoffExists(handoffPath)
			}
			return finishHandoffSpan(ctx, span, operationErr, written)
		},
	})
	if err != nil {
		return false, err
	}
	if err := turn.recorder.RecordSessions(handoff.iteration, implementRole, execution.SessionIDs); err != nil {
		return false, fmt.Errorf("record implement sessions: %w", err)
	}
	return written, nil
}

func (turn implementImplementerTurn) activityLabel(options implementTurnParams) string {
	label := "implementing"
	switch {
	case options.continuationNumber > 0:
		label = fmt.Sprintf("continuing implementation (%d)", options.continuationNumber)
	case options.gateAttemptFeedback != nil:
		label = "addressing Gate failure"
	case options.iteration > 1:
		label = fmt.Sprintf("revising %d finding(s)", len(options.findings))
	}
	if annotation := turn.rolloverAnnotation(options); annotation != "" {
		label += " · " + annotation
	}
	return label
}

func (turn implementImplementerTurn) prompt(options implementTurnParams) string {
	promptOptions := implementPromptOptions{
		evidenceDirectory: options.evidenceDirectory,
		rolloverSeedPath:  options.rolloverSeedPath, additionalContext: turn.additionalContext,
	}
	if options.continuationNumber > 0 {
		return composeContinuationPrompt(turn.ticket, options.continuationRemaining, options.evidenceDirectory, turn.additionalContext)
	}
	if options.gateAttemptFeedback != nil {
		return composeGateAttemptPrompt(turn.ticket, promptOptions, formatGateAttemptFeedback(*options.gateAttemptFeedback))
	}
	prompt := composeImplementPrompt(turn.ticket, options.findings, options.iteration, promptOptions)
	if turn.shared.recovery != nil && turn.shared.recovery.Iteration == options.iteration {
		prompt = "The previous implementer turn was interrupted. Inspect the working tree and finish the work in progress.\n\n" + prompt
		if turn.shared.recovery.QuestionAnswer != "" && turn.shared.recovery.QuestionRole == implementRole {
			prompt += "\n\nAnswer to your pending question: " + turn.shared.recovery.QuestionAnswer
		}
	}
	return prompt
}

func (turn implementImplementerTurn) request(prompt string) harness.Request {
	return harness.Request{
		Completion: harness.CompletionTurnEnd, Model: turn.projectConfig.Roles.Implement.Model,
		Effort: turn.projectConfig.Roles.Implement.Effort, Prompt: prompt,
		MCP: turn.projectConfig.Roles.Implement.MCP, SandboxMode: turn.projectConfig.Roles.Implement.SandboxMode,
	}
}

func (turn implementImplementerTurn) recoveryRequest(ctx context.Context, options implementTurnParams) (harness.Request, implementerSessionPolicy, error) {
	request := turn.request(turn.prompt(options))
	if options.continuationNumber > 0 || (options.gateAttemptFeedback != nil && !options.recoverySessionTurn) {
		return request, resumeImplementerSessionOnly, nil
	}
	if !options.recoverySessionTurn {
		return request, resumeImplementerSessionWithFallback, nil
	}
	reason := turn.freshSessionReason(options)
	if reason == "" {
		return request, resumeRecoverySessionWithFallback, nil
	}
	freshRequest, err := turn.freshSessionRequest(ctx, options, request)
	if err != nil {
		return harness.Request{}, resumeFreshRecoverySession, err
	}
	printRecoveryFreshSession(turn.shared.output, options.iteration, reason)
	return freshRequest, resumeFreshRecoverySession, nil
}

func (turn implementImplementerTurn) freshSessionReason(options implementTurnParams) string {
	if _, hasSession := normalizeSessionID(options.previousSession); !hasSession {
		return "the Predecessor has no recorded implementer session ID"
	}
	previousHarness := turn.shared.recovery.ImplementHarness
	if previousHarness == "" || previousHarness == string(turn.projectConfig.Roles.Implement.Harness) {
		return ""
	}
	return fmt.Sprintf("the configured implementer Harness is %q, but the Predecessor session belongs to %q", turn.projectConfig.Roles.Implement.Harness, previousHarness)
}

func (turn implementImplementerTurn) freshSessionRequest(ctx context.Context, options implementTurnParams, request harness.Request) (harness.Request, error) {
	diff, err := computeReviewDiffWithEmpty(ctx, turn.git, turn.branchPoint, true)
	if err != nil {
		return harness.Request{}, fmt.Errorf("prepare fresh Recovery session diff: %w", err)
	}
	var seed strings.Builder
	if options.iteration > 1 && options.gateAttemptFeedback == nil {
		fmt.Fprintf(&seed, "\n\nRecovery ticket context (supplemental):\nTicket: #%d\nTitle: %s\n\n%s", turn.ticket.Number, turn.ticket.Title, turn.ticket.Body)
	}
	if options.gateAttemptFeedback != nil || options.iteration == 1 {
		fmt.Fprintf(&seed, "\n\nCarried-over findings:\nBlocking findings:\n%s\n\nNits:\n%s",
			formatFindings(turn.shared.recovery.Findings, verdict.Blocking), formatFindings(turn.shared.recovery.Findings, verdict.Nit))
	}
	fmt.Fprintf(&seed, "\n\nCurrent Work root diff:\n```diff\n%s\n```", diff)
	request.Prompt += seed.String()
	return request, nil
}

func (turn implementImplementerTurn) rolloverAnnotation(options implementTurnParams) string {
	if options.gateAttemptFeedback != nil || turn.shared.recovery != nil || options.iteration <= 1 ||
		turn.projectConfig.Loop.RolloverMode() != config.RolloverIterationBoundary {
		return ""
	}
	if options.rolloverSeedPath != "" {
		return "fresh session, seeded from handoff"
	}
	if options.previousSession != "" {
		return "resumed session"
	}
	return ""
}

func (turn implementImplementerTurn) recordUsage(iteration, usageTurn int, execution implementExecution, startedAt, endedAt time.Time) {
	recordRoleUsage(turn.recorder, turn.usageEntry(iteration, usageTurn, execution, startedAt, endedAt))
}

func (turn implementImplementerTurn) usageEntry(iteration, usageTurn int, execution implementExecution, startedAt, endedAt time.Time) usage.Entry {
	return usage.CollectInvocation(usage.Invocation{
		Iteration: iteration, Turn: usageTurn, Role: implementRole,
		Harness: string(turn.projectConfig.Roles.Implement.Harness), Model: turn.projectConfig.Roles.Implement.Model,
		SessionIDs: execution.SessionIDs, StartedAt: startedAt, EndedAt: endedAt,
	}, turn.workRoot, "", turn.claudeConfigDir)
}

func (turn implementImplementerTurn) recordSuccessful(ctx context.Context, iteration int, execution implementExecution) error {
	if err := turn.recorder.RecordImplementTurn(iteration, execution.Feed, execution.Transcript); err != nil {
		return err
	}
	if err := turn.recorder.RecordSessions(iteration, implementRole, execution.SessionIDs); err != nil {
		return fmt.Errorf("record implement sessions: %w", err)
	}
	return ensureHeadUnchanged(ctx, turn.git, turn.branchPoint)
}
