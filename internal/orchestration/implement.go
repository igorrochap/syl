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
	Predecessor        string
	ImplementHarness   string
	Iteration          int
	Activity           runrecord.Activity
	InterruptedHandoff bool
	GateAttempt        int
	Question           string
	QuestionRole       string
	QuestionAnswer     string
	ImplementSession   string
	ReviewerSession    string
	Branch             string
	BranchPoint        string
	Findings           []verdict.Finding
	ApprovedVerdict    verdict.Verdict
	EvidenceDirectory  string
	GateVerification   PublicationGateVerification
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
	printInterruptedHandoffWarning(options.Output, options.Recovery, string(options.ProjectConfig.Roles.Implement.Harness))
	position := recoveryEntryPosition(options.Recovery)
	loop := newImplementLoop(options, run, position)
	iterations, final, nits, gateVerification, err := loop.run(ctx)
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
