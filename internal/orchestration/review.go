package orchestration

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/harness"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/sylhome"
	"github.com/igorrochap/syl/internal/tracker"
	"github.com/igorrochap/syl/internal/ui"
	"github.com/igorrochap/syl/internal/usage"
	"github.com/igorrochap/syl/internal/verdict"
)

var ErrReviewNeedsRevision = errors.New("review verdict is revise")

type UnparseableVerdictError struct {
	Execution ReviewExecution
	Cause     error
}

func (e *UnparseableVerdictError) Error() string {
	return fmt.Sprintf("reviewer produced no parseable verdict after one re-ask: %v", e.Cause)
}

func (e *UnparseableVerdictError) Unwrap() error { return e.Cause }

type ReviewExecution struct {
	Verdict     verdict.Verdict
	Transcript  string
	Feed        string
	FailureTail string
	SessionIDs  []string
}

type ReviewOptions struct {
	ClaudeConfigDir      string
	OriginRoot           string
	WorkRoot             string
	OpenRun              func(RunSpec) (RunRecorder, error)
	ProjectConfig        config.Config
	ReviewTracker        tracker.Tracker
	Ticket               *tracker.Ticket
	TicketRef            string
	Context              string
	Adapter              harness.Adapter
	Input                io.Reader
	Output               io.Writer
	Raw                  bool
	Verbose              bool
	TranscriptUsage      bool
	Notifier             Notifier
	Git                  GitRunner
	IdentificationBanner func() error
	Clock                ui.Clock
	CompactTranscript    *ui.CompactTranscript
}

type reviewPreparation struct {
	branchPoint    string
	diffPath       string
	protectedPaths []string
	recorder       RunRecorder
	runState       *runStateTracker
}

type standaloneReviewRun struct {
	review    ReviewExecution
	startedAt time.Time
	endedAt   time.Time
}

// RunReview runs one standalone reviewer Role against the current changes.
func RunReview(ctx context.Context, options ReviewOptions) (returnErr error) {
	if err := validateReviewOptions(options); err != nil {
		return err
	}
	options.Output = ensureLineTrackingWriter(options.Output)
	preparation, err := runReviewPreparation(ctx, options)
	if err != nil {
		if preparation.runState != nil {
			preparation.runState.finishForError(ctx, err)
		}
		return err
	}
	defer func() {
		if returnErr != nil {
			preparation.runState.finishForError(ctx, returnErr)
		}
	}()
	if options.IdentificationBanner != nil {
		if err := options.IdentificationBanner(); err != nil {
			return err
		}
	}
	run, err := runStandaloneReview(ctx, options, preparation)
	if err != nil {
		return handleStandaloneReviewError(ctx, options, preparation, run, err)
	}
	return completeStandaloneReview(ctx, options, preparation, run)
}

func validateReviewOptions(options ReviewOptions) error {
	if err := validateReviewTrackerCompatibility(options.ProjectConfig); err != nil {
		return err
	}
	if options.Raw && options.Verbose {
		return errors.New("review: --raw and --verbose are mutually exclusive")
	}
	if options.Adapter == nil {
		return fmt.Errorf("review harness %q is not configured", options.ProjectConfig.Roles.Review.Harness)
	}
	return nil
}

func validateReviewTrackerCompatibility(projectConfig config.Config) error {
	issues := projectConfig.Tracker.Issues
	reviews := projectConfig.Tracker.Reviews
	if reviews.IsRemote() && reviews != issues {
		return fmt.Errorf("remote Review log Tracker %q must match Issues Tracker %q because review issue references are resolved by the Issues Tracker", reviews, issues)
	}
	return nil
}

func runReviewPreparation(
	ctx context.Context,
	options ReviewOptions,
) (reviewPreparation, error) {
	return prepareReviewWithOpener(ctx, options, options.OpenRun)
}

