// Package codex adapts the Codex CLI to the harness interface.
//
// Codex discovers project-local skills from .agents/skills when it is started
// in the project root. The adapter rewrites the existing slash-command prompt
// prefix to Codex's native $skill-name form so headless runs trigger the
// discovered skill. It deliberately does not inline SKILL.md: native discovery
// is the same skill-loading path used by interactive Codex and keeps the prompt
// and skill source canonical.
package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/harness"
)

const (
	codexExitFailureMessage           = "Codex exited unsuccessfully"
	workspaceTrustDiagnosticTailLimit = 256
	codexRolloutPollInterval          = 100 * time.Millisecond
	codexRolloutTypePrefixLimit       = 512
)

type Adapter struct {
	command     string
	projectRoot string
	homeDir     string
}

// New returns a Codex adapter rooted at projectRoot with session paths under homeDir.
func New(projectRoot, homeDir string) *Adapter {
	return &Adapter{command: "codex", projectRoot: projectRoot, homeDir: homeDir}
}

var _ harness.Adapter = (*Adapter)(nil)

func (a *Adapter) Run(ctx context.Context, request harness.Request) (harness.Stream, error) {
	args, err := a.runArgs(request)
	if err != nil {
		return nil, err
	}
	return a.start(ctx, args, "")
}

func (a *Adapter) Resume(ctx context.Context, sessionID string, request harness.Request) (harness.Stream, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, errors.New("cannot resume Codex session without a session id")
	}
	settings, err := a.baseArgs(request)
	if err != nil {
		return nil, err
	}
	// Resume accepts sandbox_mode via --config, but rejects --sandbox.
	// --cd is an option of `codex exec`, not of its `resume` subcommand, which
	// rejects it; it must precede the subcommand. The model and effort are
	// repeated because a resumed thread otherwise falls back to Codex's default
	// model.
	args := a.withProjectRoot([]string{"exec"})
	args = append(args, "resume", "--json")
	args = append(args, "--config", `sandbox_mode="`+codexSandboxMode(request.SandboxMode)+`"`)
	args = append(args, settings...)
	args = append(args, sessionID, composePrompt(request.Prompt))
	return a.start(ctx, args, sessionID)
}

func (a *Adapter) Attach(ctx context.Context, request harness.Request) error {
	args, err := a.attachArgs(request)
	if err != nil {
		return err
	}
	return a.runInteractive(ctx, args)
}

// AttachSession hands the terminal to a recorded Codex session.
func (a *Adapter) AttachSession(
	ctx context.Context,
	sessionID string,
	request harness.Request,
) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return errors.New("cannot attach to Codex session without a session id")
	}
	args := []string{"resume", sessionID}
	args = append(args, "--sandbox", codexSandboxMode(request.SandboxMode))
	args = a.withProjectRoot(args)
	return a.runInteractive(ctx, args)
}

func (a *Adapter) runInteractive(ctx context.Context, args []string) error {
	process := exec.CommandContext(ctx, a.executable(), args...)
	if a.projectRoot != "" {
		process.Dir = a.projectRoot
	}
	// Attach is the interactive plan session; the child owns the terminal, so
	// syl must leave its input and output unwrapped and unbuffered.
	process.Stdin = os.Stdin
	process.Stdout = os.Stdout
	process.Stderr = os.Stderr
	if err := process.Run(); err != nil {
		return fmt.Errorf("%s: %w", codexExitFailureMessage, err)
	}
	return nil
}

func (a *Adapter) runArgs(request harness.Request) ([]string, error) {
	args, err := a.baseArgs(request)
	if err != nil {
		return nil, err
	}
	args = append([]string{"exec", "--json", "--sandbox", codexSandboxMode(request.SandboxMode)}, args...)
	args = a.withProjectRoot(args)
	return append(args, composePrompt(request.Prompt)), nil
}

func (a *Adapter) attachArgs(request harness.Request) ([]string, error) {
	args, err := a.baseArgs(request)
	if err != nil {
		return nil, err
	}
	args = append(args, "--sandbox", codexSandboxMode(request.SandboxMode))
	args = a.withProjectRoot(args)
	return append(args, composePrompt(request.Prompt)), nil
}

func (a *Adapter) baseArgs(request harness.Request) ([]string, error) {
	effort, err := codexEffortSetting(request.Effort)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(request.Model) == "" {
		return nil, errors.New("Codex model is required")
	}
	if strings.TrimSpace(request.Prompt) == "" {
		return nil, errors.New("Codex prompt is required")
	}
	return []string{
		"--model", request.Model,
		"--config", `model_reasoning_effort="` + effort + `"`,
	}, nil
}

func codexSandboxMode(mode config.SandboxMode) string {
	usesFullAccess := mode == "" || mode == config.SandboxModeFullAccess
	if usesFullAccess {
		return "danger-full-access"
	}
	return string(mode)
}

