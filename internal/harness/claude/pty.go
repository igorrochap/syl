package claude

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/creack/pty"
	"github.com/igorrochap/syl/internal/harness"
	"github.com/igorrochap/syl/internal/harness/claude/transcript"
)

const (
	claudeIdleEscape       = "\x1b]9;Claude is waiting for your input"
	verdictMarker          = "VERDICT:"
	questionStartMarker    = "QUESTION:\n"
	questionEndMarker      = "\nEND QUESTION"
	terminalTailLimit      = 2048
	defaultPollInterval    = 250 * time.Millisecond
	defaultStallWindow     = 3 * time.Minute
	defaultNoProgressLimit = 15 * time.Minute
	defaultTerminateWait   = 2 * time.Second
)

// PTYAdapter drives Claude Code sessions through a pseudo-terminal.
type PTYAdapter struct {
	command         string
	projectRoot     string
	homeDir         string
	configDir       string
	pollInterval    time.Duration
	stallWindow     time.Duration
	noProgressLimit time.Duration
	terminateWait   time.Duration
}

type transcriptStartMode int

type sessionParams struct {
	transcript         transcript.Reader
	transcriptPath     string
	sessionID          string
	subagentSizes      map[string]int64
	subagentStartState subagentStartState
	subagentIDs        map[string]string
	seenEntries        int
	completion         harness.CompletionSignal
}

type ptyStream struct {
	stream    processStream
	sessionID string
}

const (
	transcriptStartFresh transcriptStartMode = iota
	transcriptStartResume
)

var _ harness.Adapter = (*PTYAdapter)(nil)
var _ harness.SessionStream = ptyStream{}

// New returns a Claude Code adapter that runs terminal sessions and reads their transcripts.
func New(projectRoot, configDir string) *PTYAdapter {
	return &PTYAdapter{
		command:         "claude",
		projectRoot:     projectRoot,
		configDir:       configDir,
		pollInterval:    defaultPollInterval,
		stallWindow:     defaultStallWindow,
		noProgressLimit: defaultNoProgressLimit,
		terminateWait:   defaultTerminateWait,
	}
}

func (a *PTYAdapter) Run(ctx context.Context, request harness.Request) (harness.Stream, error) {
	if err := checkNotChildSession(); err != nil {
		return nil, err
	}
	sessionID, err := newSessionID()
	if err != nil {
		return nil, err
	}
	args, err := ptyRunArgs(sessionID, request)
	if err != nil {
		return nil, err
	}
	return a.start(ctx, sessionID, args, transcriptStartFresh, request.Completion)
}

func (a *PTYAdapter) Resume(
	ctx context.Context,
	sessionID string,
	request harness.Request,
) (harness.Stream, error) {
	if err := checkNotChildSession(); err != nil {
		return nil, err
	}
	args, err := ptyResumeArgs(sessionID, request)
	if err != nil {
		return nil, err
	}
	return a.start(ctx, sessionID, args, transcriptStartResume, request.Completion)
}

func (a *PTYAdapter) Attach(ctx context.Context, request harness.Request) error {
	return a.attach(ctx, request)
}

func (a *PTYAdapter) start(
	ctx context.Context,
	sessionID string,
	args []string,
	mode transcriptStartMode,
	completion harness.CompletionSignal,
) (harness.Stream, error) {
	reader := transcript.New(a.homeDir, a.configDir)
	transcriptPath, err := reader.Find(a.projectRoot, sessionID)
	if err != nil {
		return nil, fmt.Errorf("find Claude transcript: %w", err)
	}
	transcriptPath, err = filepath.Abs(transcriptPath)
	if err != nil {
		return nil, fmt.Errorf("resolve Claude transcript path: %w", err)
	}
	seenEntries, subagentIDs, err := resumedTranscriptState(reader, transcriptPath, mode)
	if err != nil {
		return nil, err
	}
	subagentStartState, err := snapshotSubagents(reader, a.projectRoot, sessionID)
	if err != nil {
		return nil, fmt.Errorf("read Claude subagent transcripts before start: %w", err)
	}
	session := sessionParams{
		transcript:         reader,
		transcriptPath:     transcriptPath,
		sessionID:          sessionID,
		subagentSizes:      subagentStartState.sizes,
		subagentStartState: subagentStartState,
		subagentIDs:        subagentIDs,
		seenEntries:        seenEntries,
		completion:         completion,
	}
	command := a.command
	if command == "" {
		command = "claude"
	}
	process := exec.Command(command, args...)
	if a.projectRoot != "" {
		process.Dir = a.projectRoot
	}
	terminal, err := pty.Start(process)
	if err != nil {
		return nil, fmt.Errorf("start Claude Code in pty: %w", err)
	}

	events := make(chan harness.Event)
	done := make(chan error, 1)
	go a.runSession(
		ctx,
		process,
		terminal,
		session,
		events,
		done,
	)
	return ptyStream{
		stream:    processStream{events: events, done: done},
		sessionID: sessionID,
	}, nil
}