func completeStandaloneReview(ctx context.Context, options ReviewOptions, preparation reviewPreparation, run standaloneReviewRun) error {
	recordStandaloneReviewUsage(
		options,
		preparation.recorder,
		run.review,
		run.startedAt,
		run.endedAt,
	)
	if artifactErr := recordStandaloneReviewArtifacts(preparation.recorder, run.review); artifactErr != nil {
		return fmt.Errorf("review: save review run artifacts: %w", artifactErr)
	}
	if err := recordStandaloneReviewVerdict(ctx, options, preparation, run.review.Verdict); err != nil {
		return err
	}
	reviewVerdict := run.review.Verdict
	if !options.Raw {
		renderer := ui.NewWithCompactTranscript(options.Output, ui.DetectCaps(options.Output), options.CompactTranscript)
		if err := renderer.ReviewVerdict(ui.ReviewVerdict{
			Status: string(reviewVerdict.Status), Summary: reviewVerdict.Summary, Findings: toUIFindings(reviewVerdict.Findings),
		}); err != nil {
			return fmt.Errorf("write verdict: %w", err)
		}
	}
	if reviewVerdict.Status == verdict.Revise {
		preparation.runState.finish(runrecord.Exhausted)
		return ErrReviewNeedsRevision
	}
	preparation.runState.finish(runrecord.Approved)
	return nil
}

func recordStandaloneReviewVerdict(ctx context.Context, options ReviewOptions, preparation reviewPreparation, reviewVerdict verdict.Verdict) error {
	if options.ProjectConfig.Tracker.Reviews.IsRemote() {
		if options.Ticket == nil {
			return errors.New("remote review logging requires an issue reference (N or #N)")
		}
		if options.ReviewTracker == nil {
			return errors.New("remote review logging requires a Review log Tracker")
		}
		if err := options.ReviewTracker.AddComment(ctx, options.Ticket.Number, formatRemoteReviewComment(reviewVerdict)); err != nil {
			return fmt.Errorf("post review to remote issue #%d: %w", options.Ticket.Number, err)
		}
	} else {
		if _, err := writeLocalReviewLog(options.OriginRoot, options.TicketRef, preparation.branchPoint, time.Now().UTC(), reviewVerdict); err != nil {
			return err
		}
	}
	return nil
}

func handleStandaloneReviewError(ctx context.Context, options ReviewOptions, preparation reviewPreparation, run standaloneReviewRun, err error) error {
	execution := run.review
	var unparseable *UnparseableVerdictError
	if errors.As(err, &unparseable) {
		execution = unparseable.Execution
	}
	recordStandaloneReviewUsage(
		options,
		preparation.recorder,
		execution,
		run.startedAt,
		run.endedAt,
	)
	if artifactErr := recordFailedReviewTurn(preparation.recorder, 0, execution, err); artifactErr != nil {
		err = fmt.Errorf("%w; save review run artifacts: %v", err, artifactErr)
	}
	if errors.As(err, &unparseable) {
		err = reviewTranscriptSavedError(err, recorderArtifactDir(preparation.recorder))
	}
	return reportRoleFailure(ctx, err, execution.FailureTail, options.Adapter, execution.SessionIDs, preparation.recorder)
}

