package orchestration

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/igorrochap/syl/internal/harness"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/verdict"
)

type implementEntryPosition struct {
	iteration int
	activity  runrecord.Activity
	state     implementEntryState
}

func (position *implementEntryPosition) isEntryIteration(iteration int) bool {
	return position != nil && position.state.hasEntryActivity && iteration == position.iteration
}

func (position *implementEntryPosition) reviewerSession(iteration int, fallback string) string {
	if position.isEntryIteration(iteration) && position.activity == runrecord.Reviewing {
		return ""
	}
	return fallback
}

func answerEntryQuestion(ctx context.Context, turn implementImplementerTurn, iteration int) (string, error) {
	entry := turn.shared.entry
	if !entry.isEntryIteration(iteration) || entry.state.question == "" {
		return "", nil
	}
	answer, err := turn.questions.handle(
		ctx, questionRole(entry.state.questionRole), entry.state.question,
		questionPresentationFor(harnessOutputMode(turn.verbose, turn.raw)),
	)
	if err != nil {
		return "", err
	}
	return answer, nil
}

func (position *implementEntryPosition) startsWithReview() bool {
	return position.activity == runrecord.Reviewing ||
		(position.state.question != "" && position.state.questionRole == reviewRole)
}

func (position *implementEntryPosition) startsInterruptedTurn() bool {
	return position.state.hasEntryActivity && position.activity != runrecord.Preparing
}

func recoveryImplementerPrompt(prompt string, options implementTurnParams, entry *implementEntryPosition) string {
	if !options.entrySessionTurn || !entry.isEntryIteration(options.iteration) {
		return prompt
	}
	interruption := "The previous implementer turn was interrupted. Inspect the working tree and finish the work in progress."
	if entry.state.interruptedHandoff {
		interruption = "The previous handoff turn was interrupted and is being treated as a failed handoff. Use the findings below to continue the implementation."
	}
	prompt = interruption + "\n\n" + prompt
	if entry.state.questionAnswer != "" && entry.state.questionRole == implementRole {
		prompt += "\n\nAnswer to your pending question: " + entry.state.questionAnswer
	}
	return prompt
}

func recoveryReviewPendingAnswer(prompt string, iteration int, entry *implementEntryPosition) string {
	if entry.isEntryIteration(iteration) && entry.state.questionAnswer != "" && entry.state.questionRole == reviewRole {
		return prompt + "\n\nAnswer to your pending question: " + entry.state.questionAnswer
	}
	return prompt
}

func (position *implementEntryPosition) implementerSession() string {
	if !position.state.hasEntryActivity {
		return ""
	}
	return position.state.implementSession
}

func (turn implementImplementerTurn) reportEntrySession(policy implementerSessionPolicy, execution implementExecution, options implementTurnParams) {
	if policy == resumeEntrySessionWithFallback && !execution.freshSession {
		printRecoveryResumedSession(turn.shared.output, options.iteration, options.previousSession)
	}
}

func (turn implementImplementerTurn) recoveryEntryRequest(ctx context.Context, options implementTurnParams, request harness.Request) (harness.Request, implementerSessionPolicy, error) {
	reason := turn.freshSessionReason(options)
	if reason == "" {
		return request, resumeEntrySessionWithFallback, nil
	}
	freshRequest, err := turn.recoveryFreshSessionRequest(ctx, options, request)
	if err != nil {
		return harness.Request{}, runEntrySessionFresh, err
	}
	printRecoveryFreshSession(turn.shared.output, options.iteration, reason)
	return freshRequest, runEntrySessionFresh, nil
}

func (turn implementImplementerTurn) freshSessionReason(options implementTurnParams) string {
	return recoveryFreshSessionReason(options.previousSession, turn.shared.entry.state.implementHarness, string(turn.projectConfig.Roles.Implement.Harness))
}

func recoveryFreshSessionReason(previousSession, previousHarness, configuredHarness string) string {
	if _, hasSession := normalizeSessionID(previousSession); !hasSession {
		return "the Predecessor has no recorded implementer session ID"
	}
	if previousHarness == "" || previousHarness == configuredHarness {
		return ""
	}
	return fmt.Sprintf("the configured implementer Harness is %q, but the Predecessor session belongs to %q", configuredHarness, previousHarness)
}

