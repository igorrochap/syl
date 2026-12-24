package orchestration

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"time"

	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/harness"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/tracker"
	"github.com/igorrochap/syl/internal/ui"
	"github.com/igorrochap/syl/internal/verdict"
)

type implementReviewerTurn struct {
	claudeConfigDir      string
	git                  GitRunner
	workRoot             string
	reviewer             harness.Adapter
	projectConfig        config.Config
	ticket               tracker.Ticket
	branchPoint          string
	worktreeArtifactRoot string
	recorder             RunRecorder
	questions            *QuestionHandler
	runState             *runStateTracker
	shared               *implementLoopShared
	transcript           *ui.CompactTranscript
	reviewContext        string
	clock                ui.Clock
	allowEmptyDiff       bool
}

type implementReviewerTurnOptions struct {
	iteration               int
	findings                []verdict.Finding
	previousReviewerSession string
	gateResultPath          string
	implementerFeedPaths    []string
	mode                    HarnessOutputMode
}

func (turn implementReviewerTurn) run(ctx context.Context, options implementReviewerTurnOptions) (ReviewExecution, error) {
	diffPath, protectedPaths, err := turn.prepareDiff(ctx, options.iteration)
	if err != nil {
		return ReviewExecution{}, err
	}
	if options.mode != RawHarnessOutput {
		if err := writeRoleSection(turn.shared.output, "Reviewer", turn.transcript); err != nil {
			return ReviewExecution{}, err
		}
	}
	promptContext := reviewPromptContext{
		diffPath: diffPath, evidence: inspectReviewEvidence(turn.recorder.EvidenceDirectory(options.iteration)),
		findings: options.findings, additionalContext: turn.reviewContext,
		implementerFeedPaths: options.implementerFeedPaths,
	}
	reviewOptions := turn.executionOptions(options, promptContext, protectedPaths)
	label := fmt.Sprintf("%d/%d — reviewing", options.iteration, turn.projectConfig.Loop.MaxIterations)
	span, err := startActivitySpan(
		turn.runState, turn.shared.output, options.mode, turn.clock,
		options.iteration, runrecord.Reviewing, label, turn.transcript,
	)
	if err != nil {
		return ReviewExecution{}, err
	}
	turn.questions.setActivitySpan(span)
	defer turn.questions.setActivitySpan(nil)
	reviewOptions.span = span.view
	reviewOptions.childSpans = span
	startedAt := span.start.StartedAt
	review, err := runReviewExecutionWithResumeFallback(ctx, turn.reviewer, reviewOptions)
	err = span.finish(ctx, err)
	endedAt := spanNow(turn.clock)
	if err != nil {
		return ReviewExecution{}, turn.recordFailure(ctx, options.iteration, review, startedAt, endedAt, err)
	}
	review.Verdict = verifyVerdictLocations(turn.workRoot, review.Verdict)
	turn.recordUsage(options.iteration, review, startedAt, endedAt)
	if err := turn.recorder.RecordReviewOutput(options.iteration, review); err != nil {
		return ReviewExecution{}, err
	}
	if err := turn.recorder.RecordVerdict(options.iteration, review.Verdict); err != nil {
		return ReviewExecution{}, err
	}
	if err := ensureHeadUnchanged(ctx, turn.git, turn.branchPoint); err != nil {
		return ReviewExecution{}, err
	}
	return recordReviewSessions(turn.recorder, options.iteration, review)
}

func (turn implementReviewerTurn) prepareDiff(ctx context.Context, iteration int) (string, []string, error) {
	diff, err := computeReviewDiffWithEmpty(ctx, turn.git, turn.branchPoint, turn.allowEmptyDiff)
	if err != nil {
		return "", nil, err
	}
	diffPath, err := turn.recorder.RecordReviewDiff(iteration, diff)
	if err != nil {
		return "", nil, err
	}
	paths := protectedPathsInDiff(diff, turn.projectConfig.Gate.ProtectedPaths)
	if turn.worktreeArtifactRoot == "" {
		return diffPath, paths, nil
	}
	diffPath, err = recordWorktreeReviewDiff(turn.worktreeArtifactRoot, filepath.Dir(diffPath), iteration, diff)
	return diffPath, paths, err
}

func (turn implementReviewerTurn) executionOptions(
	options implementReviewerTurnOptions,
	promptContext reviewPromptContext,
	protectedPaths []string,
) reviewResumeOptions {
	reviewPrompt := composeReviewPrompt(
		"#"+strconv.Itoa(turn.ticket.Number), &turn.ticket, turn.branchPoint, promptContext,
	)
	if options.iteration > 1 {
		carryoverContext := promptContext
		carryoverContext.additionalContext = ""
		reviewPrompt += "\n\n" + composeReviewCarryoverPrompt(carryoverContext)
	}
	reviewPrompt = appendProtectedPaths(reviewPrompt, protectedPaths)
	reviewPrompt = appendGateResultPath(reviewPrompt, options.gateResultPath)
	reviewOptions := reviewResumeOptions{
		sessionID: options.previousReviewerSession,
		request: harness.Request{
			Completion: harness.CompletionReviewVerdict,
			Model:      turn.projectConfig.Roles.Review.Model, Effort: turn.projectConfig.Roles.Review.Effort,
			Prompt: reviewPrompt, MCP: turn.projectConfig.Roles.Review.MCP,
			SandboxMode: turn.projectConfig.Roles.Review.SandboxMode,
		},
		output: turn.shared.output, mode: options.mode, questions: turn.questions,
	}
	if reviewOptions.sessionID == "" {
		return reviewOptions
	}
	resumePrompt := composeResumedReviewCarryoverPrompt(promptContext)
	if turn.shared.recovery != nil && turn.shared.recovery.QuestionAnswer != "" && turn.shared.recovery.QuestionRole == reviewRole {
		resumePrompt += "\n\nAnswer to your pending question: " + turn.shared.recovery.QuestionAnswer
	}
	resumePrompt = appendProtectedPaths(resumePrompt, protectedPaths)
	reviewOptions.resumePrompt = appendGateResultPath(resumePrompt, options.gateResultPath)
	return reviewOptions
}

func (turn implementReviewerTurn) recordUsage(iteration int, review ReviewExecution, startedAt, endedAt time.Time) {
	recordReviewUsage(reviewUsageParams{
		claudeConfigDir: turn.claudeConfigDir, recorder: turn.recorder, iteration: iteration,
		role: turn.projectConfig.Roles.Review, execution: review, workRoot: turn.workRoot,
		startedAt: startedAt, endedAt: endedAt,
	})
}

func (turn implementReviewerTurn) recordFailure(
	ctx context.Context,
	iteration int,
	execution ReviewExecution,
	startedAt, endedAt time.Time,
	failure error,
) error {
	var unparseable *UnparseableVerdictError
	if errors.As(failure, &unparseable) {
		execution = unparseable.Execution
	}
	turn.recordUsage(iteration, execution, startedAt, endedAt)
	if err := recordFailedReviewTurn(turn.recorder, iteration, execution, failure); err != nil {
		failure = fmt.Errorf("%w; save partial review artifacts: %v", failure, err)
	}
	if errors.As(failure, &unparseable) {
		failure = reviewTranscriptSavedError(failure, recorderArtifactDir(turn.recorder))
	}
	return reportRoleFailure(ctx, failure, execution.FailureTail, turn.reviewer, execution.SessionIDs, turn.recorder)
}
