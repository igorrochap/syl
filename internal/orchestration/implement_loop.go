package orchestration

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/ui"
	"github.com/igorrochap/syl/internal/verdict"
)

type implementLoop struct {
	entry                      *implementEntryPosition
	shared                     *implementLoopShared
	projectConfig              config.Config
	runState                   *runStateTracker
	recorder                   RunRecorder
	transcript                 *ui.CompactTranscript
	verbose                    bool
	raw                        bool
	implementerTurn            implementImplementerTurn
	reviewerTurn               implementReviewerTurn
	gateCycle                  implementGateCycle
	worktreeArtifactRoot       string
	previousImplementerSession string
	previousReviewerSession    string
	findings                   []verdict.Finding
	rolloverSeedPath           string
	gateVerification           publicationGateVerification
}

type implementLoopShared struct {
	output io.Writer
	entry  *implementEntryPosition
}

func newImplementLoop(options ImplementOptions, run implementRunState, position implementEntryPosition) *implementLoop {
	entry := &position
	shared := &implementLoopShared{output: ensureLineTrackingWriter(options.Output), entry: entry}
	implementer := implementImplementerTurn{
		claudeConfigDir: options.ClaudeConfigDir, git: run.setup.git, workRoot: options.WorkRoot,
		implementer: options.Implementer, projectConfig: options.ProjectConfig, ticket: options.Ticket,
		branchPoint: run.setup.branchPoint, recorder: run.recorder, questions: run.questions,
		runState: run.runState, shared: shared, transcript: options.CompactTranscript,
		additionalContext: options.Context, clock: options.Clock,
		verbose: options.Verbose, raw: options.Raw,
	}
	reviewer := implementReviewerTurn{
		claudeConfigDir: options.ClaudeConfigDir, git: run.setup.git, workRoot: options.WorkRoot,
		reviewer: options.Reviewer, projectConfig: options.ProjectConfig, ticket: options.Ticket,
		branchPoint: run.setup.branchPoint, worktreeArtifactRoot: run.setup.worktreePath,
		recorder: run.recorder, questions: run.questions, runState: run.runState,
		shared: shared, transcript: options.CompactTranscript, reviewContext: options.ReviewContext,
		clock: options.Clock, allowEmptyDiff: options.PublishOnApprove,
	}
	return &implementLoop{
		shared: shared, projectConfig: options.ProjectConfig, runState: run.runState,
		recorder: run.recorder, transcript: options.CompactTranscript,
		verbose: options.Verbose, raw: options.Raw,
		implementerTurn: implementer, reviewerTurn: reviewer,
		worktreeArtifactRoot: run.setup.worktreePath,
		gateCycle: implementGateCycle{
			runner:              options.GateRunner,
			entrySessionPending: entry.startsInterruptedTurn(),
			entry:               entry,
		},
		entry: entry,
	}
}

type implementTurnParams struct {
	iteration             int
	findings              []verdict.Finding
	previousSession       string
	continuationRemaining string
	continuationNumber    int
	usageTurn             int
	// entrySessionTurn marks the first implementer turn carried from the Predecessor.
	entrySessionTurn    bool
	evidenceDirectory   string
	rolloverSeedPath    string
	gateAttemptFeedback *gateAttemptFeedback
	mode                HarnessOutputMode
	usageStartedAt      time.Time
}

const maxImplementContinuationTurns = 2

func (loop *implementLoop) run(ctx context.Context) (int, verdict.Verdict, []verdict.Finding, publicationGateVerification, error) {
	loop.findings = loop.entry.state.findings
	loop.previousReviewerSession = loop.entry.state.reviewerSession
	var final verdict.Verdict
	startIteration, iterations := loop.entry.iteration, loop.entry.iteration-1
	loop.previousImplementerSession = loop.entry.implementerSession()
	for iteration := startIteration; iteration <= loop.projectConfig.Loop.MaxIterations; iteration++ {
		iterations = iteration
		mode := harnessOutputMode(loop.verbose, loop.raw)
		cycle := implementGateCycleParams{
			iteration: iteration, previousSession: loop.previousImplementerSession, mode: mode,
		}
		iterationResult, err := loop.runIteration(ctx, cycle)
		if err != nil {
			return 0, verdict.Verdict{}, nil, publicationGateVerification{}, err
		}
		final = iterationResult.review.Verdict
		if iterationResult.exhausted {
			return iterations, verdict.Verdict{}, nil, loop.gateVerification, nil
		}
		if iterationResult.approved {
			break
		}
	}
	return iterations, final, nitFindings(final), loop.gateVerification, nil
}