func (a *Adapter) withProjectRoot(args []string) []string {
	if a.projectRoot == "" {
		return args
	}
	return append(args, "--cd", a.projectRoot)
}

func (a *Adapter) executable() string {
	if a.command == "" {
		return "codex"
	}
	return a.command
}

// SessionTranscriptPath returns the Codex rollout path when the session is persisted.
func (a *Adapter) SessionTranscriptPath(sessionID string) string {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return ""
	}
	homeDir := strings.TrimSpace(a.homeDir)
	if homeDir == "" {
		return ""
	}
	pattern := filepath.Join(homeDir, ".codex", "sessions", "*", "*", "*", "rollout-*-"+sessionID+".jsonl")
	paths, err := filepath.Glob(pattern)
	if err != nil || len(paths) == 0 {
		return ""
	}
	sort.Strings(paths)
	return paths[0]
}

func (a *Adapter) start(ctx context.Context, args []string, resumedSessionID string) (harness.Stream, error) {
	process := exec.CommandContext(ctx, a.executable(), args...)
	if a.projectRoot != "" {
		process.Dir = a.projectRoot
	}
	stdout, err := process.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("prepare Codex output: %w", err)
	}
	monitor := newCodexProcessMonitor(process)
	process.Stderr = monitor
	if err := process.Start(); err != nil {
		return nil, fmt.Errorf("start Codex: %w", err)
	}

	events := make(chan harness.Event, 16)
	done := make(chan error, 1)
	rolloutPath := a.SessionTranscriptPath(resumedSessionID)
	rolloutOffset := rolloutSize(rolloutPath)
	go a.streamProcess(process, stdout, events, done, monitor, resumedSessionID, rolloutPath, rolloutOffset)

	return processStream{events: events, done: done}, nil
}

func (a *Adapter) streamProcess(
	process *exec.Cmd,
	stdout io.Reader,
	events chan harness.Event,
	done chan error,
	monitor *codexProcessMonitor,
	resumedSessionID string,
	rolloutPath string,
	rolloutOffset int64,
) {
	defer close(events)
	stopRolloutWatch := make(chan struct{})
	rolloutSessions := make(chan string, 1)
	rolloutWatchDone := make(chan struct{})
	go func() {
		defer close(rolloutWatchDone)
		a.watchRolloutCompactions(rolloutSessions, stopRolloutWatch, events, resumedSessionID, rolloutPath, rolloutOffset)
	}()
	streamErr := streamCodexOutput(stdout, events, monitor, func(sessionID string) {
		select {
		case rolloutSessions <- sessionID:
		default:
		}
	})
	waitErr := process.Wait()
	close(stopRolloutWatch)
	<-rolloutWatchDone
	done <- monitor.processError(a.projectRoot, waitErr, streamErr)
}

func streamCodexOutput(stdout io.Reader, events chan<- harness.Event, monitor *codexProcessMonitor, onSession func(string)) error {
	decoder := &codexDecoder{}
	reader := bufio.NewReader(stdout)
	for {
		raw, readErr := reader.ReadString('\n')
		if raw != "" {
			for _, event := range decoder.decodeLine(raw) {
				if event.Type == harness.EventSession && onSession != nil {
					onSession(event.SessionID)
				}
				if monitor.observeEvent(event) {
					continue
				}
				events <- event
			}
		}
		if readErr == nil {
			continue
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
		return fmt.Errorf("read Codex output: %w", readErr)
	}
}

func rolloutSize(path string) int64 {
	if path == "" {
		return 0
	}
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

func (a *Adapter) watchRolloutCompactions(
	sessions <-chan string,
	stop <-chan struct{},
	events chan<- harness.Event,
	initialSessionID string,
	initialPath string,
	initialOffset int64,
) {
	ticker := time.NewTicker(codexRolloutPollInterval)
	defer ticker.Stop()
	sessionID, path, offset := initialSessionID, initialPath, initialOffset
	for {
		select {
		case nextSessionID := <-sessions:
			if sessionID != nextSessionID {
				sessionID = nextSessionID
				path = a.SessionTranscriptPath(sessionID)
				offset = 0
			}
		case <-ticker.C:
			if path == "" {
				path = a.SessionTranscriptPath(sessionID)
			}
			offset = readRolloutCompactions(path, offset, events)
		case <-stop:
			select {
			case nextSessionID := <-sessions:
				if sessionID != nextSessionID {
					sessionID = nextSessionID
					path = a.SessionTranscriptPath(sessionID)
					offset = 0
				}
			default:
			}
			if path == "" {
				path = a.SessionTranscriptPath(sessionID)
			}
			readRolloutCompactions(path, offset, events)
			return
		}
	}
}

func readRolloutCompactions(path string, offset int64, events chan<- harness.Event) int64 {
	if path == "" {
		return offset
	}
	file, err := os.Open(path)
	if err != nil {
		return offset
	}
	// A close error on this read-only scan cannot change decoded rollout events.
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return offset
	}
	if info.Size() < offset {
		offset = 0
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return offset
	}
	reader := bufio.NewReader(file)
	for {
		prefix, lineSize, complete, readErr := readRolloutTypePrefix(reader)
		if complete {
			if rolloutLineIsCompacted(prefix) {
				events <- harness.Event{Type: harness.EventCompaction}
			}
			offset += lineSize
		}
		if readErr != nil {
			return offset
		}
	}
}

// Retain only the rollout header because a compacted record can embed a large history.
func readRolloutTypePrefix(reader *bufio.Reader) ([]byte, int64, bool, error) {
	prefix := make([]byte, 0, codexRolloutTypePrefixLimit)
	var lineSize int64
	for {
		chunk, err := reader.ReadSlice('\n')
		lineSize += int64(len(chunk))
		if len(prefix) < codexRolloutTypePrefixLimit {
			remaining := codexRolloutTypePrefixLimit - len(prefix)
			if len(chunk) > remaining {
				chunk = chunk[:remaining]
			}
			prefix = append(prefix, chunk...)
		}
		if err == nil {
			return prefix, lineSize, true, nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return prefix, lineSize, false, err
		}
	}
}

func rolloutLineIsCompacted(prefix []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(prefix))
	opening, err := decoder.Token()
	if err != nil || opening != json.Delim('{') {
		return false
	}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return false
		}
		if key == "type" {
			value, err := decoder.Token()
			return err == nil && value == "compacted"
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return false
		}
	}
	return false
}

