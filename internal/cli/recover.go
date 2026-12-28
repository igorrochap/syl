package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/orchestration"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/tracker"
	"github.com/spf13/cobra"
)

const implementRoleName = "implement"
const reviewRoleName = "review"

type recoverySearch struct {
	ctx       context.Context
	selection recoverySelection
	records   []runrecord.Record
	localHost string
	force     bool
	reader    *runrecord.Reader
	git       func(string) orchestration.GitRunner
}

type recoverySelection struct {
	ticketRef string
	runID     string
	hasRunID  bool
}

type recoveryTarget struct {
	recovery  *orchestration.RecoveryOptions
	workRoot  string
	ticketRef string
}

func (a *App) recoverCommand() *cobra.Command {
	var force bool
	var runID string
	command := &cobra.Command{
		Use:   "recover [ticket]",
		Short: "continue a broken implement Run in a new Run",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validateRecoveryFlags(cmd, args); err != nil {
				return err
			}
			projectConfig, err := a.loadProjectConfig(cmd.Context(), cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			issueTracker, ticket, ticketRef, err := a.resolveRecoveryTicket(cmd.Context(), projectConfig, args)
			if err != nil {
				return err
			}
			target, err := findRecoveryPredecessor(cmd.Context(), a.originRoot, recoverySelection{ticketRef: ticketRef, runID: runID, hasRunID: cmd.Flags().Changed("run")}, force, a.gitRunner)
			if err != nil {
				return err
			}
			if recoveryStartsBeyondIterationLimit(target.recovery, projectConfig.Loop.MaxIterations) {
				return fmt.Errorf("recovery would start iteration %d beyond the configured iteration limit (%d)", target.recovery.Iteration, projectConfig.Loop.MaxIterations)
			}
			issueTracker, ticket, err = a.resolveSelectedRecoveryTicket(cmd.Context(), projectConfig, issueTracker, ticket, target.ticketRef)
			if err != nil {
				return err
			}
			return a.runImplementLoop(cmd, projectConfig, ticket, issueTracker, nil, target.workRoot, implementCommandOptions{recovery: target.recovery})
		},
	}
	command.Flags().BoolVar(&force, "force", false, "assert the Predecessor process is gone")
	command.Flags().StringVar(&runID, "run", "", "recover this Run ID exactly")
	return command
}

func recoveryStartsBeyondIterationLimit(recovery *orchestration.RecoveryOptions, maxIterations int) bool {
	return recovery != nil && recovery.InterruptedHandoff && recovery.Iteration > maxIterations
}

func validateRecoveryFlags(cmd *cobra.Command, args []string) error {
	if !cmd.Flags().Changed("run") {
		return nil
	}
	if len(args) > 0 {
		return errors.New("--run cannot be used with a ticket")
	}
	return nil
}

func (a *App) resolveRecoveryTicket(ctx context.Context, projectConfig config.Config, args []string) (tracker.Tracker, tracker.Ticket, string, error) {
	if len(args) == 0 {
		return nil, tracker.Ticket{}, "", nil
	}
	issueTracker, err := a.newIssueTracker(projectConfig)
	if err != nil {
		return nil, tracker.Ticket{}, "", err
	}
	ticket, err := issueTracker.Resolve(ctx, args[0])
	if err != nil {
		return nil, tracker.Ticket{}, "", err
	}
	return issueTracker, ticket, canonicalIssueReference(fmt.Sprint(ticket.Number)), nil
}

func (a *App) resolveSelectedRecoveryTicket(ctx context.Context, projectConfig config.Config, issueTracker tracker.Tracker, ticket tracker.Ticket, ticketRef string) (tracker.Tracker, tracker.Ticket, error) {
	if issueTracker != nil {
		return issueTracker, ticket, nil
	}
	issueTracker, err := a.newIssueTracker(projectConfig)
	if err != nil {
		return nil, tracker.Ticket{}, err
	}
	ticket, err = issueTracker.Resolve(ctx, ticketRef)
	if err != nil {
		return nil, tracker.Ticket{}, err
	}
	return issueTracker, ticket, nil
}

