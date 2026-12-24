package orchestration

import (
	"context"
	"fmt"

	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/verdict"
)

// implementGateCycle owns the branch-point script and Gate state for one Run.
// Only branch-point script state and the active Gate runner/count belong here.
type implementGateCycle struct {
	script       branchGateScript
	resolved     bool
	runner       GateRunner
	attemptCount int
}

// implementGateCycleInputs carries the implementer dependencies and Gate-specific
// iteration state needed to run one Gate cycle.
type implementGateCycleInputs struct {
	implementImplementerTurn
	worktreeArtifactRoot   string
	verbose                bool
	raw                    bool
	recoverySessionPending *bool
}

func (cycle *implementGateCycle) resolve(ctx context.Context, params implementGateCycleInputs) error {
	if cycle.resolved {
		return nil
	}
	script, err := extractBranchGateScript(ctx, params.git, params.recorder, params.branchPoint)
	if err != nil {
		return err
	}
	cycle.script = script
	cycle.resolved = true
	return nil
}

func (cycle *implementGateCycle) runRecoveryGateOrImplementCycle(
	ctx context.Context,
	params implementGateCycleInputs,
	turn implementGateCycleParams,
) (implementGateCycleResult, error) {
	if !isRecoveryActivity(params.recovery, turn.iteration, runrecord.Gating) {
		return cycle.runImplementerGateCycle(ctx, params, turn)
	}
	if err := cycle.resolve(ctx, params); err != nil {
		return implementGateCycleResult{}, err
	}
	if !cycle.script.loaded {
		return implementGateCycleResult{previousSession: turn.previousSession}, nil
	}
	attempt := params.recovery.GateAttempt + 1
	feedback, path, green, err := cycle.recordAttempt(ctx, params, turn.iteration, attempt)
	if err != nil {
		return implementGateCycleResult{}, err
	}
	turn.previousGateAttempts = params.recovery.GateAttempt
	turn.previousGateAttemptResult = &implementGateTurnResult{
		previousSession: turn.previousSession, gateResultPath: path, gateFeedback: feedback,
		gatePresent: true, green: green,
		gateVerification: publicationGateVerification{ran: true, feedback: feedback},
	}
	return cycle.runImplementerGateCycle(ctx, params, turn)
}

type implementGateCycleParams struct {
	iteration                 int
	findings                  []verdict.Finding
	previousSession           string
	previousReviewerSession   string
	rolloverSeedPath          string
	mode                      HarnessOutputMode
	previousGateAttempts      int
	previousGateAttemptResult *implementGateTurnResult
}

type implementGateCycleResult struct {
	previousSession      string
	gateResultPath       string
	gateVerification     publicationGateVerification
	implementerFeedPaths []string
	exhausted            bool
}

type implementGateTurnResult struct {
	previousSession     string
	gateResultPath      string
	gateVerification    publicationGateVerification
	implementerFeedPath string
	gateFeedback        gateAttemptFeedback
	gatePresent         bool
	green               bool
}

func (cycle *implementGateCycle) runImplementerGateCycle(
	ctx context.Context,
	params implementGateCycleInputs,
	iterationCycle implementGateCycleParams,
) (implementGateCycleResult, error) {
	result := implementGateCycleResult{previousSession: iterationCycle.previousSession}
	cycle.attemptCount = iterationCycle.previousGateAttempts
	var previousGateAttemptFeedback *gateAttemptFeedback
	firstGateResult := iterationCycle.previousGateAttemptResult
	recoverySessionTurn := params.recoverySessionPending != nil && *params.recoverySessionPending
	for {
		turnResult := implementGateTurnResult{}
		if firstGateResult != nil {
			turnResult = *firstGateResult
			firstGateResult = nil
		} else {
			var err error
			if recoverySessionTurn {
				*params.recoverySessionPending = false
			}
			turnResult, err = cycle.runImplementerGateTurn(ctx, params, implementGateTurnInput{
				cycle: iterationCycle, previousSession: result.previousSession,
				previousFeedback: previousGateAttemptFeedback, attemptNumber: cycle.attemptCount + 1,
				recoverySessionTurn: recoverySessionTurn,
			})
			if err != nil {
				return implementGateCycleResult{}, err
			}
			recoverySessionTurn = false
		}
		result.previousSession = turnResult.previousSession
		result.gateResultPath = turnResult.gateResultPath
		result.gateVerification = turnResult.gateVerification
		if turnResult.implementerFeedPath != "" {
			result.implementerFeedPaths = append(result.implementerFeedPaths, turnResult.implementerFeedPath)
		}
		if !turnResult.gatePresent || turnResult.green {
			return result, nil
		}
		cycle.attemptCount++
		if cycle.attemptLimitReached(params, iterationCycle.iteration) {
			result.exhausted = true
			return result, nil
		}
		previousGateAttemptFeedback = &turnResult.gateFeedback
	}
}

func (cycle *implementGateCycle) attemptLimitReached(params implementGateCycleInputs, iteration int) bool {
	if cycle.attemptCount < params.projectConfig.Loop.MaxGateAttempts {
		return false
	}
	params.runState.setExhaustionReason(fmt.Sprintf("Gate attempt limit (%d) in iteration %d", cycle.attemptCount, iteration))
	return true
}

type implementGateTurnInput struct {
	cycle               implementGateCycleParams
	previousSession     string
	previousFeedback    *gateAttemptFeedback
	attemptNumber       int
	recoverySessionTurn bool
}