func resumedTranscriptState(
	reader transcript.Reader,
	transcriptPath string,
	mode transcriptStartMode,
) (int, map[string]string, error) {
	subagentIDs := make(map[string]string)
	if mode != transcriptStartResume {
		return 0, subagentIDs, nil
	}
	entries, err := reader.Read(transcriptPath)
	if err != nil {
		return 0, nil, fmt.Errorf("read Claude transcript before resume: %w", err)
	}
	for _, entry := range entries {
		if agentID, toolUseID := transcriptSubagentLink(entry.Raw); agentID != "" && toolUseID != "" {
			subagentIDs[agentID] = toolUseID
		}
	}
	return len(entries), subagentIDs, nil
}

func (s ptyStream) Events() <-chan harness.Event { return s.stream.Events() }

func (s ptyStream) Wait() error { return s.stream.Wait() }

func (s ptyStream) SessionID() string { return s.sessionID }

// SessionTranscriptPath returns the expected Claude transcript path for a session.
func (a *PTYAdapter) SessionTranscriptPath(sessionID string) string {
	path, err := transcript.New(a.homeDir, a.configDir).Find(a.projectRoot, sessionID)
	if err != nil {
		return ""
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	return absolute
}

func (a *PTYAdapter) runSession(
	ctx context.Context,
	process *exec.Cmd,
	terminal *os.File,
	session sessionParams,
	events chan<- harness.Event,
	done chan<- error,
) {
	defer close(events)
	defer terminal.Close()

	processDone := make(chan error, 1)
	go func() {
		processDone <- process.Wait()
	}()
	idleSignals := make(chan struct{}, 1)
	terminalOutputDone := make(chan struct{})
	output := &terminalOutput{}
	go func() {
		defer close(terminalOutputDone)
		watchClaudeTerminal(terminal, idleSignals, output)
	}()

	events <- harness.Event{Type: harness.EventSession, SessionID: session.sessionID}
	processExited, monitorErr := a.monitorSession(
		ctx,
		session,
		events,
		idleSignals,
		terminalOutputDone,
		processDone,
		output,
	)
	if !processExited {
		if err := terminateProcess(process, processDone, a.terminateWait); err != nil {
			monitorErr = errors.Join(monitorErr, err)
		}
	}
	done <- monitorErr
}

func (a *PTYAdapter) monitorSession(
	ctx context.Context,
	session sessionParams,
	events chan<- harness.Event,
	idleSignals <-chan struct{},
	terminalOutputDone <-chan struct{},
	processDone <-chan error,
	output *terminalOutput,
) (bool, error) {
	pollInterval, stallWindow, noProgressLimit := a.sessionTiming()
	poll := time.NewTicker(pollInterval)
	defer poll.Stop()
	noProgress := time.NewTimer(noProgressLimit)
	defer noProgress.Stop()
	transcripts := transcriptMonitor{
		reader:      session.transcript,
		path:        session.transcriptPath,
		projectRoot: a.projectRoot,
		sessionID:   session.sessionID,
		readState: func() (SessionState, error) {
			return a.ReadSessionStateSince(session.sessionID, session.seenEntries)
		},
		subagentSizes:       session.subagentSizes,
		subagentSeenEntries: make(map[string]int),
		subagentIDs:         session.subagentIDs,
		finishedSubagents:   make(map[string]bool),
		subagentStartState:  session.subagentStartState,
		output:              output,
		events:              events,
		resetNoProgressTimer: func() {
			resetTimer(noProgress, noProgressLimit)
		},
		stallWindow:        stallWindow,
		seenEntries:        session.seenEntries,
		completion:         session.completion,
		startupTrustPrompt: true,
	}
	signals := sessionMonitorSignals{
		poll:               poll.C,
		idle:               idleSignals,
		terminalOutputDone: terminalOutputDone,
		processDone:        processDone,
		noProgress:         noProgress.C,
	}

	for {
		outcome := waitForSessionSignal(ctx, signals, pollInterval, &transcripts)
		if outcome.finished {
			return outcome.processExited, outcome.err
		}
	}
}

type sessionMonitorSignals struct {
	poll               <-chan time.Time
	idle               <-chan struct{}
	terminalOutputDone <-chan struct{}
	processDone        <-chan error
	noProgress         <-chan time.Time
}

type sessionMonitorOutcome struct {
	finished      bool
	processExited bool
	err           error
}

func waitForSessionSignal(
	ctx context.Context,
	signals sessionMonitorSignals,
	pollInterval time.Duration,
	transcripts *transcriptMonitor,
) sessionMonitorOutcome {
	select {
	case <-ctx.Done():
		return sessionMonitorOutcome{finished: true, err: ctx.Err()}
	case waitErr := <-signals.processDone:
		return checkExitedProcess(waitErr, signals.terminalOutputDone, pollInterval, transcripts)
	case <-signals.poll:
		return completionOutcome(transcripts.checkCompletion())
	case <-signals.idle:
		return completionOutcome(transcripts.checkCompletion())
	case <-signals.noProgress:
		return completionOutcome(transcripts.checkNoProgressLimit())
	}
}

func completionOutcome(finished bool, err error) sessionMonitorOutcome {
	return sessionMonitorOutcome{finished: finished, err: err}
}

func checkExitedProcess(
	waitErr error,
	terminalOutputDone <-chan struct{},
	pollInterval time.Duration,
	transcripts *transcriptMonitor,
) sessionMonitorOutcome {
	select {
	case <-terminalOutputDone:
	case <-time.After(pollInterval):
	}
	return sessionMonitorOutcome{finished: true, processExited: true, err: transcripts.checkProcessExit(waitErr)}
}

func (a *PTYAdapter) sessionTiming() (time.Duration, time.Duration, time.Duration) {
	pollInterval := a.pollInterval
	if pollInterval <= 0 {
		pollInterval = defaultPollInterval
	}
	noProgressLimit := a.noProgressLimit
	if noProgressLimit <= 0 {
		noProgressLimit = defaultNoProgressLimit
	}
	stallWindow := a.stallWindow
	if stallWindow <= 0 {
		stallWindow = defaultStallWindow
	}
	return pollInterval, stallWindow, noProgressLimit
}

func ptyRunArgs(sessionID string, request harness.Request) ([]string, error) {
	effort, err := claudeEffortFlag(request.Effort)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(request.Model) == "" {
		return nil, errors.New("Claude Code model is required")
	}
	if strings.TrimSpace(request.Prompt) == "" {
		return nil, errors.New("Claude Code prompt is required")
	}
	args := []string{"--session-id", sessionID}
	args = append(args, basePTYArgs(request)...)
	return append(args,
		"--model", request.Model,
		"--effort", effort,
		request.Prompt,
	), nil
}

func ptyResumeArgs(sessionID string, request harness.Request) ([]string, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, errors.New("cannot resume Claude Code session without a session id")
	}
	if strings.TrimSpace(request.Prompt) == "" {
		return nil, errors.New("cannot resume Claude Code session without a prompt")
	}
	args := []string{"--resume", sessionID}
	args = append(args, basePTYArgs(request)...)
	return append(args, request.Prompt), nil
}