type codexProcessMonitor struct {
	process        *exec.Cmd
	mu             sync.Mutex
	stderr         bytes.Buffer
	diagnosticTail string
	startup        bool
	trustRequired  bool
}

func newCodexProcessMonitor(process *exec.Cmd) *codexProcessMonitor {
	return &codexProcessMonitor{process: process, startup: true}
}

func (m *codexProcessMonitor) Write(value []byte) (int, error) {
	m.mu.Lock()
	written, err := m.stderr.Write(value)
	combined := ""
	trustRequired := false
	if m.startup {
		combined = m.diagnosticTail + string(value)
		trustRequired = !m.trustRequired && harness.IsWorkspaceTrustRequiredDiagnostic(combined)
	}
	if trustRequired {
		m.trustRequired = true
	}
	switch {
	case !m.startup:
		m.diagnosticTail = ""
	case len(combined) > workspaceTrustDiagnosticTailLimit:
		m.diagnosticTail = combined[len(combined)-workspaceTrustDiagnosticTailLimit:]
	default:
		m.diagnosticTail = combined
	}
	m.mu.Unlock()
	if trustRequired && m.process.Process != nil {
		_ = m.process.Process.Kill()
	}
	return written, err
}

func (m *codexProcessMonitor) observeEvent(event harness.Event) bool {
	m.mu.Lock()
	if isWorkspaceTrustEvent(event) && m.startup {
		m.trustRequired = true
		m.mu.Unlock()
		if m.process.Process != nil {
			_ = m.process.Process.Kill()
		}
		return true
	}
	agentOutputStarted := event.Type == harness.EventAssistantText || event.Type == harness.EventToolUse
	if agentOutputStarted {
		m.startup = false
		m.diagnosticTail = ""
	}
	m.mu.Unlock()
	return false
}

func (m *codexProcessMonitor) processError(workRoot string, waitErr, streamErr error) error {
	m.mu.Lock()
	trustRequired := m.trustRequired
	stderr := m.stderr.String()
	m.mu.Unlock()
	if trustRequired {
		return harness.NewWorkspaceTrustRequiredError("Codex", "codex", workRoot)
	}
	if streamErr != nil {
		return streamErr
	}
	if waitErr == nil {
		return nil
	}
	if message := strings.TrimSpace(stderr); message != "" {
		waitErr = fmt.Errorf("%w: %s", waitErr, message)
	}
	return fmt.Errorf("%s: %w", codexExitFailureMessage, waitErr)
}

func isWorkspaceTrustEvent(event harness.Event) bool {
	if event.Type == harness.EventResult && event.IsError {
		return harness.IsWorkspaceTrustRequiredDiagnostic(event.Text)
	}
	if event.Type == harness.EventRaw {
		return harness.IsWorkspaceTrustRequiredDiagnostic(event.Raw)
	}
	return false
}

type processStream struct {
	events <-chan harness.Event
	done   <-chan error
}

func (s processStream) Events() <-chan harness.Event { return s.events }

func (s processStream) Wait() error { return <-s.done }
