package orchestration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/evidence"
	"github.com/igorrochap/syl/internal/harness"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/tracker"
	"github.com/igorrochap/syl/internal/ui"
	"github.com/igorrochap/syl/internal/usage"
	"github.com/igorrochap/syl/internal/verdict"
)

type implementSetup struct {
	git          GitRunner
	branch       string
	branchPoint  string
	baseBranch   string
	worktreePath string
}

type implementSummary struct {
	iterations          int
	final               verdict.Verdict
	nits                []verdict.Finding
	verification        publicationVerification
	evidenceAttachments publicationAttachments
	diffStat            string
	worktreePath        string
	exhaustionReason    string
	nitBudgetOverrides  []runrecord.NitBudgetOverride
	pullRequestURL      string
	publishNotice       string
	attachmentNotice    string
	publication         runrecord.Publication
}

// RecoveryOptions supplies the Predecessor context for one Recovery Run.
type RecoveryOptions struct {
	Predecessor       string
	ImplementHarness  string
	Iteration         int
	Activity          runrecord.Activity
	GateAttempt       int
	Question          string
	QuestionRole      string
	QuestionAnswer    string
	ImplementSession  string
	ReviewerSession   string
	Branch            string
	BranchPoint       string
	Findings          []verdict.Finding
	ApprovedVerdict   verdict.Verdict
	EvidenceDirectory string
	GateVerification  PublicationGateVerification
}

// PublicationGateVerification holds the Predecessor's completed Gate result for PR text.
type PublicationGateVerification struct {
	Ran              bool
	ResultsAvailable bool
	Results          []runrecord.GateResult
}

const (
	implementRole = "implement"
	reviewRole    = "review"
)

type ImplementOptions struct {
	ClaudeConfigDir      string
	OriginRoot           string
	WorkRoot             string
	OpenRun              func(RunSpec) (RunRecorder, error)
	ProjectConfig        config.Config
	IssueTracker         tracker.Tracker
	Ticket               tracker.Ticket
	Implementer          harness.Adapter
	Reviewer             harness.Adapter
	Git                  GitRunner
	OriginGit            GitRunner
	Commitgen            CommitgenRunner
	Notifier             Notifier
	Input                io.Reader
	Output               io.Writer
	ErrorOutput          io.Writer
	Context              string
	ReviewContext        string
	Verbose              bool
	Raw                  bool
	Clock                ui.Clock
	CompactTranscript    *ui.CompactTranscript
	PublishOnApprove     bool
	GateRunner           GateRunner
	ProvisionedWorktree  *Worktree
	Recovery             *RecoveryOptions
	WorktreeSetup        string
	IdentificationBanner func(artifactDir string) error
}

type implementRunState struct {
	setup     implementSetup
	notifier  Notifier
	questions *QuestionHandler
	recorder  RunRecorder
	runState  *runStateTracker
}

func RunImplement(ctx context.Context, options ImplementOptions) (returnErr error) {
	options = publicationRecoveryOptions(options)
	if options.Raw && options.Verbose {
		return errors.New("implement: --raw and --verbose are mutually exclusive")
	}
	originGit := options.OriginGit
	if originGit == nil {
		originGit = options.Git
	}
	loopStarted := false
	if options.ProvisionedWorktree != nil && originGit != nil {
		worktree := *options.ProvisionedWorktree
		defer func() {
			if loopStarted {
				return
			}
			if err := RemoveWorktree(ctx, originGit, worktree); err != nil {
				returnErr = errors.Join(returnErr, fmt.Errorf("remove worktree after setup failure: %w", err))
			}
		}()
	}
	run, err := prepareImplementRunWithWorktree(ctx, options, originGit)
	if err != nil {
		return finishFailedImplementRun(ctx, options, run, err)
	}
	loopStarted = true
	defer func() {
		if returnErr != nil {
			returnErr = finishFailedImplementRun(ctx, options, run, returnErr)
		}
	}()
	return executeImplementRun(ctx, options, run)
}

func publicationRecoveryOptions(options ImplementOptions) ImplementOptions {
	if isPublicationRecovery(options.Recovery) {
		options.PublishOnApprove = true
	}
	return options
}

func finishFailedImplementRun(ctx context.Context, options ImplementOptions, run implementRunState, err error) error {
	if run.runState == nil {
		return err
	}
	run.runState.finishForError(ctx, err)
	shouldReport := run.runState.state.Status == runrecord.Failed || run.runState.state.Status == runrecord.Cancelled
	if !shouldReport {
		return err
	}
	var commandErr error
	if canRecoverRun(options, run) {
		renderer := ui.New(options.Output, ui.DetectCaps(options.Output))
		if writeErr := renderer.RecoverCommand(runrecord.FormatRecoveryCommand(run.runState.state.TicketRef)); writeErr != nil {
			commandErr = fmt.Errorf("write recovery command: %w", writeErr)
		}
	}

	// Cancellation ends the Run, but the read-only check still needs time to run.
	checkContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	status, checkErr := run.setup.git.Run(checkContext, "status", "--porcelain", "--untracked-files=all")
	if checkErr != nil {
		return errors.Join(fmt.Errorf("%w\n\nCould not check the work root for uncommitted changes (%s)", err, options.WorkRoot), commandErr)
	}
	if strings.TrimSpace(status) == "" {
		return errors.Join(err, commandErr)
	}
	return errors.Join(fmt.Errorf("%w\n\n%s", err, formatUncommittedWork(options.WorkRoot, status)), commandErr)
}

func canRecoverRun(options ImplementOptions, run implementRunState) bool {
	runs := runrecord.NewReader(nil)
	record, err := runs.Read(recorderArtifactDir(run.recorder))
	if err != nil {
		return false
	}
	records, err := runs.ReadRecords(options.OriginRoot)
	if err != nil {
		return false
	}
	return runrecord.CanRecoverWithoutForce(records, record, runrecord.ObservedStatus(run.runState.state.Status))
}

const uncommittedWorkPathLimit = 20

func formatUncommittedWork(workRoot, status string) string {
	paths := strings.Split(strings.TrimRight(status, "\n"), "\n")
	listed := len(paths)
	if listed > uncommittedWorkPathLimit {
		listed = uncommittedWorkPathLimit
	}
	var report strings.Builder
	fmt.Fprintf(&report, "Uncommitted changes are kept in the work root: %s\n", workRoot)
	for _, path := range paths[:listed] {
		fmt.Fprintf(&report, "  %s\n", path)
	}
	if remaining := len(paths) - listed; remaining > 0 {
		fmt.Fprintf(&report, "  ... and %d more paths\n", remaining)
	}
	return report.String()
}

func executeImplementRun(ctx context.Context, options ImplementOptions, run implementRunState) error {
	if isPublicationRecovery(options.Recovery) {
		return executePublicationRecovery(ctx, options, run)
	}
	iterations, final, nits, gateVerification, err := runImplementIterations(ctx, implementIterationsParams{
		claudeConfigDir:      options.ClaudeConfigDir,
		git:                  run.setup.git,
		workRoot:             options.WorkRoot,
		implementer:          options.Implementer,
		reviewer:             options.Reviewer,
		projectConfig:        options.ProjectConfig,
		ticket:               options.Ticket,
		branchPoint:          run.setup.branchPoint,
		worktreeArtifactRoot: run.setup.worktreePath,
		recorder:             run.recorder,
		questions:            run.questions,
		runState:             run.runState,
		output:               options.Output,
		transcript:           options.CompactTranscript,
		additionalContext:    options.Context,
		reviewContext:        options.ReviewContext,
		verbose:              options.Verbose,
		raw:                  options.Raw,
		clock:                options.Clock,
		allowEmptyDiff:       options.PublishOnApprove,
		gateRunner:           options.GateRunner,
		recovery:             options.Recovery,
	})
	if err != nil {
		return err
	}
	if run.runState.state.ExhaustionReason == "" && final.Status == verdict.Revise &&
		iterations >= options.ProjectConfig.Loop.MaxIterations {
		run.runState.setExhaustionReason(fmt.Sprintf("iteration limit (%d)", options.ProjectConfig.Loop.MaxIterations))
	}

	summary := implementSummary{
		iterations:         iterations,
		final:              final,
		nits:               nits,
		verification:       publicationVerification{gates: gateVerification},
		worktreePath:       run.setup.worktreePath,
		exhaustionReason:   run.runState.state.ExhaustionReason,
		nitBudgetOverrides: run.runState.state.NitBudgetOverrides,
	}
	return publishAndCompleteImplementRun(ctx, options, run, summary)
}