func findRecoveryPredecessor(ctx context.Context, originRoot string, selection recoverySelection, force bool, git func(string) orchestration.GitRunner) (recoveryTarget, error) {
	reader := runrecord.NewReader(nil)
	runDirs, err := reader.Directories(originRoot)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return recoveryTarget{}, fmt.Errorf("find Run to recover: %w", err)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(runDirs)))
	records := readRecoveryRecords(reader, runDirs)
	localHost, err := os.Hostname()
	if err != nil {
		return recoveryTarget{}, fmt.Errorf("identify local host for Recovery eligibility: %w", err)
	}
	search := recoverySearch{
		ctx: ctx, selection: selection, localHost: localHost, force: force,
		records: records, reader: reader, git: git,
	}
	return selectRecoveryCandidate(records, search)
}

func readRecoveryRecords(reader *runrecord.Reader, runDirs []string) []runrecord.Record {
	records := make([]runrecord.Record, 0, len(runDirs))
	for _, runDir := range runDirs {
		record, readErr := reader.Read(runDir)
		if readErr != nil {
			continue
		}
		records = append(records, record)
	}
	return records
}

func selectRecoveryCandidate(records []runrecord.Record, search recoverySearch) (recoveryTarget, error) {
	if search.selection.hasRunID {
		return selectRunID(records, search)
	}
	if search.selection.ticketRef == "" {
		return selectProjectRun(records, search)
	}
	return selectTicketRun(records, search)
}

func selectRunID(records []runrecord.Record, search recoverySearch) (recoveryTarget, error) {
	for _, record := range records {
		if filepath.Base(record.Directory) == search.selection.runID {
			return selectedRecoveryCandidate(record, search)
		}
	}
	return recoveryTarget{}, fmt.Errorf("Run %s not found", search.selection.runID)
}

func selectProjectRun(records []runrecord.Record, search recoverySearch) (recoveryTarget, error) {
	for _, record := range records {
		if record.Metadata.Kind != runrecord.Implement || !record.HasState {
			continue
		}
		if runrecord.RecoveryForRun(search.records, record) != "" || eligibleRecoveryStatus(record, search) != nil {
			continue
		}
		return selectedRecoveryCandidate(record, search)
	}
	return recoveryTarget{}, errors.New("no recoverable implement Run exists in this Project")
}

func selectTicketRun(records []runrecord.Record, search recoverySearch) (recoveryTarget, error) {
	for _, record := range records {
		if record.Metadata.Kind != runrecord.Implement || !runrecord.MatchesTicketReference(record, search.selection.ticketRef) {
			continue
		}
		return selectedRecoveryCandidate(record, search)
	}
	return recoveryTarget{}, errors.New("no recoverable implement Run found for this ticket; check the ticket number and Run history")
}

func selectedRecoveryCandidate(record runrecord.Record, search recoverySearch) (recoveryTarget, error) {
	recovery, workRoot, err := recoveryCandidate(record, search)
	if err != nil {
		return recoveryTarget{}, err
	}
	ticketRef := record.Metadata.TicketRef
	if ticketRef == "" {
		ticketRef = record.State.TicketRef
	}
	if ticketRef == "" {
		return recoveryTarget{}, fmt.Errorf("Run %s has no ticket reference", filepath.Base(record.Directory))
	}
	return recoveryTarget{recovery: recovery, workRoot: workRoot, ticketRef: canonicalIssueReference(ticketRef)}, nil
}

func recoveryCandidate(record runrecord.Record, search recoverySearch) (*orchestration.RecoveryOptions, string, error) {
	predecessor := filepath.Base(record.Directory)
	if err := validateRecoveryCandidate(record, search, predecessor); err != nil {
		return nil, "", err
	}
	recovery, ok := recoveryOptionsFromRecord(record)
	if !ok {
		return nil, "", fmt.Errorf("Run %s has no recorded implement session at iteration %d; use `syl implement` to start a new Run for this ticket", predecessor, record.State.Iteration)
	}
	return recovery, record.Metadata.WorkRoot, nil
}