func (cycle *implementGateCycle) runImplementerGateTurn(
	ctx context.Context,
	params implementGateCycleInputs,
	input implementGateTurnInput,
) (implementGateTurnResult, error) {
	iteration := input.cycle.iteration
	turnFindings := input.cycle.findings
	previousGateAttemptFeedback := input.previousFeedback
	if previousGateAttemptFeedback != nil {
		turnFindings = nil
	}
	usageTurn := (input.attemptNumber - 1) * (maxImplementContinuationTurns + 1)
	implementResult, err := params.run(ctx, implementTurnParams{
		iteration: iteration, findings: turnFindings, previousSession: input.previousSession,
		evidenceDirectory:   params.recorder.EvidenceDirectory(iteration),
		rolloverSeedPath:    input.cycle.rolloverSeedPath,
		gateAttemptFeedback: previousGateAttemptFeedback, mode: input.cycle.mode,
		recoverySessionTurn: input.recoverySessionTurn,
		usageStartedAt:      spanNow(params.clock),
		usageTurn:           usageTurn,
	})
	if err != nil {
		return implementGateTurnResult{}, err
	}
	implementResult, err = cycle.continueIncompleteImplementerTurns(ctx, params, input.cycle, input.attemptNumber, implementResult)
	if err != nil {
		return implementGateTurnResult{}, err
	}
	if err := cycle.resolve(ctx, params); err != nil {
		return implementGateTurnResult{}, err
	}
	result := implementGateTurnResult{previousSession: lastUsableSessionID(implementResult.SessionIDs)}
	if iteration > 1 {
		result.implementerFeedPath, err = recordImplementReviewFeedAt(params.recorder, params.worktreeArtifactRoot, iteration, input.attemptNumber, implementResult.Feed)
		if err != nil {
			return implementGateTurnResult{}, err
		}
	}
	if !cycle.script.loaded {
		result.gateResultPath, err = params.recorder.RecordNoGate(iteration)
		if err != nil {
			return implementGateTurnResult{}, fmt.Errorf("record missing branch-point Gate: %w", err)
		}
		return result, nil
	}
	result.gateFeedback, result.gateResultPath, result.green, err = cycle.recordAttempt(ctx, params, iteration, input.attemptNumber)
	if err != nil {
		return implementGateTurnResult{}, err
	}
	result.gatePresent = true
	result.gateVerification = publicationGateVerification{
		ran: true, feedback: result.gateFeedback,
	}
	return result, nil
}

func (cycle *implementGateCycle) continueIncompleteImplementerTurns(
	ctx context.Context,
	params implementGateCycleInputs,
	iterationCycle implementGateCycleParams,
	gateAttempt int,
	implementResult implementExecution,
) (implementExecution, error) {
	iteration := iterationCycle.iteration
	continuationTurns := 0
	continuationNumber := (gateAttempt - 1) * maxImplementContinuationTurns
	var err error
	for remainingWork, shouldContinue := shouldContinueImplementerTurn(implementResult, continuationTurns); shouldContinue; remainingWork, shouldContinue = shouldContinueImplementerTurn(implementResult, continuationTurns) {
		sessionID := lastUsableSessionID(implementResult.SessionIDs)
		if sessionID == "" {
			break
		}
		continuationTurns++
		continuationNumber++
		usageTurn := (gateAttempt-1)*(maxImplementContinuationTurns+1) + continuationTurns
		implementResult, err = params.run(ctx, implementTurnParams{
			iteration: iteration, previousSession: sessionID, continuationRemaining: remainingWork,
			continuationNumber: continuationNumber, evidenceDirectory: params.recorder.EvidenceDirectory(iteration),
			usageTurn: usageTurn,
			mode:      iterationCycle.mode,
		})
		if err != nil {
			return implementExecution{}, err
		}
		if err := params.recorder.RecordImplementContinuationTurn(iteration, continuationNumber, implementResult.Feed, implementResult.Transcript); err != nil {
			return implementExecution{}, fmt.Errorf("record implementer continuation turn: %w", err)
		}
	}
	return implementResult, nil
}

func (cycle *implementGateCycle) recordAttempt(
	ctx context.Context,
	params implementGateCycleInputs,
	iteration, attemptNumber int,
) (gateAttemptFeedback, string, bool, error) {
	scriptPath := gateScriptPath(cycle.script)
	runner := cycle.runner
	if runner == nil {
		runner = CommandGateRunner{}
	}
	label := fmt.Sprintf("%d/%d — running Gates (attempt %d)", iteration, params.projectConfig.Loop.MaxIterations, attemptNumber)
	span, err := startActivitySpanWithAttempt(
		params.runState, params.output, harnessOutputMode(params.verbose, params.raw), params.clock,
		iteration, runrecord.Gating, label, params.transcript, attemptNumber,
	)
	if err != nil {
		return gateAttemptFeedback{}, "", false, err
	}
	result := runner.Run(ctx, scriptPath, params.workRoot, params.branchPoint)
	summary := parseGateSummary(result.Output)
	green := gateAttemptIsGreen(result, summary)
	paths, err := params.recorder.RecordGateAttempt(iteration, runrecord.GateAttempt{
		Number: attemptNumber, ExitStatus: result.ExitStatus,
		PerGateResultsAvailable: summary.valid, Results: summary.results,
		Green: green, Output: result.Output,
	})
	if err != nil {
		err = fmt.Errorf("record Gate attempt: %w", err)
		return gateAttemptFeedback{}, "", false, span.finish(ctx, err)
	}
	if err := ctx.Err(); err != nil {
		return gateAttemptFeedback{}, paths.Result, green, span.finish(ctx, err)
	}
	feedback := gateAttemptFeedback{
		resultsAvailable: summary.valid, results: summary.results,
		outputPath: paths.Output, exitStatus: result.ExitStatus,
	}
	outcome := activitySpanRed
	if green {
		outcome = activitySpanGreen
	}
	return feedback, paths.Result, green, span.finishWithOutcome(ctx, nil, outcome)
}