func executePublicationRecovery(ctx context.Context, options ImplementOptions, run implementRunState) error {
	approvedVerdict := options.Recovery.ApprovedVerdict
	if approvedVerdict.Status != verdict.Approve {
		return errors.New("publication Recovery requires the Predecessor's approve Verdict")
	}
	summary := implementSummary{
		iterations: options.Recovery.Iteration, final: approvedVerdict, nits: nitFindings(approvedVerdict),
		verification: publicationVerification{gates: publicationGateVerification{
			ran: options.Recovery.GateVerification.Ran,
			feedback: gateAttemptFeedback{
				resultsAvailable: options.Recovery.GateVerification.ResultsAvailable,
				results:          options.Recovery.GateVerification.Results,
			},
		}},
		worktreePath: run.setup.worktreePath,
	}
	return publishAndCompleteImplementRun(ctx, options, run, summary)
}

func publishAndCompleteImplementRun(
	ctx context.Context,
	options ImplementOptions,
	run implementRunState,
	summary implementSummary,
) error {
	diffStat, err := run.setup.git.Run(ctx, "diff", "--stat", run.setup.branchPoint)
	if err != nil {
		diffStat = fmt.Sprintf("unavailable: %v", err)
	}
	summary.diffStat = diffStat
	publicationErr := publishApprovedSummary(ctx, options, run.setup, run.recorder, run.runState, &summary)
	if err := completeImplementRun(ctx, options, run, summary); err != nil {
		return err
	}
	return publicationErr
}

func isPublicationRecovery(recovery *RecoveryOptions) bool {
	if recovery == nil {
		return false
	}
	return IsPublicationRecoveryActivity(recovery.Activity)
}

// IsPublicationRecoveryActivity reports whether recovery resumes publication.
func IsPublicationRecoveryActivity(activity runrecord.Activity) bool {
	switch activity {
	case runrecord.Committing, runrecord.Pushing, runrecord.Publishing:
		return true
	default:
		return false
	}
}

// ApprovedPublicationVerdict returns the Predecessor's approval when it requested publication.
func ApprovedPublicationVerdict(record runrecord.Record) (verdict.Verdict, bool) {
	approvedVerdict, ok := record.Verdicts[record.State.Iteration]
	approved := record.Metadata.PublishOnApprove && ok && approvedVerdict.Status == verdict.Approve
	return approvedVerdict, approved
}

// LoadPublicationGateVerification reads the latest Gate result from the Predecessor.
func LoadPublicationGateVerification(record runrecord.Record, iteration int) PublicationGateVerification {
	latestAttempt := LatestGateAttempt(record, iteration)
	if latestAttempt == 0 {
		return PublicationGateVerification{}
	}
	contents, found := publicationGateOutput(record, iteration, latestAttempt)
	if !found {
		return PublicationGateVerification{Ran: true}
	}
	parsed := parseGateSummary(contents)
	return PublicationGateVerification{Ran: true, ResultsAvailable: parsed.valid, Results: parsed.results}
}

// LatestGateAttempt returns the highest recorded Gate attempt for an iteration.
func LatestGateAttempt(record runrecord.Record, iteration int) int {
	latestAttempt := 0
	for _, artifact := range record.Artifacts {
		if artifact.Kind == runrecord.GateAttemptFile && artifact.Iteration == iteration && artifact.Attempt > latestAttempt {
			latestAttempt = artifact.Attempt
		}
	}
	return latestAttempt
}

func publicationGateOutput(record runrecord.Record, iteration, attempt int) (string, bool) {
	for _, artifact := range record.Artifacts {
		if artifact.Kind != runrecord.GateOutput || artifact.Iteration != iteration || artifact.Attempt != attempt {
			continue
		}
		contents, err := os.ReadFile(filepath.Join(record.Directory, artifact.Name))
		if err != nil {
			return "", false
		}
		return string(contents), true
	}
	return "", false
}

func publishApprovedSummary(
	ctx context.Context,
	options ImplementOptions,
	setup implementSetup,
	recorder RunRecorder,
	runState *runStateTracker,
	summary *implementSummary,
) error {
	if !options.PublishOnApprove {
		summary.publication.Status = runrecord.PublicationNotRequested
		return nil
	}
	if summary.final.Status != verdict.Approve || summary.exhaustionReason != "" {
		return nil
	}
	evidenceSummary, evidenceImages, evidenceImageNotices, evidenceRecorded, evidenceErr := evidence.Read(
		publicationEvidenceDirectory(options, recorder, summary.iterations),
	)
	summary.verification.evidence = evidenceSummary
	summary.evidenceAttachments.evidenceImages = evidenceImages
	summary.evidenceAttachments.evidenceImageNotices = evidenceImageNotices
	summary.verification.evidenceRecorded = evidenceRecorded
	if evidenceErr != nil {
		summary.verification.evidenceUnavailable = true
	}

	var notices, attachmentNotices []string
	summary.publication, notices, attachmentNotices = publishApprovedImplement(ctx, options, setup, *summary, runState)
	summary.publishNotice = strings.Join(notices, "\n")
	summary.attachmentNotice = strings.Join(attachmentNotices, "\n")
	if evidenceErr != nil {
		summary.publishNotice = appendPublicationNotice(
			summary.publishNotice,
			"Evidence could not be included in the pull request: "+evidenceErr.Error(),
		)
	}
	switch summary.publication.Status {
	case runrecord.PublicationPublished:
		summary.pullRequestURL = summary.publication.URL
	case runrecord.PublicationSkipped:
		summary.publishNotice = appendPublicationNotice(
			summary.publishNotice,
			"No changes to publish; skipped commit, push, and pull request.",
		)
	case runrecord.PublicationFailed:
		commands := publicationCommands(summary.publication.Step, options, setup, *summary)
		failureNotice := formatPublicationFailure(summary.publication, commands)
		if summary.publishNotice != "" {
			summary.publishNotice += "\n"
		}
		summary.publishNotice += failureNotice
		return errors.New(failureNotice)
	}
	return nil
}

func publicationEvidenceDirectory(options ImplementOptions, recorder RunRecorder, iteration int) string {
	if isPublicationRecovery(options.Recovery) && options.Recovery.EvidenceDirectory != "" {
		return options.Recovery.EvidenceDirectory
	}
	return recorder.EvidenceDirectory(iteration)
}

func appendPublicationNotice(existing, notice string) string {
	if existing == "" {
		return notice
	}
	return existing + "\n" + notice
}

func prepareImplementRun(ctx context.Context, options ImplementOptions, originGit GitRunner) (implementRunState, error) {
	if err := validateImplementOptions(options); err != nil {
		return implementRunState{}, err
	}
	if options.Recovery != nil {
		setup := implementSetup{git: options.Git, branch: options.Recovery.Branch, branchPoint: options.Recovery.BranchPoint}
		if options.Recovery.Activity == runrecord.Preparing {
			return prepareAndInitializeImplementWorktree(ctx, options, setup)
		}
		return initializeImplementRun(options, setup)
	}
	preparationSpan, err := startUnrecordedActivitySpan(
		options.Output, harnessOutputMode(options.Verbose, options.Raw), options.Clock, "preparing worktree", options.CompactTranscript,
	)
	if err != nil {
		return implementRunState{}, err
	}
	setup, err := prepareImplementWithPullRequestBase(
		ctx, options.Git, originGit, options.IssueTracker, options.Ticket, options.PublishOnApprove,
	)
	preparation, preparationErr := preparationSpan.finishUnrecorded(ctx, err)
	if preparationErr != nil {
		return implementRunState{}, preparationErr
	}
	return initializePreparedImplementRun(options, setup, preparation, nil)
}

func initializePreparedImplementRun(
	options ImplementOptions,
	setup implementSetup,
	preparation activitySpanTiming,
	setupOutput []byte,
) (implementRunState, error) {
	run, err := initializeImplementRun(options, setup)
	if err != nil {
		return run, err
	}
	if len(setupOutput) > 0 {
		if err := run.recorder.RecordWorktreeSetupOutput(setupOutput); err != nil {
			return run, fmt.Errorf("record worktree setup output: %w", err)
		}
	}
	if err := recordActivitySpan(run.runState, 0, runrecord.Preparing, "preparing worktree", preparation); err != nil {
		return run, fmt.Errorf("record worktree preparation Activity: %w", err)
	}
	return run, nil
}

func prepareImplementRunWithWorktree(
	ctx context.Context,
	options ImplementOptions,
	originGit GitRunner,
) (implementRunState, error) {
	if options.ProvisionedWorktree == nil {
		return prepareImplementRun(ctx, options, originGit)
	}
	if err := validateImplementOptions(options); err != nil {
		return implementRunState{}, err
	}
	setup, err := prepareProvisionedImplement(ctx, options.Git, options.Ticket, *options.ProvisionedWorktree)
	if err != nil {
		return implementRunState{}, err
	}
	return prepareAndInitializeImplementWorktree(ctx, options, setup)
}

func prepareAndInitializeImplementWorktree(ctx context.Context, options ImplementOptions, setup implementSetup) (implementRunState, error) {
	preparation, setupOutput, err := prepareImplementWorktree(ctx, options)
	if err != nil {
		return implementRunState{}, err
	}
	if err := options.IssueTracker.UpdateStatus(ctx, options.Ticket.Number, "doing"); err != nil {
		return implementRunState{}, fmt.Errorf("mark ticket #%d as doing: %w", options.Ticket.Number, err)
	}
	return initializePreparedImplementRun(options, setup, preparation, setupOutput)
}