func runStandaloneReview(ctx context.Context, options ReviewOptions, preparation reviewPreparation) (standaloneReviewRun, error) {
	prompt := composeReviewPrompt(options.TicketRef, options.Ticket, preparation.branchPoint, reviewPromptContext{
		diffPath: preparation.diffPath, evidence: noIterationReviewEvidence(), additionalContext: options.Context,
	})
	prompt = appendProtectedPaths(prompt, preparation.protectedPaths)
	notifier := options.Notifier
	if !options.ProjectConfig.Notifications.Enabled {
		notifier = nil
	}
	notifier = withNotificationContext(notifier, options.OriginRoot, options.Git)
	questions := NewQuestionHandler(options.Input, options.Output, options.TicketRef, notifier, preparation.runState)
	questions.setAnswerRunDirectory(questionAnswerDirectory(preparation.recorder))
	preparation.runState.setIteration(1)
	mode := harnessOutputMode(options.Verbose, options.Raw)
	if mode != RawHarnessOutput {
		if err := writeRoleSection(options.Output, "Reviewer", options.CompactTranscript); err != nil {
			return standaloneReviewRun{}, fmt.Errorf("write review role: %w", err)
		}
	}
	span, err := startActivitySpan(
		preparation.runState, options.Output, mode, options.Clock, 0, runrecord.Reviewing, "reviewing", options.CompactTranscript,
	)
	if err != nil {
		return standaloneReviewRun{}, err
	}
	questions.setActivitySpan(span)
	defer questions.setActivitySpan(nil)
	startedAt := span.start.StartedAt
	review, err := runReviewExecutionWithActivitySpan(ctx, options.Adapter, reviewExecutionOptions{
		request: harness.Request{
			Completion: harness.CompletionReviewVerdict,
			Model:      options.ProjectConfig.Roles.Review.Model, Effort: options.ProjectConfig.Roles.Review.Effort,
			Prompt: prompt, MCP: options.ProjectConfig.Roles.Review.MCP,
			SandboxMode: options.ProjectConfig.Roles.Review.SandboxMode,
		},
		output: options.Output, mode: mode, questions: questions, span: span.view, childSpans: span,
	})
	endErr := span.finish(ctx, err)
	endedAt := spanNow(options.Clock)
	run := standaloneReviewRun{review: review, startedAt: startedAt, endedAt: endedAt}
	if endErr != nil {
		return run, endErr
	}
	run.review.Verdict = verifyVerdictLocations(options.WorkRoot, run.review.Verdict)
	return run, nil
}

type reviewUsageParams struct {
	claudeConfigDir string
	recorder        RunRecorder
	iteration       int
	role            config.RoleConfig
	execution       ReviewExecution
	workRoot        string
	startedAt       time.Time
	endedAt         time.Time
	transcript      bool
}

func recordStandaloneReviewUsage(
	options ReviewOptions,
	recorder RunRecorder,
	execution ReviewExecution,
	startedAt time.Time,
	endedAt time.Time,
) {
	recordReviewUsage(reviewUsageParams{
		recorder:        recorder,
		iteration:       0,
		role:            options.ProjectConfig.Roles.Review,
		execution:       execution,
		workRoot:        options.WorkRoot,
		startedAt:       startedAt,
		endedAt:         endedAt,
		transcript:      options.TranscriptUsage,
		claudeConfigDir: options.ClaudeConfigDir,
	})
}

func recordReviewUsage(params reviewUsageParams) {
	invocation := usage.Invocation{
		Iteration:  params.iteration,
		Role:       "review",
		Harness:    string(params.role.Harness),
		Model:      params.role.Model,
		SessionIDs: params.execution.SessionIDs,
		StartedAt:  params.startedAt,
		EndedAt:    params.endedAt,
	}
	if params.transcript {
		recordRoleUsage(
			params.recorder,
			usage.CollectTranscriptInvocation(invocation, params.workRoot, "", params.claudeConfigDir),
		)
		return
	}
	recordRoleUsage(params.recorder, usage.CollectInvocation(invocation, params.workRoot, "", params.claudeConfigDir))
}

func prepareReview(ctx context.Context, originRoot, ticketRef string, git GitRunner) (reviewPreparation, error) {
	return prepareReviewWithOpener(ctx, ReviewOptions{
		OriginRoot: originRoot,
		WorkRoot:   originRoot,
		OpenRun:    NewDiskRunOpener(originRoot, sylhome.Dir{}, nil),
		TicketRef:  ticketRef,
		Git:        git,
	}, NewDiskRunOpener(originRoot, sylhome.Dir{}, nil))
}

