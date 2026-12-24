package orchestration

import (
	"context"
	"fmt"
	"time"

	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/harness"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/tracker"
	"github.com/igorrochap/syl/internal/ui"
	"github.com/igorrochap/syl/internal/usage"
)

type implementerSessionPolicy int

const (
	resumeImplementerSessionWithFallback implementerSessionPolicy = iota
	resumeImplementerSessionOnly
	resumeEntrySessionWithFallback
	runEntrySessionFresh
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
	request, policy, err := turn.entryRequest(ctx, options)
	if err != nil {
		return implementExecution{}, err
	}
	label := fmt.Sprintf("%d/%d — %s", options.iteration, turn.projectConfig.Loop.MaxIterations, turn.activityLabel(options))
	var freshRequest func(context.Context) (harness.Request, error)
	if policy == resumeEntrySessionWithFallback {
		freshRequest = func(ctx context.Context) (harness.Request, error) {
			return turn.recoveryFreshSessionRequest(ctx, options, request)
		}
	}
	execution, err := turn.runActivity(ctx, implementerActivityTurn{
		iteration: options.iteration, label: label, mode: options.mode, request: request,
		sessionID: options.previousSession, sessionPolicy: policy,
		freshEntryRequest: freshRequest, usageStartedAt: options.usageStartedAt,
		usageTurn: options.usageTurn, activity: runrecord.Implementing,
	})
	if err != nil {
		failure := recordFailedImplementExecution(turn.recorder, options.iteration, execution, err)
		return implementExecution{}, reportRoleFailure(ctx, failure, execution.FailureTail, turn.implementer, execution.SessionIDs, turn.recorder)
	}
	turn.reportEntrySession(policy, execution, options)
	if err := turn.recordSuccessful(ctx, options.iteration, execution); err != nil {
		return implementExecution{}, err
	}
	return execution, nil
}

type implementerActivityTurn struct {
	iteration         int
	label             string
	mode              HarnessOutputMode
	request           harness.Request
	sessionID         string
	sessionPolicy     implementerSessionPolicy
	freshEntryRequest func(context.Context) (harness.Request, error)
	usageStartedAt    time.Time
	usageTurn         int
	activity          runrecord.Activity
	finishSpan        func(context.Context, *activitySpan, error) error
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
	if options.sessionPolicy == resumeEntrySessionWithFallback {
		executionOptions.freshEntryRequest = options.freshEntryRequest
		executionOptions.fallbackIteration = options.iteration
	}
	var execution implementExecution
	var err error
	switch options.sessionPolicy {
	case runEntrySessionFresh:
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
	return recoveryImplementerPrompt(prompt, options, turn.shared.entry)
}

func (turn implementImplementerTurn) entryRequest(ctx context.Context, options implementTurnParams) (harness.Request, implementerSessionPolicy, error) {
	request := turn.request(turn.prompt(options))
	if options.entrySessionTurn {
		return turn.recoveryEntryRequest(ctx, options, request)
	}
	if options.continuationNumber > 0 || options.gateAttemptFeedback != nil {
		return request, resumeImplementerSessionOnly, nil
	}
	return request, resumeImplementerSessionWithFallback, nil
}

func (turn implementImplementerTurn) request(prompt string) harness.Request {
	return harness.Request{
		Completion: harness.CompletionTurnEnd, Model: turn.projectConfig.Roles.Implement.Model,
		Effort: turn.projectConfig.Roles.Implement.Effort, Prompt: prompt,
		MCP: turn.projectConfig.Roles.Implement.MCP, SandboxMode: turn.projectConfig.Roles.Implement.SandboxMode,
	}
}

func (turn implementImplementerTurn) rolloverAnnotation(options implementTurnParams) string {
	if options.gateAttemptFeedback != nil || turn.shared.entry.state.active || options.iteration <= 1 ||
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