func prepareImplementWorktree(ctx context.Context, options ImplementOptions) (activitySpanTiming, []byte, error) {
	mode := harnessOutputMode(options.Verbose, options.Raw)
	span, err := startUnrecordedActivitySpan(options.Output, mode, options.Clock, "preparing worktree", options.CompactTranscript)
	if err != nil {
		return activitySpanTiming{}, nil, err
	}
	var stdoutCapture, stderrCapture bytes.Buffer
	stdoutOutput, stderrOutput := options.Output, options.ErrorOutput
	if stdoutOutput == nil {
		stdoutOutput = io.Discard
	}
	if stderrOutput == nil {
		stderrOutput = io.Discard
	}
	stdout, stderr := io.MultiWriter(stdoutOutput, &stdoutCapture), io.MultiWriter(stderrOutput, &stderrCapture)
	var trackedStdout *lineTrackingWriter
	if span.view != nil {
		trackedStdout = newLineTrackingWriter(activitySpanOutput{output: stdout, view: span.view})
		stdout = trackedStdout
		stderr = activitySpanOutput{output: stderr, view: span.view}
	}
	setupErr := RunWorktreeSetup(ctx, options.WorktreeSetup, options.WorkRoot, stdout, stderr)
	if trackedStdout != nil && !trackedStdout.AtLineStart() {
		_, lineErr := io.WriteString(trackedStdout, "\n")
		setupErr = errors.Join(setupErr, lineErr)
	}
	preparation, finishErr := span.finishUnrecorded(ctx, setupErr)
	return preparation, mergeSetupCommandOutput(stdoutCapture.Bytes(), stderrCapture.Bytes()), finishErr
}

func mergeSetupCommandOutput(stdout, stderr []byte) []byte {
	merged := append([]byte(nil), stdout...)
	if len(stderr) == 0 {
		return merged
	}
	if len(merged) > 0 && merged[len(merged)-1] != '\n' {
		merged = append(merged, '\n')
	}
	merged = append(merged, []byte("[stderr]\n")...)
	return append(merged, stderr...)
}

func validateImplementOptions(options ImplementOptions) error {
	if options.OpenRun == nil {
		return errors.New("implement: Run opener is not configured")
	}
	if options.Git == nil {
		return errors.New("implement: git runner is not configured")
	}
	if options.Implementer == nil {
		return fmt.Errorf("implement harness %q is not configured", options.ProjectConfig.Roles.Implement.Harness)
	}
	if options.Reviewer == nil {
		return fmt.Errorf("review harness %q is not configured", options.ProjectConfig.Roles.Review.Harness)
	}
	if options.PublishOnApprove {
		if err := tracker.RequirePullRequestCreator(options.IssueTracker); err != nil {
			return err
		}
	}
	return nil
}

func initializeImplementRun(options ImplementOptions, setup implementSetup) (implementRunState, error) {
	spec := RunSpec{
		Kind:               runrecord.Implement,
		TicketRef:          "#" + strconv.Itoa(options.Ticket.Number),
		MaxIterations:      options.ProjectConfig.Loop.MaxIterations,
		Branch:             setup.branch,
		BranchPoint:        setup.branchPoint,
		WorkRoot:           options.WorkRoot,
		ImplementerHarness: string(options.ProjectConfig.Roles.Implement.Harness),
		ReviewerHarness:    string(options.ProjectConfig.Roles.Review.Harness),
		ImplementContext:   options.Context,
		ReviewContext:      options.ReviewContext,
		PublishOnApprove:   options.PublishOnApprove,
		Rollover:           string(options.ProjectConfig.Loop.RolloverMode()),
		Predecessor:        recoveryPredecessor(options.Recovery),
	}
	recorder, err := options.OpenRun(spec)
	if err != nil {
		return implementRunState{}, err
	}
	if recorder == nil {
		return implementRunState{}, errors.New("implement: Run opener returned a nil recorder")
	}
	runState := newRunStateTracker(recorder, newRunState(spec))
	notifier := options.Notifier
	if !options.ProjectConfig.Notifications.Enabled {
		notifier = nil
	}
	notifier = withNotificationContext(notifier, options.OriginRoot, setup.git)
	questions := NewQuestionHandler(options.Input, options.Output, "#"+strconv.Itoa(options.Ticket.Number), notifier, runState)
	questions.setAnswerRunDirectory(questionAnswerDirectory(recorder))
	run := implementRunState{setup: setup, notifier: notifier, questions: questions, recorder: recorder, runState: runState}
	if options.IdentificationBanner != nil {
		artifactDir := filepath.Dir(recorder.ImplementHandoffPath(1))
		if err := options.IdentificationBanner(artifactDir); err != nil {
			return run, err
		}
	}
	return run, nil
}

func completeImplementRun(ctx context.Context, options ImplementOptions, run implementRunState, summary implementSummary) error {
	if err := run.recorder.WriteSummary(summary); err != nil {
		return err
	}
	renderer := ui.New(options.Output, ui.DetectCaps(options.Output))
	publicationStatus := ""
	if options.PublishOnApprove {
		publicationStatus = string(summary.publication.Status)
	}
	if err := renderer.RunSummary(ui.RunSummary{
		Iterations: summary.iterations, RecoveryOf: recoveryPredecessor(options.Recovery), FinalVerdict: string(summary.final.Status), Summary: summary.final.Summary,
		NitFindings: toUIFindings(summary.nits), WorktreePath: summary.worktreePath, DiffStat: summary.diffStat,
		PullRequestURL: summary.pullRequestURL, PublishNotice: summary.publishNotice,
		PublicationStatus: publicationStatus, NitBudgetOverrides: nitBudgetOverrideStrings(summary.nitBudgetOverrides),
	}); err != nil {
		return fmt.Errorf("write implement summary: %w", err)
	}
	if err := run.recorder.WriteSessions(); err != nil {
		return err
	}
	if run.notifier != nil {
		outcome := string(summary.final.Status)
		if summary.exhaustionReason != "" {
			outcome = string(runrecord.Exhausted)
		}
		message := fmt.Sprintf("implement #%d finished: %s", options.Ticket.Number, outcome)
		if summary.pullRequestURL != "" {
			message += " — " + summary.pullRequestURL
		}
		_ = run.notifier.Notify(ctx, message)
	}
	if exhausted, err := finishExhaustedImplementRun(options, run, summary); exhausted {
		return err
	}
	run.runState.finish(runrecord.Approved)
	return nil
}

func finishExhaustedImplementRun(options ImplementOptions, run implementRunState, summary implementSummary) (bool, error) {
	reason := summary.exhaustionReason
	if reason == "" && summary.final.Status == verdict.Revise {
		reason = fmt.Sprintf("iteration limit (%d)", options.ProjectConfig.Loop.MaxIterations)
		run.runState.setExhaustionReason(reason)
	}
	if reason == "" {
		return false, nil
	}
	run.runState.finish(runrecord.Exhausted)
	if strings.HasPrefix(reason, "iteration limit") {
		return true, fmt.Errorf("implement loop reached max iterations (%d) with revise verdict", options.ProjectConfig.Loop.MaxIterations)
	}
	return true, fmt.Errorf("implement loop reached %s", reason)
}

func prepareImplement(ctx context.Context, git GitRunner, issueTracker tracker.Tracker, ticket tracker.Ticket) (implementSetup, error) {
	return prepareImplementWithGit(ctx, git, git, issueTracker, ticket)
}

func prepareImplementWithGitConfigured(
	ctx context.Context,
	workGit GitRunner,
	originGit GitRunner,
	issueTracker tracker.Tracker,
	ticket tracker.Ticket,
	captureBase bool,
) (implementSetup, error) {
	status, err := workGit.Run(ctx, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return implementSetup{}, fmt.Errorf("check working tree: %w", err)
	}
	if strings.TrimSpace(status) != "" {
		return implementSetup{}, errors.New("working tree is dirty; commit or stash changes first")
	}

	branchPoint, err := workGit.Run(ctx, "rev-parse", "HEAD")
	if err != nil {
		return implementSetup{}, fmt.Errorf("record branch point: %w", err)
	}
	branchPoint = strings.TrimSpace(branchPoint)
	if branchPoint == "" {
		return implementSetup{}, errors.New("record branch point: git returned an empty ref")
	}
	baseBranch := ""
	if captureBase {
		baseBranch = currentBranch(ctx, workGit)
	}
	branch := resolveBranchName(ticket)
	if _, err := originGit.Run(ctx, "switch", "-c", branch); err != nil {
		return implementSetup{}, fmt.Errorf("create implementation branch %q: %w", branch, err)
	}
	if err := issueTracker.UpdateStatus(ctx, ticket.Number, "doing"); err != nil {
		return implementSetup{}, fmt.Errorf("mark ticket #%d as doing: %w", ticket.Number, err)
	}
	return implementSetup{git: workGit, branch: branch, branchPoint: branchPoint, baseBranch: baseBranch}, nil
}