func basePTYArgs(request harness.Request) []string {
	args := []string{"--permission-mode", "bypassPermissions"}
	if !request.MCP {
		args = append(args, "--strict-mcp-config")
	}
	return args
}

func checkNotChildSession() error {
	if _, childSession := os.LookupEnv("CLAUDE_CODE_CHILD_SESSION"); !childSession {
		return nil
	}
	return errors.New("cannot run Claude Code from another Claude Code session; run syl from a terminal")
}

func newSessionID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", fmt.Errorf("generate Claude Code session id: %w", err)
	}
	value[6] = (value[6] & 0x0f) | 0x40
	value[8] = (value[8] & 0x3f) | 0x80
	return fmt.Sprintf(
		"%x-%x-%x-%x-%x",
		value[0:4],
		value[4:6],
		value[6:8],
		value[8:10],
		value[10:16],
	), nil
}

func terminateProcess(
	process *exec.Cmd,
	processDone <-chan error,
	wait time.Duration,
) error {
	if err := process.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("stop Claude Code pty session: %w", err)
	}
	select {
	case <-processDone:
		return nil
	case <-time.After(wait):
	}
	if err := process.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("kill Claude Code pty session: %w", err)
	}
	<-processDone
	return nil
}

func resetTimer(timer *time.Timer, duration time.Duration) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	timer.Reset(duration)
}