type implementIterationResult struct {
	review    ReviewExecution
	approved  bool
	exhausted bool
}

func (loop *implementLoop) runIteration(ctx context.Context, cycle implementGateCycleParams) (implementIterationResult, error) {
	gateCycle, err := loop.runGateCycle(ctx, cycle)
	if err != nil || gateCycle.exhausted {
		return implementIterationResult{exhausted: gateCycle.exhausted}, err
	}
	reviewResult, err := loop.reviewIteration(ctx, cycle, gateCycle)
	if err != nil {
		return implementIterationResult{}, err
	}
	approved, err := loop.decideAndRollOver(ctx, cycle, reviewResult)
	if err != nil {
		return implementIterationResult{}, err
	}
	return implementIterationResult{review: reviewResult, approved: approved}, nil
}

func (loop *implementLoop) runGateCycle(ctx context.Context, cycle implementGateCycleParams) (implementGateCycleResult, error) {
	answer, err := answerEntryQuestion(ctx, loop.implementerTurn, cycle.iteration)
	if err != nil {
		return implementGateCycleResult{}, err
	}
	loop.entry.state.questionAnswer = answer
	gateCycle := implementGateCycleResult{previousSession: cycle.previousSession}
	if !loop.entry.isEntryIteration(cycle.iteration) || !loop.entry.startsWithReview() {
		gateInputs := implementGateCycleInputs{
			implementImplementerTurn: loop.implementerTurn, worktreeArtifactRoot: loop.worktreeArtifactRoot,
			findings: loop.findings, rolloverSeedPath: loop.rolloverSeedPath,
		}
		gateCycle, err = loop.gateCycle.runEntryGateOrImplementCycle(ctx, gateInputs, cycle)
	}
	loop.previousImplementerSession = gateCycle.previousSession
	loop.gateVerification = gateCycle.gateVerification
	return gateCycle, err
}

func (loop *implementLoop) reviewIteration(ctx context.Context, cycle implementGateCycleParams, gateCycle implementGateCycleResult) (ReviewExecution, error) {
	reviewResult, err := loop.reviewerTurn.run(ctx, implementReviewerTurnOptions{
		iteration: cycle.iteration, findings: loop.findings,
		previousReviewerSession: loop.entry.reviewerSession(cycle.iteration, loop.previousReviewerSession),
		gateResultPath:          gateCycle.gateResultPath, implementerFeedPaths: gateCycle.implementerFeedPaths,
		mode: cycle.mode,
	})
	if err != nil {
		return ReviewExecution{}, err
	}
	renderer := ui.NewWithCompactTranscript(loop.shared.output, ui.DetectCaps(loop.shared.output), loop.transcript)
	if err := renderer.ReviewVerdict(ui.ReviewVerdict{
		Status: string(reviewResult.Verdict.Status), Summary: reviewResult.Verdict.Summary,
		Findings: toUIFindings(reviewResult.Verdict.Findings),
	}); err != nil {
		return ReviewExecution{}, fmt.Errorf("write review verdict: %w", err)
	}
	return reviewResult, nil
}

func (loop *implementLoop) decideAndRollOver(ctx context.Context, cycle implementGateCycleParams, reviewResult ReviewExecution) (bool, error) {
	approved := processApproval(loop.projectConfig, loop.runState, cycle.iteration, reviewResult.Verdict)
	if approved {
		return true, nil
	}
	loop.findings = reviewResult.Verdict.Findings
	loop.previousReviewerSession = lastUsableSessionID(reviewResult.SessionIDs)
	if !rollsOverAtBoundary(loop.projectConfig, cycle.iteration) {
		return false, nil
	}
	var err error
	loop.previousImplementerSession, loop.rolloverSeedPath, err = loop.rollOverImplementer(ctx, iterationHandoff{
		iteration: cycle.iteration, sessionID: loop.previousImplementerSession,
		usageTurn: loop.projectConfig.Loop.MaxGateAttempts * (maxImplementContinuationTurns + 1), mode: cycle.mode,
	})
	return false, err
}