func prepareImplementWithGit(
	ctx context.Context,
	workGit GitRunner,
	originGit GitRunner,
	issueTracker tracker.Tracker,
	ticket tracker.Ticket,
) (implementSetup, error) {
	return prepareImplementWithGitConfigured(ctx, workGit, originGit, issueTracker, ticket, false)
}

func prepareImplementWithPullRequestBase(
	ctx context.Context,
	workGit GitRunner,
	originGit GitRunner,
	issueTracker tracker.Tracker,
	ticket tracker.Ticket,
	captureBase bool,
) (implementSetup, error) {
	return prepareImplementWithGitConfigured(ctx, workGit, originGit, issueTracker, ticket, captureBase)
}

func prepareProvisionedImplement(
	ctx context.Context,
	workGit GitRunner,
	ticket tracker.Ticket,
	worktree Worktree,
) (implementSetup, error) {
	if strings.TrimSpace(worktree.Path) == "" {
		return implementSetup{}, errors.New("implement worktree path is required")
	}
	branchPoint, err := workGit.Run(ctx, "rev-parse", "HEAD")
	if err != nil {
		return implementSetup{}, fmt.Errorf("record worktree branch point: %w", err)
	}
	branchPoint = strings.TrimSpace(branchPoint)
	if branchPoint == "" {
		return implementSetup{}, errors.New("record worktree branch point: git returned an empty ref")
	}
	branch := strings.TrimSpace(worktree.Branch)
	if branch == "" {
		return implementSetup{}, errors.New("implement worktree branch is required")
	}
	return implementSetup{
		git: workGit, branch: branch, branchPoint: branchPoint,
		baseBranch: worktree.Base, worktreePath: worktree.Path,
	}, nil
}

type implementIterationsParams struct {
	claudeConfigDir        string
	git                    GitRunner
	workRoot               string
	implementer            harness.Adapter
	reviewer               harness.Adapter
	projectConfig          config.Config
	ticket                 tracker.Ticket
	branchPoint            string
	worktreeArtifactRoot   string
	recorder               RunRecorder
	questions              *QuestionHandler
	runState               *runStateTracker
	output                 io.Writer
	transcript             *ui.CompactTranscript
	additionalContext      string
	reviewContext          string
	verbose                bool
	raw                    bool
	clock                  ui.Clock
	allowEmptyDiff         bool
	gateRunner             GateRunner
	recovery               *RecoveryOptions
	recoverySessionPending *bool
}

type implementReviewParams struct {
	iteration               int
	findings                []verdict.Finding
	previousReviewerSession string
	diffPath                string
	protectedPaths          []string
	gateResultPath          string
	implementerFeedPaths    []string
	mode                    HarnessOutputMode
}

type implementTurnParams struct {
	iteration             int
	findings              []verdict.Finding
	previousSession       string
	continuationRemaining string
	continuationNumber    int
	usageTurn             int
	// recoverySessionTurn marks the first implementer turn carried from the Predecessor.
	recoverySessionTurn bool
	evidenceDirectory   string
	rolloverSeedPath    string
	gateAttemptFeedback *gateAttemptFeedback
	mode                HarnessOutputMode
	usageStartedAt      time.Time
}

const maxImplementContinuationTurns = 2

func runImplementIterations(
	ctx context.Context,
	params implementIterationsParams,
) (int, verdict.Verdict, []verdict.Finding, publicationGateVerification, error) {
	params.runState = ensureImplementRunState(params)
	params.output = ensureLineTrackingWriter(params.output)
	recoverySessionPending := params.recovery != nil && params.recovery.Iteration > 0 && params.recovery.Activity != runrecord.Preparing
	params.recoverySessionPending = &recoverySessionPending
	findings, previousReviewerSession := recoveryReviewContext(params.recovery)
	var final verdict.Verdict
	var rolloverSeedPath string
	var gateVerification publicationGateVerification
	branchGate := branchGateSource{}
	startIteration, iterations, previousImplementerSession := initialImplementIteration(params)
	for iteration := startIteration; iteration <= params.projectConfig.Loop.MaxIterations; iteration++ {
		iterations = iteration
		mode := harnessOutputMode(params.verbose, params.raw)
		cycle := implementGateCycleParams{
			iteration: iteration, findings: findings, previousSession: previousImplementerSession,
			previousReviewerSession: previousReviewerSession, rolloverSeedPath: rolloverSeedPath,
			mode: mode,
		}
		iterationResult, err := runOneImplementIteration(ctx, params, cycle, &branchGate)
		if err != nil {
			return 0, verdict.Verdict{}, nil, publicationGateVerification{}, err
		}
		previousImplementerSession = iterationResult.gateCycle.previousSession
		gateVerification = iterationResult.gateCycle.gateVerification
		if iterationResult.gateCycle.exhausted {
			return iterations, verdict.Verdict{}, nil, gateVerification, nil
		}
		final = iterationResult.review.Verdict
		if processApproval(params, iteration, final) {
			break
		}
		findings = final.Findings
		previousReviewerSession = lastUsableSessionID(iterationResult.review.SessionIDs)
		if !rollsOverAtBoundary(params, iteration) {
			continue
		}
		previousImplementerSession, rolloverSeedPath, err = rollOverImplementer(ctx, params, iterationHandoff{
			iteration: iteration, sessionID: previousImplementerSession,
			usageTurn: params.projectConfig.Loop.MaxGateAttempts * (maxImplementContinuationTurns + 1), mode: mode,
		})
		if err != nil {
			return 0, verdict.Verdict{}, nil, publicationGateVerification{}, err
		}
	}
	return iterations, final, nitFindings(final), gateVerification, nil
}

type implementIterationResult struct {
	gateCycle implementGateCycleResult
	review    ReviewExecution
}

func runOneImplementIteration(
	ctx context.Context,
	params implementIterationsParams,
	cycle implementGateCycleParams,
	branchGate *branchGateSource,
) (implementIterationResult, error) {
	answer, err := answerRecoveryQuestion(ctx, params, cycle.iteration)
	if err != nil {
		return implementIterationResult{}, err
	}
	if params.recovery != nil {
		recovery := *params.recovery
		recovery.QuestionAnswer = answer
		params.recovery = &recovery
	}
	gateCycle := implementGateCycleResult{previousSession: cycle.previousSession}
	if !isRecoveryReviewTurn(params, cycle.iteration) {
		gateCycle, err = runRecoveryGateOrImplementCycle(ctx, params, cycle, branchGate)
		if err != nil || gateCycle.exhausted {
			return implementIterationResult{gateCycle: gateCycle}, err
		}
	}
	reviewResult, err := runIterationReview(ctx, params, cycle, gateCycle)
	if err != nil {
		return implementIterationResult{}, err
	}
	renderer := ui.NewWithCompactTranscript(params.output, ui.DetectCaps(params.output), params.transcript)
	if err := renderer.ReviewVerdict(ui.ReviewVerdict{
		Status: string(reviewResult.Verdict.Status), Summary: reviewResult.Verdict.Summary,
		Findings: toUIFindings(reviewResult.Verdict.Findings),
	}); err != nil {
		return implementIterationResult{}, fmt.Errorf("write review verdict: %w", err)
	}
	return implementIterationResult{gateCycle: gateCycle, review: reviewResult}, nil
}

func runIterationReview(
	ctx context.Context,
	params implementIterationsParams,
	cycle implementGateCycleParams,
	gateCycle implementGateCycleResult,
) (ReviewExecution, error) {
	diffPath, protectedPaths, err := prepareIterationReviewDiff(ctx, params, cycle.iteration)
	if err != nil {
		return ReviewExecution{}, err
	}
	return runImplementReview(ctx, params, implementReviewParams{
		iteration:               cycle.iteration,
		findings:                cycle.findings,
		previousReviewerSession: recoveryReviewerSession(params, cycle.iteration, cycle.previousReviewerSession),
		diffPath:                diffPath,
		protectedPaths:          protectedPaths,
		gateResultPath:          gateCycle.gateResultPath,
		implementerFeedPaths:    gateCycle.implementerFeedPaths,
		mode:                    cycle.mode,
	})
}

func answerRecoveryQuestion(ctx context.Context, params implementIterationsParams, iteration int) (string, error) {
	if params.recovery == nil || params.recovery.Question == "" || iteration != params.recovery.Iteration {
		return "", nil
	}
	answer, err := params.questions.handle(
		ctx, questionRole(params.recovery.QuestionRole), params.recovery.Question,
		questionPresentationFor(harnessOutputMode(params.verbose, params.raw)),
	)
	if err != nil {
		return "", err
	}
	return answer, nil
}

func recoveryReviewContext(recovery *RecoveryOptions) ([]verdict.Finding, string) {
	if recovery == nil {
		return nil, ""
	}
	return recovery.Findings, recovery.ReviewerSession
}