func prepareReviewWithOpener(
	ctx context.Context,
	options ReviewOptions,
	opener func(RunSpec) (RunRecorder, error),
) (reviewPreparation, error) {
	if options.Git == nil {
		return reviewPreparation{}, errors.New("review: git runner is not configured")
	}
	if opener == nil {
		return reviewPreparation{}, errors.New("review: Run opener is not configured")
	}
	branchPoint, err := options.Git.Run(ctx, "rev-parse", "HEAD")
	if err != nil {
		return reviewPreparation{}, fmt.Errorf("review: record branch point: %w", err)
	}
	branchPoint = strings.TrimSpace(branchPoint)
	if branchPoint == "" {
		return reviewPreparation{}, errors.New("review: record branch point: git returned an empty ref")
	}
	diff, err := computeReviewDiff(ctx, options.Git, branchPoint)
	if err != nil {
		return reviewPreparation{}, fmt.Errorf("review: %w", err)
	}
	recorder, err := opener(RunSpec{
		Kind:            runrecord.Review,
		TicketRef:       options.TicketRef,
		MaxIterations:   1,
		BranchPoint:     branchPoint,
		WorkRoot:        options.WorkRoot,
		ReviewerHarness: string(options.ProjectConfig.Roles.Review.Harness),
		ReviewContext:   options.Context,
	})
	if err != nil {
		return reviewPreparation{}, err
	}
	if recorder == nil {
		return reviewPreparation{}, errors.New("review: Run opener returned a nil recorder")
	}
	runState := newRunStateTracker(recorder, newRunState(RunSpec{
		Kind:          runrecord.Review,
		TicketRef:     options.TicketRef,
		MaxIterations: 1,
	}))
	diffPath, err := recorder.RecordReviewDiff(0, diff)
	if err != nil {
		return reviewPreparation{branchPoint: branchPoint, recorder: recorder, runState: runState}, fmt.Errorf("review: %w", err)
	}
	return reviewPreparation{branchPoint: branchPoint, diffPath: diffPath, protectedPaths: protectedPathsInDiff(diff, options.ProjectConfig.Gate.ProtectedPaths), recorder: recorder, runState: runState}, nil
}

func recordStandaloneReviewArtifacts(recorder RunRecorder, review ReviewExecution) error {
	if err := recorder.RecordReviewOutput(0, review); err != nil {
		return err
	}
	if err := recorder.RecordVerdict(0, review.Verdict); err != nil {
		return err
	}
	return recorder.RecordSessions(0, "review", review.SessionIDs)
}

func formatVerdict(reviewVerdict verdict.Verdict) string {
	return runrecord.FormatVerdict(reviewVerdict)
}

func formatRemoteReviewComment(reviewVerdict verdict.Verdict) string {
	return fmt.Sprintf("## Review verdict\n\n```text\n%s```\n", formatVerdict(reviewVerdict))
}

func writeLocalReviewLog(originRoot, ticketRef, branchPoint string, timestamp time.Time, reviewVerdict verdict.Verdict) (string, error) {
	projectName := filepath.Base(filepath.Clean(originRoot))
	if projectName == "." || projectName == string(filepath.Separator) || projectName == "" {
		projectName = "project"
	}
	reviewsDir := filepath.Join(originRoot, ".scratch", projectName, "reviews")
	if err := os.MkdirAll(reviewsDir, 0o755); err != nil {
		return "", fmt.Errorf("create local review log directory: %w", err)
	}
	filename := timestamp.Format("20060102T150405.000000000Z") + "-working-tree.md"
	path := filepath.Join(reviewsDir, filename)
	ticketLine := ""
	title := "working tree"
	if ticketRef != "" {
		ticketLine = fmt.Sprintf("Ticket: %s\n", ticketRef)
		title = ticketRef
	}
	contents := fmt.Sprintf("# Review: %s\n\n%sReviewed ref: %s\nTimestamp: %s\n\n## Verdict\n\n%s", title, ticketLine, branchPoint, timestamp.Format(time.RFC3339Nano), formatVerdict(reviewVerdict))
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		return "", fmt.Errorf("write local review log: %w", err)
	}
	return path, nil
}
