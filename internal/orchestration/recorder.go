package orchestration

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/sylhome"
	"github.com/igorrochap/syl/internal/usage"
	"github.com/igorrochap/syl/internal/verdict"
)

// RunRecorder records the domain events that make up a syl Run.
type RunRecorder interface {
	ImplementHandoffPath(iteration int) string
	EvidenceDirectory(iteration int) string
	RecordGateScript(contents []byte, executable bool) (string, error)
	RecordGateAttempt(iteration int, attempt runrecord.GateAttempt) (runrecord.GateAttemptPaths, error)
	RecordNoGate(iteration int) (string, error)
	RecordWorktreeSetupOutput(contents []byte) error
	RecordState(state runrecord.State)
	RecordActivityStart(start runrecord.ActivitySpanStart) error
	RecordActivityEnd(end runrecord.ActivitySpanEnd) error
	AppendSpanTranscript(spanID string, contents []byte) error
	RecordUsage(entry usage.Entry) error
	RecordImplementTurn(iteration int, feed, transcript string) error
	RecordImplementContinuationTurn(iteration, turn int, feed, transcript string) error
	RecordImplementReviewFeed(iteration, turn int, feed string) (string, error)
	RecordFailure(iteration int, role, summary string) error
	RecordReviewDiff(iteration int, diff string) (string, error)
	RecordReviewOutput(iteration int, review ReviewExecution) error
	RecordVerdict(iteration int, reviewVerdict verdict.Verdict) error
	RecordSessions(iteration int, role string, sessionIDs []string) error
	WriteSummary(summary implementSummary) error
	WriteSessions() error
}

type questionAnswerDirectoryProvider interface {
	QuestionAnswerDirectory() string
}

func questionAnswerDirectory(recorder RunRecorder) string {
	provider, ok := recorder.(questionAnswerDirectoryProvider)
	if !ok {
		return ""
	}
	return provider.QuestionAnswerDirectory()
}

// RunSpec describes the metadata and lifecycle settings for a Run.
type RunSpec = runrecord.Spec

func recorderArtifactDir(recorder RunRecorder) string {
	return filepath.Dir(recorder.ImplementHandoffPath(1))
}

type diskRunRecorder struct {
	dir           string
	writer        *runrecord.Writer
	usage         usage.Artifact
	runState      runrecord.State
	warningOutput io.Writer
	marker        *sylhome.LiveRun
	predecessor   string
}

var _ RunRecorder = (*diskRunRecorder)(nil)

// NewDiskRunOpener returns the production Run opener for one origin root.
func NewDiskRunOpener(originRoot string, sylHome sylhome.Dir, warningOutput io.Writer) func(RunSpec) (RunRecorder, error) {
	return func(spec RunSpec) (RunRecorder, error) {
		return openDiskRun(originRoot, sylHome, warningOutput, spec)
	}
}

func resolveRunWorkRoot(workRoot string) (string, error) {
	root, err := filepath.Abs(workRoot)
	if err != nil {
		return "", fmt.Errorf("resolve run work root: %w", err)
	}
	return filepath.Clean(root), nil
}