func recoveryReviewerSession(params implementIterationsParams, iteration int, fallback string) string {
	if isRecoveryActivity(params, iteration, runrecord.Reviewing) {
		return ""
	}
	return fallback
}

func isRecoveryActivity(params implementIterationsParams, iteration int, activity runrecord.Activity) bool {
	return params.recovery != nil && params.recovery.Iteration == iteration && params.recovery.Activity == activity
}

func isRecoveryReviewTurn(params implementIterationsParams, iteration int) bool {
	return isRecoveryActivity(params, iteration, runrecord.Reviewing) ||
		isRecoveryReviewerQuestion(params, iteration)
}

func isRecoveryReviewerQuestion(params implementIterationsParams, iteration int) bool {
	return params.recovery != nil && params.recovery.Iteration == iteration &&
		params.recovery.Question != "" && params.recovery.QuestionRole == reviewRole
}

func recoveryFreshSessionReason(params implementIterationsParams, turn implementTurnParams) string {
	if _, hasSession := normalizeSessionID(turn.previousSession); !hasSession {
		return "the Predecessor has no recorded implementer session ID"
	}
	previousHarness := params.recovery.ImplementHarness
	if previousHarness == "" || previousHarness == string(params.projectConfig.Roles.Implement.Harness) {
		return ""
	}
	return fmt.Sprintf("the configured implementer Harness is %q, but the Predecessor session belongs to %q", params.projectConfig.Roles.Implement.Harness, previousHarness)
}

func recoveryFreshSessionPrompt(
	ctx context.Context,
	params implementIterationsParams,
	turn implementTurnParams,
	prompt string,
) (string, error) {
	diff, err := computeReviewDiffWithEmpty(ctx, params.git, params.branchPoint, true)
	if err != nil {
		return "", fmt.Errorf("prepare fresh Recovery session diff: %w", err)
	}
	var seed strings.Builder
	if turn.iteration > 1 && turn.gateAttemptFeedback == nil {
		fmt.Fprintf(&seed, "\n\nRecovery ticket context (supplemental):\nTicket: #%d\nTitle: %s\n\n%s", params.ticket.Number, params.ticket.Title, params.ticket.Body)
	}
	if turn.gateAttemptFeedback != nil || turn.iteration == 1 {
		fmt.Fprintf(&seed, "\n\nCarried-over findings:\nBlocking findings:\n%s\n\nNits:\n%s",
			formatFindings(params.recovery.Findings, verdict.Blocking), formatFindings(params.recovery.Findings, verdict.Nit))
	}
	fmt.Fprintf(&seed, "\n\nCurrent Work root diff:\n```diff\n%s\n```", diff)
	return prompt + seed.String(), nil
}