func validateRecoveryCandidate(record runrecord.Record, search recoverySearch, predecessor string) error {
	if !record.HasState {
		return fmt.Errorf("Run %s has no recorded status and cannot be recovered", predecessor)
	}
	if recoveryID := runrecord.RecoveryForRun(search.records, record); recoveryID != "" {
		return fmt.Errorf("Run %s already has Recovery %s; recover the Recovery instead", predecessor, recoveryID)
	}
	if record.Metadata.Kind != runrecord.Implement {
		return fmt.Errorf("Run %s is kind %s; re-run `syl review` for review Runs", predecessor, record.Metadata.Kind)
	}
	if err := eligibleRecoveryStatus(record, search); err != nil {
		return fmt.Errorf("Run %s: %w", predecessor, err)
	}
	activity := lastRunActivity(record)
	preparationInterrupted := activity == runrecord.Preparing && record.State.Iteration == 0
	if (!preparationInterrupted && record.State.Iteration < 1) || !recoverableActivity(activity) {
		return fmt.Errorf("Run %s stopped outside a recoverable loop Activity and cannot be recovered; use `syl implement` to start a new Run for this ticket", predecessor)
	}
	if err := checkRecoveryWorkRoot(search.ctx, record, search.git); err != nil {
		return err
	}
	return nil
}

func recoveryOptionsFromRecord(record runrecord.Record) (*orchestration.RecoveryOptions, bool) {
	recordedActivity := lastRunActivity(record)
	activity := recoveryRoleActivity(recordedActivity, record)
	implementSession, hasImplementSession := recoverySession(record, implementRoleName, record.State.Iteration)
	interruptedHandoff := recordedActivity == runrecord.HandingOff
	iteration := record.State.Iteration
	if interruptedHandoff {
		iteration++
		activity = runrecord.Implementing
	}
	recoveryActivity := recordedActivity
	if interruptedHandoff {
		recoveryActivity = activity
	}
	needsImplementSession := activity == runrecord.Implementing || activity == runrecord.Gating || activity == runrecord.Reviewing
	if needsImplementSession && !hasImplementSession {
		return nil, false
	}
	recovery := &orchestration.RecoveryOptions{
		Predecessor: filepath.Base(record.Directory), Iteration: iteration,
		Activity: recoveryActivity, ImplementSession: implementSession.SessionID,
		ImplementHarness: record.Metadata.ImplementerHarness, Branch: record.Metadata.Branch,
		BranchPoint:        record.Metadata.BranchPoint,
		InterruptedHandoff: interruptedHandoff,
	}
	if !setRecoveryPublicationContext(record, recovery, recordedActivity, activity) {
		return nil, false
	}
	setRecoveryActivityContext(record, recovery, recordedActivity, activity)
	return recovery, true
}

func setRecoveryPublicationContext(
	record runrecord.Record,
	recovery *orchestration.RecoveryOptions,
	recordedActivity, roleActivity runrecord.Activity,
) bool {
	var hasApprovedPublicationVerdict bool
	recovery.ApprovedVerdict, hasApprovedPublicationVerdict = orchestration.ApprovedPublicationVerdict(record)
	isPublicationRecovery := orchestration.IsPublicationRecoveryActivity(roleActivity)
	hasValidQuestionContext := recoveryQuestionFromRecord(record, recovery, recordedActivity, roleActivity)
	hasValidPublicationContext := !isPublicationRecovery || hasApprovedPublicationVerdict
	if !hasValidQuestionContext || !hasValidPublicationContext {
		return false
	}
	if isPublicationRecovery {
		recovery.EvidenceDirectory = filepath.Join(record.Directory, runrecord.ArtifactName(runrecord.EvidenceDirectory, record.State.Iteration))
		recovery.GateVerification = orchestration.LoadPublicationGateVerification(record, record.State.Iteration)
	}
	return true
}

func setRecoveryActivityContext(
	record runrecord.Record,
	recovery *orchestration.RecoveryOptions,
	recordedActivity, roleActivity runrecord.Activity,
) {
	if recovery.Activity == runrecord.Gating {
		recovery.GateAttempt = orchestration.LatestGateAttempt(record, record.State.Iteration)
	}
	setRecoveryIterationContext(record, recovery, recordedActivity, roleActivity)
}

func setRecoveryIterationContext(
	record runrecord.Record,
	recovery *orchestration.RecoveryOptions,
	recordedActivity, roleActivity runrecord.Activity,
) {
	previousIteration := recovery.Iteration - 1
	if previousIteration < 1 {
		return
	}
	recovery.Findings = record.Verdicts[previousIteration].Findings
	if recordedActivity == runrecord.AwaitingAnswer && roleActivity == runrecord.Reviewing {
		return
	}
	if session, ok := recoverySession(record, reviewRoleName, previousIteration); ok {
		recovery.ReviewerSession = session.SessionID
	}
}

func recoveryRoleActivity(activity runrecord.Activity, record runrecord.Record) runrecord.Activity {
	if activity != runrecord.AwaitingAnswer {
		return activity
	}
	return interruptedRoleActivity(record)
}