func openDiskRun(originRoot string, sylHome sylhome.Dir, warningOutput io.Writer, spec RunSpec) (*diskRunRecorder, error) {
	workRoot, err := resolveRunWorkRoot(spec.WorkRoot)
	if err != nil {
		return nil, err
	}
	spec.WorkRoot = workRoot
	writer, err := runrecord.CreateWriter(originRoot, spec, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	recorder := &diskRunRecorder{
		dir:           writer.Directory(),
		writer:        writer,
		usage:         usage.NewArtifact(),
		warningOutput: warningOutput,
		predecessor:   spec.Predecessor,
		runState:      newRunState(spec),
	}
	recorder.RecordState(recorder.runState)
	if err := writer.WriteMetadata(spec); err != nil {
		return nil, recorder.failOpen(err)
	}
	if err := recorder.writeUsage(); err != nil {
		return nil, recorder.failOpen(err)
	}
	recorder.createLiveRunMarker(sylHome, originRoot)
	recorder.removePredecessorMarker(sylHome)
	return recorder, nil
}

func (recorder *diskRunRecorder) failOpen(err error) error {
	failed := recorder.runState
	failed.Status = runrecord.Failed
	failed.Activity = ""
	failed.Question = ""
	ended := time.Now().UTC()
	failed.EndedAt = &ended
	recorder.RecordState(failed)
	return err
}

func (recorder *diskRunRecorder) QuestionAnswerDirectory() string {
	return recorder.dir
}

func (recorder *diskRunRecorder) createLiveRunMarker(sylHome sylhome.Dir, projectRoot string) {
	if sylHome.String() == "" {
		return
	}
	marker, err := sylHome.MarkLive(sylhome.LiveRun{
		ProjectPath: projectRoot,
		RunDir:      recorder.dir,
		TicketRef:   recorder.runState.TicketRef,
		Host:        recorder.runState.Hostname,
		PID:         recorder.runState.PID,
	})
	if err != nil {
		recorder.warn("create live-run marker", err)
		return
	}
	recorder.marker = &marker
}

func (recorder *diskRunRecorder) removePredecessorMarker(sylHome sylhome.Dir) {
	if recorder.predecessor == "" || sylHome.String() == "" {
		return
	}
	predecessorDir := filepath.Join(filepath.Dir(recorder.dir), recorder.predecessor)
	predecessorDir, err := filepath.EvalSymlinks(predecessorDir)
	if err != nil {
		recorder.warn("resolve Recovery Predecessor", err)
		return
	}
	runs, err := sylHome.LiveRuns()
	if err != nil {
		recorder.warn("read live-run markers", err)
		return
	}
	for _, run := range runs {
		markerDir, err := filepath.EvalSymlinks(run.RunDir)
		if err != nil || filepath.Clean(markerDir) != filepath.Clean(predecessorDir) {
			continue
		}
		if err := run.Unmark(); err != nil {
			recorder.warn("remove Predecessor live-run marker", err)
		}
	}
}

func (recorder *diskRunRecorder) RecordState(state runrecord.State) {
	recorder.runState = state
	if err := recorder.writer.WriteState(state); err != nil {
		recorder.warn("write run state", err)
	}
	if state.Status != runrecord.Running {
		recorder.removeLiveRunMarker()
	}
}

func (recorder *diskRunRecorder) RecordActivityStart(start runrecord.ActivitySpanStart) error {
	return recorder.writer.AppendActivityStart(start)
}

func (recorder *diskRunRecorder) RecordActivityEnd(end runrecord.ActivitySpanEnd) error {
	return recorder.writer.AppendActivityEnd(end)
}

func (recorder *diskRunRecorder) AppendSpanTranscript(spanID string, contents []byte) error {
	return recorder.writer.AppendSpanTranscript(spanID, contents)
}

func (recorder *diskRunRecorder) removeLiveRunMarker() {
	if recorder.marker == nil {
		return
	}
	if err := recorder.marker.Unmark(); err != nil {
		recorder.warn("remove live-run marker", err)
		return
	}
	recorder.marker = nil
}

func (recorder *diskRunRecorder) warn(action string, err error) {
	if recorder.warningOutput == nil {
		return
	}
	_, _ = fmt.Fprintf(recorder.warningOutput, "syl: warning: %s: %v\n", action, err)
}

func (recorder *diskRunRecorder) ImplementHandoffPath(iteration int) string {
	return recorder.writer.HandoffPath(iteration)
}

func (recorder *diskRunRecorder) EvidenceDirectory(iteration int) string {
	return recorder.writer.EvidenceDirectory(iteration)
}

func (recorder *diskRunRecorder) RecordGateScript(contents []byte, executable bool) (string, error) {
	mode := os.FileMode(0o644)
	if executable {
		mode = 0o755
	}
	return recorder.writer.WriteGateScript(contents, mode)
}

func (recorder *diskRunRecorder) RecordGateAttempt(iteration int, attempt runrecord.GateAttempt) (runrecord.GateAttemptPaths, error) {
	return recorder.writer.WriteGateAttempt(iteration, attempt)
}

func (recorder *diskRunRecorder) RecordNoGate(iteration int) (string, error) {
	return recorder.writer.WriteNoGate(iteration)
}

func (recorder *diskRunRecorder) RecordWorktreeSetupOutput(contents []byte) error {
	return recorder.writer.WriteWorktreeSetupOutput(contents)
}

func (recorder *diskRunRecorder) RecordImplementTurn(iteration int, feed, transcript string) error {
	return recorder.writer.WriteImplementTurn(iteration, feed, transcript)
}

func (recorder *diskRunRecorder) RecordImplementContinuationTurn(iteration, turn int, feed, transcript string) error {
	return recorder.writer.WriteImplementContinuationTurn(iteration, turn, feed, transcript)
}

func (recorder *diskRunRecorder) RecordImplementReviewFeed(iteration, turn int, feed string) (string, error) {
	return recorder.writer.WriteImplementReviewFeed(iteration, turn, feed)
}

func (recorder *diskRunRecorder) RecordFailure(iteration int, role, summary string) error {
	return recorder.writer.WriteFailure(iteration, role, summary)
}

func (recorder *diskRunRecorder) RecordReviewDiff(iteration int, diff string) (string, error) {
	return recorder.writer.WriteReviewDiff(iteration, diff)
}

func (recorder *diskRunRecorder) RecordReviewOutput(iteration int, review ReviewExecution) error {
	return recorder.writer.WriteReviewOutput(iteration, review.Feed, review.Transcript)
}

func (recorder *diskRunRecorder) RecordVerdict(iteration int, reviewVerdict verdict.Verdict) error {
	return recorder.writer.WriteVerdict(iteration, reviewVerdict)
}

func (recorder *diskRunRecorder) RecordSessions(iteration int, role string, sessionIDs []string) error {
	return recorder.writer.RecordSessions(iteration, role, sessionIDs)
}

func (recorder *diskRunRecorder) WriteSummary(summary implementSummary) error {
	return recorder.writer.WriteSummary(runrecord.SummaryInput{
		Iterations: summary.iterations, RecoveryOf: recorder.predecessor, Final: summary.final, Nits: summary.nits,
		DiffStat: summary.diffStat, WorktreePath: summary.worktreePath,
		ExhaustionReason: summary.exhaustionReason, NitBudgetOverrides: summary.nitBudgetOverrides, PullRequestURL: summary.pullRequestURL,
		PublicationNotice: summary.attachmentNotice, Publication: summary.publication,
	})
}

func (recorder *diskRunRecorder) WriteSessions() error {
	return recorder.writer.WriteSessions()
}

func (recorder *diskRunRecorder) RecordUsage(entry usage.Entry) error {
	if recorder.usage.SchemaVersion == 0 {
		recorder.usage = usage.NewArtifact()
	}
	recorder.usage.Upsert(entry)
	return recorder.writeUsage()
}

func (recorder *diskRunRecorder) writeUsage() error {
	contents, err := usage.MarshalArtifact(recorder.usage)
	if err != nil {
		return err
	}
	return recorder.writer.WriteUsage(contents)
}