func recoveryFreshSessionRequest(
	ctx context.Context,
	params implementIterationsParams,
	turn implementTurnParams,
	request harness.Request,
) (harness.Request, error) {
	prompt, err := recoveryFreshSessionPrompt(ctx, params, turn, request.Prompt)
	if err != nil {
		return harness.Request{}, err
	}
	request.Prompt = prompt
	return request, nil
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

func recoveryImplementRequest(
	ctx context.Context,
	params implementIterationsParams,
	turn implementTurnParams,
) (harness.Request, implementerSessionPolicy, error) {
	request := implementerRequest(params, implementTurnPrompt(params, turn))
	if turn.continuationNumber > 0 {
		return request, resumeImplementerSessionOnly, nil
	}
	if !turn.recoverySessionTurn {
		if turn.gateAttemptFeedback != nil {
			return request, resumeImplementerSessionOnly, nil
		}
		return request, resumeImplementerSessionWithFallback, nil
	}
	reason := recoveryFreshSessionReason(params, turn)
	if reason == "" {
		return request, resumeRecoverySessionWithFallback, nil
	}
	freshRequest, err := recoveryFreshSessionRequest(ctx, params, turn, request)
	if err != nil {
		return harness.Request{}, resumeFreshRecoverySession, err
	}
	printRecoveryFreshSession(params.output, turn.iteration, reason)
	return freshRequest, resumeFreshRecoverySession, nil
}

func runRecoveryGateOrImplementCycle(
	ctx context.Context,
	params implementIterationsParams,
	cycle implementGateCycleParams,
	branchGate *branchGateSource,
) (implementGateCycleResult, error) {
	if !isRecoveryActivity(params, cycle.iteration, runrecord.Gating) {
		return runImplementerGateCycle(ctx, params, cycle, branchGate)
	}
	if err := resolveBranchGate(ctx, params, branchGate); err != nil {
		return implementGateCycleResult{}, err
	}
	if !branchGate.script.loaded {
		return implementGateCycleResult{previousSession: cycle.previousSession}, nil
	}
	attempt := params.recovery.GateAttempt + 1
	feedback, path, green, err := recordGateAttempt(ctx, params, cycle.iteration, attempt, gateScriptPath(branchGate.script))
	if err != nil {
		return implementGateCycleResult{}, err
	}
	cycle.previousGateAttempts = params.recovery.GateAttempt
	cycle.previousGateAttemptResult = &implementGateTurnResult{
		previousSession: cycle.previousSession, gateResultPath: path, gateFeedback: feedback,
		gatePresent: true, green: green,
		gateVerification: publicationGateVerification{ran: true, feedback: feedback},
	}
	return runImplementerGateCycle(ctx, params, cycle, branchGate)
}

func initialImplementIteration(params implementIterationsParams) (int, int, string) {
	if params.recovery == nil || params.recovery.Iteration < 1 {
		return 1, 0, ""
	}
	return params.recovery.Iteration, params.recovery.Iteration - 1, params.recovery.ImplementSession
}

func recoveryPredecessor(recovery *RecoveryOptions) string {
	if recovery == nil {
		return ""
	}
	return recovery.Predecessor
}

func isRecoveryTurn(params implementIterationsParams, iteration int) bool {
	return params.recovery != nil && iteration == params.recovery.Iteration
}

func processApproval(params implementIterationsParams, iteration int, final verdict.Verdict) bool {
	if final.Status != verdict.Approve {
		return false
	}
	count := len(nitFindings(final))
	budget := params.projectConfig.Loop.NitBudget
	if count <= budget {
		return true
	}
	params.runState.recordNitBudgetOverride(iteration, count, budget)
	if iteration == params.projectConfig.Loop.MaxIterations {
		params.runState.setExhaustionReason(fmt.Sprintf("Nit budget exceeded (%d nits, budget %d) at iteration limit (%d)", count, budget, iteration))
	}
	return false
}

type branchGateSource struct {
	script   branchGateScript
	resolved bool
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

func runImplementerGateCycle(
	ctx context.Context,
	params implementIterationsParams,
	cycle implementGateCycleParams,
	branchGate *branchGateSource,
) (implementGateCycleResult, error) {
	result := implementGateCycleResult{previousSession: cycle.previousSession}
	gateAttempts := cycle.previousGateAttempts
	var previousGateAttemptFeedback *gateAttemptFeedback
	firstGateResult := cycle.previousGateAttemptResult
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
			turnResult, err = runImplementerGateTurn(ctx, params, cycle, result.previousSession, previousGateAttemptFeedback, gateAttempts+1, recoverySessionTurn, branchGate)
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
		gateAttempts++
		if gateAttemptLimitReached(params, cycle.iteration, gateAttempts) {
			result.exhausted = true
			return result, nil
		}
		previousGateAttemptFeedback = &turnResult.gateFeedback
	}
}

func gateAttemptLimitReached(params implementIterationsParams, iteration, attempts int) bool {
	if attempts < params.projectConfig.Loop.MaxGateAttempts {
		return false
	}
	params.runState.setExhaustionReason(fmt.Sprintf("Gate attempt limit (%d) in iteration %d", attempts, iteration))
	return true
}

func runImplementerGateTurn(
	ctx context.Context,
	params implementIterationsParams,
	cycle implementGateCycleParams,
	previousSession string,
	previousGateAttemptFeedback *gateAttemptFeedback,
	attemptNumber int,
	recoverySessionTurn bool,
	branchGate *branchGateSource,
) (implementGateTurnResult, error) {
	iteration := cycle.iteration
	turnFindings := cycle.findings
	if previousGateAttemptFeedback != nil {
		turnFindings = nil
	}
	usageTurn := (attemptNumber - 1) * (maxImplementContinuationTurns + 1)
	implementResult, err := runImplementTurn(ctx, params, implementTurnParams{
		iteration: iteration, findings: turnFindings, previousSession: previousSession,
		evidenceDirectory:   params.recorder.EvidenceDirectory(iteration),
		rolloverSeedPath:    cycle.rolloverSeedPath,
		gateAttemptFeedback: previousGateAttemptFeedback, mode: cycle.mode,
		recoverySessionTurn: recoverySessionTurn,
		usageStartedAt:      spanNow(params.clock),
		usageTurn:           usageTurn,
	})
	if err != nil {
		return implementGateTurnResult{}, err
	}
	implementResult, err = continueIncompleteImplementerTurns(ctx, params, cycle, attemptNumber, implementResult)
	if err != nil {
		return implementGateTurnResult{}, err
	}
	if err := resolveBranchGate(ctx, params, branchGate); err != nil {
		return implementGateTurnResult{}, err
	}
	result := implementGateTurnResult{previousSession: lastUsableSessionID(implementResult.SessionIDs)}
	if iteration > 1 {
		result.implementerFeedPath, err = recordImplementReviewFeed(params, iteration, attemptNumber, implementResult.Feed)
		if err != nil {
			return implementGateTurnResult{}, err
		}
	}
	if !branchGate.script.loaded {
		result.gateResultPath, err = params.recorder.RecordNoGate(iteration)
		if err != nil {
			return implementGateTurnResult{}, fmt.Errorf("record missing branch-point Gate: %w", err)
		}
		return result, nil
	}
	result.gateFeedback, result.gateResultPath, result.green, err = recordGateAttempt(
		ctx, params, iteration, attemptNumber, gateScriptPath(branchGate.script),
	)
	if err != nil {
		return implementGateTurnResult{}, err
	}
	result.gatePresent = true
	result.gateVerification = publicationGateVerification{
		ran: true, feedback: result.gateFeedback,
	}
	return result, nil
}

func continueIncompleteImplementerTurns(
	ctx context.Context,
	params implementIterationsParams,
	cycle implementGateCycleParams,
	gateAttempt int,
	implementResult implementExecution,
) (implementExecution, error) {
	iteration := cycle.iteration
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
		implementResult, err = runImplementTurn(ctx, params, implementTurnParams{
			iteration: iteration, previousSession: sessionID, continuationRemaining: remainingWork,
			continuationNumber: continuationNumber, evidenceDirectory: params.recorder.EvidenceDirectory(iteration),
			usageTurn: usageTurn,
			mode:      cycle.mode,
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

func incompleteImplementerTurn(execution implementExecution) (string, bool) {
	return incompleteWork(execution.Transcript)
}

func shouldContinueImplementerTurn(execution implementExecution, continuationTurns int) (string, bool) {
	if continuationTurns >= maxImplementContinuationTurns {
		return "", false
	}
	return incompleteImplementerTurn(execution)
}

func resolveBranchGate(ctx context.Context, params implementIterationsParams, branchGate *branchGateSource) error {
	if branchGate.resolved {
		return nil
	}
	script, err := extractBranchGateScript(ctx, params.git, params.recorder, params.branchPoint)
	if err != nil {
		return err
	}
	branchGate.script = script
	branchGate.resolved = true
	return nil
}

func ensureImplementRunState(params implementIterationsParams) *runStateTracker {
	if params.runState != nil {
		return params.runState
	}
	return newRunStateTracker(params.recorder, newRunState(RunSpec{
		Kind:          runrecord.Implement,
		TicketRef:     "#" + strconv.Itoa(params.ticket.Number),
		MaxIterations: params.projectConfig.Loop.MaxIterations,
	}))
}

func runImplementReview(ctx context.Context, params implementIterationsParams, reviewParams implementReviewParams) (ReviewExecution, error) {
	label := fmt.Sprintf("%d/%d — reviewing", reviewParams.iteration, params.projectConfig.Loop.MaxIterations)
	if reviewParams.mode != RawHarnessOutput {
		if err := writeRoleSection(params.output, "Reviewer", params.transcript); err != nil {
			return ReviewExecution{}, err
		}
	}
	promptContext := reviewPromptContext{
		diffPath:             reviewParams.diffPath,
		evidence:             inspectReviewEvidence(params.recorder.EvidenceDirectory(reviewParams.iteration)),
		findings:             reviewParams.findings,
		additionalContext:    params.reviewContext,
		implementerFeedPaths: reviewParams.implementerFeedPaths,
	}
	reviewOptions := buildReviewExecutionOptions(params, reviewParams, promptContext)
	span, err := startActivitySpan(
		params.runState, params.output, reviewParams.mode, params.clock,
		reviewParams.iteration, runrecord.Reviewing, label, params.transcript,
	)
	if err != nil {
		return ReviewExecution{}, err
	}
	params.questions.setActivitySpan(span)
	defer params.questions.setActivitySpan(nil)
	reviewOptions.span = span.view
	reviewOptions.childSpans = span
	reviewStartedAt := span.start.StartedAt
	reviewResult, err := runReviewExecutionWithResumeFallback(ctx, params.reviewer, reviewOptions)
	err = span.finish(ctx, err)
	reviewEndedAt := spanNow(params.clock)
	if err != nil {
		return ReviewExecution{}, recordImplementReviewFailure(
			ctx, params, reviewParams, reviewResult, reviewStartedAt, reviewEndedAt, err,
		)
	}
	reviewResult.Verdict = verifyVerdictLocations(params.workRoot, reviewResult.Verdict)
	recordReviewUsage(reviewUsageParams{
		claudeConfigDir: params.claudeConfigDir,
		recorder:        params.recorder,
		iteration:       reviewParams.iteration,
		role:            params.projectConfig.Roles.Review,
		execution:       reviewResult,
		workRoot:        params.workRoot,
		startedAt:       reviewStartedAt,
		endedAt:         reviewEndedAt,
	})
	if err := params.recorder.RecordReviewOutput(reviewParams.iteration, reviewResult); err != nil {
		return ReviewExecution{}, err
	}
	if err := params.recorder.RecordVerdict(reviewParams.iteration, reviewResult.Verdict); err != nil {
		return ReviewExecution{}, err
	}
	if err := ensureHeadUnchanged(ctx, params.git, params.branchPoint); err != nil {
		return ReviewExecution{}, err
	}
	return recordReviewSessions(params.recorder, reviewParams.iteration, reviewResult)
}

func buildReviewExecutionOptions(
	params implementIterationsParams,
	reviewParams implementReviewParams,
	promptContext reviewPromptContext,
) reviewResumeOptions {
	reviewPrompt := composeReviewPrompt(
		"#"+strconv.Itoa(params.ticket.Number), &params.ticket, params.branchPoint, promptContext,
	)
	if reviewParams.iteration > 1 {
		carryoverContext := promptContext
		carryoverContext.additionalContext = ""
		reviewPrompt += "\n\n" + composeReviewCarryoverPrompt(carryoverContext)
	}
	reviewPrompt = appendProtectedPaths(reviewPrompt, reviewParams.protectedPaths)
	reviewPrompt = appendGateResultPath(reviewPrompt, reviewParams.gateResultPath)
	options := reviewResumeOptions{
		sessionID: reviewParams.previousReviewerSession,
		request: harness.Request{
			Completion:  harness.CompletionReviewVerdict,
			Model:       params.projectConfig.Roles.Review.Model,
			Effort:      params.projectConfig.Roles.Review.Effort,
			Prompt:      reviewPrompt,
			MCP:         params.projectConfig.Roles.Review.MCP,
			SandboxMode: params.projectConfig.Roles.Review.SandboxMode,
		},
		output: params.output, mode: reviewParams.mode, questions: params.questions,
	}
	if options.sessionID == "" {
		return options
	}
	resumePrompt := composeResumedReviewCarryoverPrompt(promptContext)
	if params.recovery != nil && params.recovery.QuestionAnswer != "" && params.recovery.QuestionRole == reviewRole {
		resumePrompt += "\n\nAnswer to your pending question: " + params.recovery.QuestionAnswer
	}
	resumePrompt = appendProtectedPaths(resumePrompt, reviewParams.protectedPaths)
	options.resumePrompt = appendGateResultPath(resumePrompt, reviewParams.gateResultPath)
	return options
}

func recordImplementReviewFailure(
	ctx context.Context,
	params implementIterationsParams,
	reviewParams implementReviewParams,
	execution ReviewExecution,
	startedAt time.Time,
	endedAt time.Time,
	failure error,
) error {
	var unparseable *UnparseableVerdictError
	if errors.As(failure, &unparseable) {
		execution = unparseable.Execution
	}
	recordReviewUsage(reviewUsageParams{
		claudeConfigDir: params.claudeConfigDir,
		recorder:        params.recorder,
		iteration:       reviewParams.iteration,
		role:            params.projectConfig.Roles.Review,
		execution:       execution,
		workRoot:        params.workRoot,
		startedAt:       startedAt,
		endedAt:         endedAt,
	})
	if err := recordFailedReviewTurn(params.recorder, reviewParams.iteration, execution, failure); err != nil {
		failure = fmt.Errorf("%w; save partial review artifacts: %v", failure, err)
	}
	if errors.As(failure, &unparseable) {
		failure = reviewTranscriptSavedError(failure, recorderArtifactDir(params.recorder))
	}
	return reportRoleFailure(ctx, failure, execution.FailureTail, params.reviewer, execution.SessionIDs, params.recorder)
}

func recordReviewSessions(recorder RunRecorder, iteration int, review ReviewExecution) (ReviewExecution, error) {
	if err := recorder.RecordSessions(iteration, reviewRole, review.SessionIDs); err != nil {
		return ReviewExecution{}, fmt.Errorf("record review sessions: %w", err)
	}
	return review, nil
}

func prepareIterationReviewDiff(ctx context.Context, params implementIterationsParams, iteration int) (string, []string, error) {
	diff, err := computeReviewDiffWithEmpty(ctx, params.git, params.branchPoint, params.allowEmptyDiff)
	if err != nil {
		return "", nil, err
	}
	diffPath, err := params.recorder.RecordReviewDiff(iteration, diff)
	if err != nil {
		return "", nil, err
	}
	paths := protectedPathsInDiff(diff, params.projectConfig.Gate.ProtectedPaths)
	if params.worktreeArtifactRoot == "" {
		return diffPath, paths, nil
	}
	diffPath, err = recordWorktreeReviewDiff(params.worktreeArtifactRoot, filepath.Dir(diffPath), iteration, diff)
	return diffPath, paths, err
}

func recordImplementReviewFeed(params implementIterationsParams, iteration, turn int, feed string) (string, error) {
	path, err := params.recorder.RecordImplementReviewFeed(iteration, turn, feed)
	if err != nil {
		return "", fmt.Errorf("record implementer feed for review: %w", err)
	}
	if params.worktreeArtifactRoot == "" {
		return path, nil
	}
	writer, err := worktreeRunWriter(params.worktreeArtifactRoot, filepath.Dir(path))
	if err != nil {
		return "", fmt.Errorf("prepare worktree implementer feed: %w", err)
	}
	return writer.WriteImplementReviewFeed(iteration, turn, feed)
}

func prepareIterationHandoffPath(params implementIterationsParams, iteration int) (string, error) {
	handoffPath := params.recorder.ImplementHandoffPath(iteration)
	if params.worktreeArtifactRoot == "" {
		return handoffPath, nil
	}
	writer, err := worktreeRunWriter(params.worktreeArtifactRoot, filepath.Dir(handoffPath))
	if err != nil {
		return "", fmt.Errorf("prepare worktree handoff path: %w", err)
	}
	return writer.HandoffPath(iteration), nil
}

func handoffExists(handoffPath string) (bool, error) {
	_, err := os.Stat(handoffPath)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, fmt.Errorf("inspect implementer handoff %s: %w: %w", handoffPath, errHandoffDocumentInspection, err)
}

func runImplementTurn(
	ctx context.Context,
	params implementIterationsParams,
	turn implementTurnParams,
) (implementExecution, error) {
	activity := implementActivityLabel(params, turn)
	request, sessionPolicy, err := recoveryImplementRequest(ctx, params, turn)
	if err != nil {
		return implementExecution{}, err
	}
	execution, err := runImplementerHarnessTurn(ctx, params, implementerHarnessTurn{
		iteration:     turn.iteration,
		label:         fmt.Sprintf("%d/%d — %s", turn.iteration, params.projectConfig.Loop.MaxIterations, activity),
		mode:          turn.mode,
		request:       request,
		sessionID:     turn.previousSession,
		sessionPolicy: sessionPolicy,
		freshRecoveryRequest: func() func(context.Context) (harness.Request, error) {
			if sessionPolicy != resumeRecoverySessionWithFallback {
				return nil
			}
			return func(ctx context.Context) (harness.Request, error) {
				return recoveryFreshSessionRequest(ctx, params, turn, request)
			}
		}(),
		usageStartedAt: turn.usageStartedAt,
		usageTurn:      turn.usageTurn,
	})
	if err != nil {
		failure := recordFailedImplementExecution(params.recorder, turn.iteration, execution, err)
		return implementExecution{}, reportRoleFailure(
			ctx, failure, execution.FailureTail, params.implementer, execution.SessionIDs, params.recorder,
		)
	}
	if sessionPolicy == resumeRecoverySessionWithFallback && !execution.freshSession {
		printRecoveryResumedSession(params.output, turn.iteration, turn.previousSession)
	}
	if err := recordSuccessfulImplementTurn(ctx, params, turn, execution); err != nil {
		return implementExecution{}, err
	}
	return execution, nil
}

type implementerSessionPolicy int

const (
	resumeImplementerSessionWithFallback implementerSessionPolicy = iota
	resumeImplementerSessionOnly
	resumeRecoverySessionWithFallback
	resumeFreshRecoverySession
)

// implementerHarnessTurn is one implementer turn as the Harness sees it: the
// request, the session policy, and where its usage window opens.
type implementerHarnessTurn struct {
	iteration            int
	label                string
	mode                 HarnessOutputMode
	request              harness.Request
	sessionID            string
	sessionPolicy        implementerSessionPolicy
	freshRecoveryRequest func(context.Context) (harness.Request, error)
	// usageStartedAt opens this Harness turn's usage window. Gate-attempt turns
	// and their continuations use a distinct usage key for each Harness turn.
	usageStartedAt time.Time
	usageTurn      int
}

// runImplementerHarnessTurn runs one implementer turn inside its Activity span
// and records its usage, whether or not the turn succeeds.
func runImplementerHarnessTurn(ctx context.Context, params implementIterationsParams, turn implementerHarnessTurn) (implementExecution, error) {
	return runImplementerActivityTurn(ctx, params, turn, runrecord.Implementing,
		func(ctx context.Context, span *activitySpan, operationErr error) error {
			return span.finish(ctx, operationErr)
		},
	)
}

func runImplementerActivityTurn(
	ctx context.Context,
	params implementIterationsParams,
	turn implementerHarnessTurn,
	activity runrecord.Activity,
	finishSpan func(context.Context, *activitySpan, error) error,
) (implementExecution, error) {
	if turn.mode != RawHarnessOutput {
		if err := writeRoleSection(params.output, "Implementer", params.transcript); err != nil {
			return implementExecution{}, err
		}
	}
	span, err := startActivitySpan(params.runState, params.output, turn.mode, params.clock, turn.iteration, activity, turn.label, params.transcript)
	if err != nil {
		return implementExecution{}, err
	}
	execution, operationErr := runImplementerRoleInSpan(ctx, params, turn, span)
	spanErr := finishSpan(ctx, span, operationErr)
	usageStartedAt := turn.usageStartedAt
	if usageStartedAt.IsZero() {
		usageStartedAt = span.start.StartedAt
	}
	recordRoleUsage(params.recorder, implementUsage(params, turn.iteration, turn.usageTurn, execution, usageStartedAt, spanNow(params.clock)))
	return execution, spanErr
}

func runImplementerRoleInSpan(
	ctx context.Context,
	params implementIterationsParams,
	turn implementerHarnessTurn,
	span *activitySpan,
) (implementExecution, error) {
	var err error
	params.questions.setActivitySpan(span)
	defer params.questions.setActivitySpan(nil)
	options := implementExecutionOptions{
		request: turn.request, initialSessionID: turn.sessionID, output: params.output, mode: turn.mode,
		questions: params.questions, span: span.view, childSpans: span,
	}
	if turn.sessionPolicy == resumeRecoverySessionWithFallback {
		options.freshRecoveryRequest = turn.freshRecoveryRequest
		options.fallbackIteration = turn.iteration
	}
	var execution implementExecution
	switch turn.sessionPolicy {
	case resumeFreshRecoverySession:
		execution, err = runImplementRole(ctx, params.implementer, options)
	case resumeImplementerSessionOnly:
		execution, err = runImplementRoleResumeOnly(ctx, params.implementer, options)
	default:
		execution, err = runImplementRoleWithResumeFallback(ctx, params.implementer, options)
	}
	return execution, err
}

func implementActivityLabel(params implementIterationsParams, turn implementTurnParams) string {
	label := "implementing"
	switch {
	case turn.continuationNumber > 0:
		label = fmt.Sprintf("continuing implementation (%d)", turn.continuationNumber)
	case turn.gateAttemptFeedback != nil:
		label = "addressing Gate failure"
	case turn.iteration > 1:
		label = fmt.Sprintf("revising %d finding(s)", len(turn.findings))
	}
	if annotation := rolloverSessionAnnotation(params, turn); annotation != "" {
		label += " · " + annotation
	}
	return label
}

func implementTurnPrompt(params implementIterationsParams, turn implementTurnParams) string {
	options := implementPromptOptions{
		evidenceDirectory: turn.evidenceDirectory,
		rolloverSeedPath:  turn.rolloverSeedPath, additionalContext: params.additionalContext,
	}
	if turn.continuationNumber > 0 {
		return composeContinuationPrompt(params.ticket, turn.continuationRemaining, turn.evidenceDirectory, params.additionalContext)
	}
	if turn.gateAttemptFeedback != nil {
		return composeGateAttemptPrompt(params.ticket, options, formatGateAttemptFeedback(*turn.gateAttemptFeedback))
	}
	prompt := composeImplementPrompt(params.ticket, turn.findings, turn.iteration, options)
	if isRecoveryTurn(params, turn.iteration) {
		prompt = "The previous implementer turn was interrupted. Inspect the working tree and finish the work in progress.\n\n" + prompt
		if params.recovery.QuestionAnswer != "" && params.recovery.QuestionRole == implementRole {
			prompt += "\n\nAnswer to your pending question: " + params.recovery.QuestionAnswer
		}
	}
	return prompt
}

func implementerRequest(params implementIterationsParams, prompt string) harness.Request {
	return harness.Request{
		Completion:  harness.CompletionTurnEnd,
		Model:       params.projectConfig.Roles.Implement.Model,
		Effort:      params.projectConfig.Roles.Implement.Effort,
		Prompt:      prompt,
		MCP:         params.projectConfig.Roles.Implement.MCP,
		SandboxMode: params.projectConfig.Roles.Implement.SandboxMode,
	}
}

func implementUsage(
	params implementIterationsParams,
	iteration int,
	turn int,
	execution implementExecution,
	startedAt, endedAt time.Time,
) usage.Entry {
	return usage.CollectInvocation(usage.Invocation{
		Iteration:  iteration,
		Turn:       turn,
		Role:       implementRole,
		Harness:    string(params.projectConfig.Roles.Implement.Harness),
		Model:      params.projectConfig.Roles.Implement.Model,
		SessionIDs: execution.SessionIDs,
		StartedAt:  startedAt,
		EndedAt:    endedAt,
	}, params.workRoot, "", params.claudeConfigDir)
}

func recordSuccessfulImplementTurn(
	ctx context.Context,
	params implementIterationsParams,
	turn implementTurnParams,
	execution implementExecution,
) error {
	if err := params.recorder.RecordImplementTurn(
		turn.iteration,
		execution.Feed,
		execution.Transcript,
	); err != nil {
		return err
	}
	if err := params.recorder.RecordSessions(turn.iteration, implementRole, execution.SessionIDs); err != nil {
		return fmt.Errorf("record implement sessions: %w", err)
	}
	if err := ensureHeadUnchanged(ctx, params.git, params.branchPoint); err != nil {
		return err
	}
	return nil
}

func recordFailedImplementExecution(
	recorder RunRecorder,
	iteration int,
	execution implementExecution,
	turnErr error,
) error {
	if err := recordFailedImplementTurn(recorder, iteration, execution, turnErr); err != nil {
		return fmt.Errorf("%w; save partial implement artifacts: %v", turnErr, err)
	}
	return turnErr
}

// recordRoleUsage persists usage as best-effort metadata. Usage collection or
// persistence failures must not fail the run.
func recordRoleUsage(recorder RunRecorder, entry usage.Entry) {
	_ = recorder.RecordUsage(entry)
}

type implementExecution struct {
	Feed         string
	Transcript   string
	FailureTail  string
	SessionIDs   []string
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
	var feed bytes.Buffer
	visibleOutput := options.output
	if options.mode != RawHarnessOutput {
		visibleOutput = newLiveHarnessOutput(options.output, options.mode, implementRole, options.span)
	}
	artifactOutput := newPlainHarnessOutput(&feed, options.mode)
	result, err := runHarnessConversation(ctx, adapter, options.start, conversationOptions{
		request:    options.request,
		output:     visibleOutput,
		artifact:   artifactOutput,
		mode:       options.mode,
		questions:  options.questions,
		role:       implementRole,
		sessionID:  options.initialSessionID,
		childSpans: options.childSpans,
	})
	if err != nil {
		execution := implementExecution{
			Feed: feed.String(), Transcript: result.Transcript, FailureTail: result.FailureTail,
			SessionIDs: result.SessionIDs,
		}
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
	return implementExecution{
		Feed:        feed.String(),
		Transcript:  result.Transcript,
		FailureTail: result.FailureTail,
		SessionIDs:  result.SessionIDs,
	}, nil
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
	var recoveryFeed bytes.Buffer
	recoveryArtifact := newPlainHarnessOutput(&recoveryFeed, options.mode)
	recovery, err := runHarnessConversation(ctx, adapter, func(runContext context.Context) (harness.Stream, error) {
		return adapter.Resume(runContext, sessionID, request)
	}, conversationOptions{
		request:    request,
		output:     output,
		artifact:   recoveryArtifact,
		mode:       options.mode,
		questions:  options.questions,
		role:       implementRole,
		sessionID:  sessionID,
		childSpans: options.childSpans,
	})
	recoverySpanErr := finishStalledSessionRecoveryChild(ctx, recoveryChild, err)
	err = errors.Join(err, recoverySpanErr)
	resumed := implementExecution{
		Feed: recoveryFeed.String(), Transcript: recovery.Transcript, FailureTail: recovery.FailureTail,
		SessionIDs: recovery.SessionIDs,
	}
	combined := appendImplementExecutions(first, resumed)
	if err != nil {
		return combined, fmt.Errorf("resume stalled implementer session: %w", err)
	}
	return combined, nil
}

func appendImplementerReports(prompt string, reports []harness.SubagentReport) string {
	if len(reports) == 0 {
		return prompt
	}

	var reportBytes int
	usePaths := false
	for _, report := range reports {
		reportBytes += len(report.Text)
		if report.TooLarge || report.Text == "" {
			usePaths = true
		}
	}
	if reportBytes > harness.StalledSessionReportTextLimit {
		usePaths = true
	}

	var recovery strings.Builder
	recovery.WriteString(prompt)
	if usePaths {
		recovery.WriteString("\nRead the finished subagent reports at these paths before continuing:\n")
		for _, report := range reports {
			fmt.Fprintf(&recovery, "- %s\n", report.Path)
		}
		return recovery.String()
	}

	recovery.WriteString("\nFinished subagent reports:\n")
	for index, report := range reports {
		fmt.Fprintf(&recovery, "\n--- Report %d (%s) ---\n%s\n", index+1, report.Path, report.Text)
	}
	recovery.WriteString("Use these reports when continuing the implementation.")
	return recovery.String()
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
	return implementExecution{
		Feed:        appendTranscriptString(first.Feed, next.Feed),
		Transcript:  appendTranscriptString(first.Transcript, next.Transcript),
		FailureTail: appendTranscriptString(first.FailureTail, next.FailureTail),
		SessionIDs:  append(append([]string(nil), first.SessionIDs...), next.SessionIDs...),
	}
}

func appendTranscriptString(first, next string) string {
	if first != "" && next != "" && !strings.HasSuffix(first, "\n") {
		first += "\n"
	}
	return first + next
}

func ensureHeadUnchanged(ctx context.Context, git GitRunner, branchPoint string) error {
	head, err := git.Run(ctx, "rev-parse", "HEAD")
	if err != nil {
		return fmt.Errorf("verify implementation did not commit: %w", err)
	}
	if strings.TrimSpace(head) != branchPoint {
		return fmt.Errorf("implementation changed HEAD; agents must leave changes uncommitted")
	}
	return nil
}

func nitFindings(review verdict.Verdict) []verdict.Finding {
	findings := make([]verdict.Finding, 0)
	for _, finding := range review.Findings {
		if finding.Kind == verdict.Nit {
			findings = append(findings, finding)
		}
	}
	return findings
}

func toUIFindings(findings []verdict.Finding) []ui.Finding {
	converted := make([]ui.Finding, 0, len(findings))
	for _, finding := range findings {
		converted = append(converted, ui.Finding{Kind: string(finding.Kind), Location: finding.Location, Issue: finding.Issue})
	}
	return converted
}

func formatImplementSummary(summary implementSummary) string {
	return runrecord.FormatSummary(runrecord.SummaryInput{
		Iterations: summary.iterations, Final: summary.final, Nits: summary.nits,
		DiffStat: summary.diffStat, WorktreePath: summary.worktreePath,
		ExhaustionReason: summary.exhaustionReason, NitBudgetOverrides: summary.nitBudgetOverrides, PullRequestURL: summary.pullRequestURL,
		PublicationNotice: summary.attachmentNotice, Publication: summary.publication,
	})
}

func recordWorktreeReviewDiff(worktreeRoot, runDir string, iteration int, diff string) (string, error) {
	writer, err := worktreeRunWriter(worktreeRoot, runDir)
	if err != nil {
		return "", fmt.Errorf("record worktree review diff: %w", err)
	}
	return writer.WriteReviewDiff(iteration, diff)
}

func worktreeRunWriter(worktreeRoot, runDir string) (*runrecord.Writer, error) {
	root, err := filepath.Abs(worktreeRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve worktree run artifact root: %w", err)
	}
	runName := filepath.Base(filepath.Clean(runDir))
	if runName == "." || runName == string(filepath.Separator) || runName == "" {
		return nil, errors.New("worktree run artifact directory is required")
	}
	return runrecord.CreateNamedWriter(root, runName)
}

func nitBudgetOverrideStrings(overrides []runrecord.NitBudgetOverride) []fmt.Stringer {
	lines := make([]fmt.Stringer, 0, len(overrides))
	for _, override := range overrides {
		lines = append(lines, override)
	}
	return lines
}