func recoveryQuestionFromRecord(
	record runrecord.Record,
	recovery *orchestration.RecoveryOptions,
	recordedActivity, roleActivity runrecord.Activity,
) bool {
	if recordedActivity != runrecord.AwaitingAnswer {
		return true
	}
	recovery.Question = record.State.Question
	switch roleActivity {
	case runrecord.Implementing:
		recovery.QuestionRole = implementRoleName
	case runrecord.Reviewing:
		recovery.QuestionRole = reviewRoleName
		session, ok := recoverySession(record, reviewRoleName, record.State.Iteration)
		if !ok {
			return false
		}
		recovery.ReviewerSession = session.SessionID
	default:
		return false
	}
	return recovery.Question != ""
}

func recoverableActivity(activity runrecord.Activity) bool {
	switch activity {
	case runrecord.Preparing, runrecord.Implementing, runrecord.Gating, runrecord.Reviewing, runrecord.AwaitingAnswer, runrecord.HandingOff:
		return true
	default:
		return orchestration.IsPublicationRecoveryActivity(activity)
	}
}

func interruptedRoleActivity(record runrecord.Record) runrecord.Activity {
	for index := len(record.Activities) - 1; index >= 0; index-- {
		event := record.Activities[index]
		if event.Type != runrecord.ActivityStart || event.Start == nil || event.Start.ParentSpanID != "" {
			continue
		}
		if event.Start.Activity == runrecord.Implementing || event.Start.Activity == runrecord.Reviewing {
			return event.Start.Activity
		}
	}
	return ""
}

func eligibleRecoveryStatus(record runrecord.Record, search recoverySearch) error {
	status := runrecord.ObservedStatus(record.State.Status)
	if record.State.Status == runrecord.Running {
		if search.force {
			return nil
		}
		if search.reader.AppearsRunning(record.State, "", search.localHost) {
			return fmt.Errorf("appears running on host %s with pid %d; confirm it is gone and retry with --force", record.State.Hostname, record.State.PID)
		}
		status = runrecord.ObservedInterrupted
	}
	if runrecord.CanRecoverWithoutForce([]runrecord.Record{record}, record, status) {
		return nil
	}
	switch record.State.Status {
	case runrecord.Exhausted:
		return errors.New("status is exhausted and is not recoverable; raise the iteration limit separately")
	case runrecord.Approved:
		return errors.New("status is approved and is not recoverable; use the manual publication commands in the Run output if publication failed")
	default:
		return fmt.Errorf("status is %s and is not recoverable; only failed, cancelled, or Interrupted Runs can be recovered", record.State.Status)
	}
}

func checkRecoveryWorkRoot(ctx context.Context, record runrecord.Record, git func(string) orchestration.GitRunner) error {
	workRoot := record.Metadata.WorkRoot
	info, err := os.Stat(workRoot)
	if err != nil {
		return fmt.Errorf("predecessor Work root %q does not exist; restore it before recovering: %w", workRoot, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("predecessor Work root %q is not a directory; restore it as a directory before recovering", workRoot)
	}
	branch, err := git(workRoot).Run(ctx, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		return fmt.Errorf("check Predecessor branch in Work root %q: %w; check out recorded branch %q before recovering", workRoot, err, record.Metadata.Branch)
	}
	branch = strings.TrimSpace(branch)
	if branch != record.Metadata.Branch {
		return fmt.Errorf("predecessor Work root %q is on branch %q, expected %q; switch it back before recovering", workRoot, branch, record.Metadata.Branch)
	}
	return nil
}

func recoverySession(record runrecord.Record, role string, iteration int) (runrecord.Session, bool) {
	for index := len(record.Sessions) - 1; index >= 0; index-- {
		session := record.Sessions[index]
		if session.Role == role && session.Iteration == iteration && session.SessionID != "" {
			return session, true
		}
	}
	return runrecord.Session{}, false
}

func lastRunActivity(record runrecord.Record) runrecord.Activity {
	if record.State.Activity != "" {
		return record.State.Activity
	}
	for index := len(record.Activities) - 1; index >= 0; index-- {
		if event := record.Activities[index]; event.Type == runrecord.ActivityStart && event.Start != nil && event.Start.ParentSpanID == "" {
			return event.Start.Activity
		}
	}
	return record.State.Activity
}