func (turn implementImplementerTurn) recoveryFreshSessionRequest(ctx context.Context, options implementTurnParams, request harness.Request) (harness.Request, error) {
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
			formatFindings(turn.shared.entry.state.findings, verdict.Blocking), formatFindings(turn.shared.entry.state.findings, verdict.Nit))
	}
	fmt.Fprintf(&seed, "\n\nCurrent Work root diff:\n```diff\n%s\n```", diff)
	request.Prompt += seed.String()
	return request, nil
}

func (cycle *implementGateCycle) runEntryGateOrImplementCycle(
	ctx context.Context,
	params implementGateCycleInputs,
	turn implementGateCycleParams,
) (implementGateCycleResult, error) {
	if !cycle.entry.isEntryIteration(turn.iteration) || cycle.entry.activity != runrecord.Gating {
		return cycle.runImplementerGateCycle(ctx, params, turn)
	}
	if err := cycle.resolve(ctx, params); err != nil {
		return implementGateCycleResult{}, err
	}
	if !cycle.script.loaded {
		return implementGateCycleResult{previousSession: turn.previousSession}, nil
	}
	attempt := cycle.entry.state.gateAttempt + 1
	feedback, path, green, err := cycle.recordAttempt(ctx, params, turn.iteration, attempt)
	if err != nil {
		return implementGateCycleResult{}, err
	}
	turn.previousGateAttempts = cycle.entry.state.gateAttempt
	turn.previousGateAttemptResult = &implementGateTurnResult{
		previousSession: turn.previousSession, gateResultPath: path, gateFeedback: feedback,
		gatePresent: true, green: green,
		gateVerification: publicationGateVerification{ran: true, feedback: feedback},
	}
	return cycle.runImplementerGateCycle(ctx, params, turn)
}

type implementEntryState struct {
	active             bool
	hasEntryActivity   bool
	gateAttempt        int
	question           string
	questionRole       string
	questionAnswer     string
	implementSession   string
	reviewerSession    string
	implementHarness   string
	interruptedHandoff bool
	findings           []verdict.Finding
}

func recoveryEntryPosition(options *RecoveryOptions) implementEntryPosition {
	position := implementEntryPosition{iteration: 1, activity: runrecord.Implementing}
	if options == nil {
		return position
	}
	if options.Iteration > 0 {
		position.iteration = options.Iteration
		position.activity = options.Activity
	}
	position.state = implementEntryState{
		active: true, hasEntryActivity: options.Iteration > 0, gateAttempt: options.GateAttempt, question: options.Question,
		questionRole: options.QuestionRole, questionAnswer: options.QuestionAnswer,
		implementSession: options.ImplementSession, reviewerSession: options.ReviewerSession,
		implementHarness: options.ImplementHarness, findings: options.Findings,
		interruptedHandoff: options.InterruptedHandoff,
	}
	return position
}

func recoveryPredecessor(recovery *RecoveryOptions) string {
	if recovery == nil {
		return ""
	}
	return recovery.Predecessor
}

func printInterruptedHandoffWarning(output io.Writer, recovery *RecoveryOptions, configuredHarness string) {
	if output == nil || recovery == nil || !recovery.InterruptedHandoff {
		return
	}
	if reason := recoveryFreshSessionReason(recovery.ImplementSession, recovery.ImplementHarness, configuredHarness); reason != "" {
		_, _ = fmt.Fprintf(output, "syl: warning: iteration %d handoff was interrupted; iteration %d starts a fresh implementer session because %s\n", recovery.Iteration-1, recovery.Iteration, reason)
		return
	}
	_, _ = fmt.Fprintf(output, "syl: warning: iteration %d handoff was interrupted; iteration %d resumes the same implementer session\n", recovery.Iteration-1, recovery.Iteration)
}

func printRecoveryFreshSession(output io.Writer, iteration int, reason string) {
	if output == nil {
		return
	}
	_, _ = fmt.Fprintf(output, "syl: iteration %d starts a fresh implementer session (%s)\n", iteration, reason)
}

func printRecoveryResumedSession(output io.Writer, iteration int, sessionID string) {
	if output == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	_, _ = fmt.Fprintf(output, "syl: iteration %d resumed implementer session %s\n", iteration, sessionID)
}
