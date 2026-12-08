package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/igorrochap/syl/internal/orchestration"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/spf13/cobra"
)

const implementRoleName = "implement"
const reviewRoleName = "review"

type recoverySearch struct {
	ctx           context.Context
	ticketRef     string
	localHost     string
	force         bool
	reader        *runrecord.Reader
	git           func(string) orchestration.GitRunner
	recoveredRuns map[string]string
}

func (a *App) recoverCommand() *cobra.Command {
	var force bool
	command := &cobra.Command{
		Use:   "recover <ticket>",
		Short: "continue a broken implement Run in a new Run",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			projectConfig, issueTracker, ticket, err := a.resolveImplementTarget(cmd.Context(), args, cmd.ErrOrStderr(), false)
			if err != nil {
				return err
			}
			recovery, workRoot, err := findRecoveryPredecessor(cmd.Context(), a.originRoot, "#"+fmt.Sprint(ticket.Number), force, a.gitRunner)
			if err != nil {
				return err
			}
			return a.runImplementLoop(cmd, projectConfig, ticket, issueTracker, nil, workRoot, implementCommandOptions{recovery: recovery})
		},
	}
	command.Flags().BoolVar(&force, "force", false, "assert the Predecessor process is gone")
	return command
}

func findRecoveryPredecessor(ctx context.Context, originRoot, ticketRef string, force bool, git func(string) orchestration.GitRunner) (*orchestration.RecoveryOptions, string, error) {
	reader := runrecord.NewReader(nil)
	runDirs, err := reader.Directories(originRoot)
	if err != nil {
		return nil, "", fmt.Errorf("find Run to recover: %w", err)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(runDirs)))
	records, recoveredRuns := readRecoveryRecords(reader, runDirs)
	localHost, err := os.Hostname()
	if err != nil {
		return nil, "", fmt.Errorf("identify local host for Recovery eligibility: %w", err)
	}
	search := recoverySearch{
		ctx: ctx, ticketRef: ticketRef, localHost: localHost, force: force,
		reader: reader, git: git, recoveredRuns: recoveredRuns,
	}
	return latestRecoveryCandidate(records, search)
}

func readRecoveryRecords(reader *runrecord.Reader, runDirs []string) ([]runrecord.Record, map[string]string) {
	recoveredRuns := make(map[string]string)
	records := make([]runrecord.Record, 0, len(runDirs))
	for _, runDir := range runDirs {
		record, readErr := reader.Read(runDir)
		if readErr != nil {
			continue
		}
		records = append(records, record)
		if record.Metadata.Predecessor != "" {
			recoveredRuns[record.Metadata.Predecessor] = filepath.Base(record.Directory)
		}
	}
	return records, recoveredRuns
}

func latestRecoveryCandidate(records []runrecord.Record, search recoverySearch) (*orchestration.RecoveryOptions, string, error) {
	for _, record := range records {
		if !matchesRecoveryTicket(record, search.ticketRef) || !record.HasState {
			continue
		}
		return recoveryCandidate(record, search)
	}
	return nil, "", errors.New("no recoverable implement Run found for this ticket; check the ticket number and Run history")
}

func recoveryCandidate(record runrecord.Record, search recoverySearch) (*orchestration.RecoveryOptions, string, error) {
	predecessor := filepath.Base(record.Directory)
	if recoveryID := search.recoveredRuns[predecessor]; recoveryID != "" {
		return nil, "", fmt.Errorf("Run %s already has Recovery %s; recover the Recovery instead", predecessor, recoveryID)
	}
	if record.Metadata.Kind != runrecord.Implement {
		return nil, "", fmt.Errorf("Run %s is kind %s; re-run `syl review` for review Runs", predecessor, record.Metadata.Kind)
	}
	if err := eligibleRecoveryStatus(record, search); err != nil {
		return nil, "", fmt.Errorf("Run %s: %w", predecessor, err)
	}
	if record.State.Iteration < 1 || lastRunActivity(record) != runrecord.Implementing {
		return nil, "", fmt.Errorf("Run %s stopped outside an interrupted implement turn and cannot be recovered; use `syl implement` to start a new Run for this ticket", predecessor)
	}
	if err := checkRecoveryWorkRoot(search.ctx, record, search.git); err != nil {
		return nil, "", err
	}
	recovery, ok := recoveryOptionsFromRecord(record)
	if !ok {
		return nil, "", fmt.Errorf("Run %s has no recorded implement session at iteration %d; use `syl implement` to start a new Run for this ticket", predecessor, record.State.Iteration)
	}
	return recovery, record.Metadata.WorkRoot, nil
}

func recoveryOptionsFromRecord(record runrecord.Record) (*orchestration.RecoveryOptions, bool) {
	implementSession, ok := recoverySession(record, implementRoleName, record.State.Iteration)
	if !ok {
		return nil, false
	}
	recovery := &orchestration.RecoveryOptions{
		Predecessor: filepath.Base(record.Directory), Iteration: record.State.Iteration,
		ImplementSession: implementSession.SessionID, Branch: record.Metadata.Branch,
		BranchPoint: record.Metadata.BranchPoint,
	}
	if record.State.Iteration > 1 {
		recovery.Findings = record.Verdicts[record.State.Iteration-1].Findings
		if session, ok := recoverySession(record, reviewRoleName, record.State.Iteration-1); ok {
			recovery.ReviewerSession = session.SessionID
		}
	}
	return recovery, true
}

func eligibleRecoveryStatus(record runrecord.Record, search recoverySearch) error {
	switch record.State.Status {
	case runrecord.Failed, runrecord.Cancelled:
		return nil
	case runrecord.Running:
		if search.force {
			return nil
		}
		state := record.State
		if search.reader.AppearsRunning(state, "", search.localHost) {
			return fmt.Errorf("appears running on host %s with pid %d; confirm it is gone and retry with --force", state.Hostname, state.PID)
		}
		return nil
	default:
		if record.State.Status == runrecord.Exhausted {
			return errors.New("status is exhausted and is not recoverable; raise the iteration limit separately")
		}
		if record.State.Status == runrecord.Approved {
			return errors.New("status is approved and is not recoverable; use the manual publication commands in the Run output if publication failed")
		}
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

func matchesRecoveryTicket(record runrecord.Record, ticketRef string) bool {
	if record.Metadata.TicketRef != "" {
		return record.Metadata.TicketRef == ticketRef
	}
	return record.State.TicketRef == ticketRef
}

func lastRunActivity(record runrecord.Record) runrecord.Activity {
	for index := len(record.Activities) - 1; index >= 0; index-- {
		if event := record.Activities[index]; event.Type == runrecord.ActivityStart && event.Start != nil && event.Start.ParentSpanID == "" {
			return event.Start.Activity
		}
	}
	return record.State.Activity
}
