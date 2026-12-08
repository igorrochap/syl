package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/igorrochap/syl/internal/orchestration"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/spf13/cobra"
)

const implementRoleName = "implement"
const reviewRoleName = "review"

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
			recovery, workRoot, err := findRecoveryPredecessor(a.originRoot, "#"+fmt.Sprint(ticket.Number), force)
			if err != nil {
				return err
			}
			return a.runImplementLoop(cmd, projectConfig, ticket, issueTracker, nil, workRoot, implementCommandOptions{recovery: recovery})
		},
	}
	command.Flags().BoolVar(&force, "force", false, "assert the Predecessor process is gone")
	return command
}

func findRecoveryPredecessor(originRoot, ticketRef string, force bool) (*orchestration.RecoveryOptions, string, error) {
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
	return latestRecoveryCandidate(records, recoveredRuns, ticketRef, localHost, force, reader)
}

func readRecoveryRecords(reader *runrecord.Reader, runDirs []string) ([]runrecord.Record, map[string]bool) {
	recoveredRuns := make(map[string]bool)
	records := make([]runrecord.Record, 0, len(runDirs))
	for _, runDir := range runDirs {
		record, readErr := reader.Read(runDir)
		if readErr != nil {
			continue
		}
		records = append(records, record)
		if record.Metadata.Predecessor != "" {
			recoveredRuns[record.Metadata.Predecessor] = true
		}
	}
	return records, recoveredRuns
}

func latestRecoveryCandidate(records []runrecord.Record, recoveredRuns map[string]bool, ticketRef, localHost string, force bool, reader *runrecord.Reader) (*orchestration.RecoveryOptions, string, error) {
	for _, record := range records {
		if recoveredRuns[filepath.Base(record.Directory)] {
			continue
		}
		recovery, ok := recoveryOptionsFromRecord(record, ticketRef, localHost, force, reader)
		if !ok {
			continue
		}
		return recovery, record.Metadata.WorkRoot, nil
	}
	return nil, "", errors.New("no recoverable implement Run found for this ticket")
}

func recoveryOptionsFromRecord(record runrecord.Record, ticketRef, localHost string, force bool, reader *runrecord.Reader) (*orchestration.RecoveryOptions, bool) {
	if !eligibleRecoveryRecord(record, ticketRef, localHost, force, reader) {
		return nil, false
	}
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

func eligibleRecoveryRecord(record runrecord.Record, ticketRef, localHost string, force bool, reader *runrecord.Reader) bool {
	if record.Metadata.Kind != runrecord.Implement || !matchesRecoveryTicket(record, ticketRef) || !record.HasState {
		return false
	}
	if record.State.Iteration < 1 || lastRunActivity(record) != runrecord.Implementing {
		return false
	}
	switch record.State.Status {
	case runrecord.Failed, runrecord.Cancelled:
		return true
	case runrecord.Running:
		if force {
			return true
		}
		return reader.ObserveStatus(record.Directory, "", localHost) == runrecord.ObservedInterrupted
	default:
		return false
	}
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
