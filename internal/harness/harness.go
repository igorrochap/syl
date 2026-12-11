// Package harness defines the seam between syl roles and agent CLIs.
package harness

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/igorrochap/syl/internal/config"
)

// StalledSessionReportTextLimit bounds the report text included in recovery prompts.
const StalledSessionReportTextLimit = 64 * 1024

// ErrSessionStalled matches a session that reached a Claude session limit.
var ErrSessionStalled = errors.New("session stalled")

// ErrWorkspaceTrustRequired identifies a Harness that cannot start unattended
// until the user reviews and accepts its workspace trust prompt.
var ErrWorkspaceTrustRequired = errors.New("workspace trust required")

var workspaceTrustDiagnosticSignals = [...]string{
	"do you trust the files in this folder",
	"is this a project you created or one you trust",
	"yes, i trust this folder",
	"workspace trust is required",
	"workspace trust required",
	"workspace must be trusted",
	"workspace not trusted",
	"workspace is not trusted",
	"workspace is untrusted",
	"trusted workspace is required",
	"not inside a trusted directory",
	"not in a trusted directory",
	"not a trusted directory",
	"directory must be trusted",
	"directory is not trusted",
	"directory is untrusted",
	"project is not trusted",
	"project is untrusted",
	"folder is not trusted",
}

// WorkspaceTrustRequiredError gives the user the interactive command needed to
// review a Harness workspace trust prompt.
type WorkspaceTrustRequiredError struct {
	Harness  string
	Command  string
	WorkRoot string
}

// NewWorkspaceTrustRequiredError creates an actionable workspace trust error.
func NewWorkspaceTrustRequiredError(harnessName, command, workRoot string) *WorkspaceTrustRequiredError {
	root := strings.TrimSpace(workRoot)
	if root == "" {
		root = "."
	}
	absoluteRoot, err := filepath.Abs(root)
	if err == nil {
		root = absoluteRoot
	}
	return &WorkspaceTrustRequiredError{
		Harness:  harnessName,
		Command:  command,
		WorkRoot: root,
	}
}

func (e *WorkspaceTrustRequiredError) Error() string {
	return fmt.Sprintf(
		"%s requires workspace trust for work root %s. Run `%s` from that directory, "+
			"review the trust prompt, confirm trust if appropriate, then retry the `syl` command.",
		e.Harness,
		e.WorkRoot,
		e.Command,
	)
}

// Is reports whether the error matches ErrWorkspaceTrustRequired.
func (e *WorkspaceTrustRequiredError) Is(target error) bool {
	return target == ErrWorkspaceTrustRequired
}

// IsWorkspaceTrustRequiredDiagnostic reports whether output carries a known
// startup workspace trust prompt or diagnostic from a supported Harness.
func IsWorkspaceTrustRequiredDiagnostic(output string) bool {
	output = strings.ToLower(output)
	for _, signal := range workspaceTrustDiagnosticSignals {
		if strings.Contains(output, signal) {
			return true
		}
	}
	return false
}

// SessionStallLimit names the timer that ended a silent Claude session.
type SessionStallLimit string

const (
	// StallWindowLimit identifies the short window for the known stalled-session pattern.
	StallWindowLimit SessionStallLimit = "stall window"
	// NoProgressLimit identifies the longer cap for all other silent sessions.
	NoProgressLimit SessionStallLimit = "no-progress limit"
)

// SubagentReport contains a finished subagent's final assistant response.
// TooLarge means the report should be read from Path instead of embedded.
type SubagentReport struct {
	Path     string
	Text     string
	TooLarge bool
}

// SessionStalledError reports a Claude session that reached a stall limit.
type SessionStalledError struct {
	SessionID    string
	Limit        SessionStallLimit
	Completion   string
	StateSummary string
	Reports      []SubagentReport
}

func (e *SessionStalledError) Error() string {
	summary := strings.TrimSpace(e.StateSummary)
	if summary == "" {
		summary = "unavailable"
	}
	message := fmt.Sprintf("%s: %s", ErrSessionStalled, e.SessionID)
	if e.Limit != "" {
		message += " after " + string(e.Limit)
	}
	if e.Completion != "" {
		message += " without a " + e.Completion
	}
	return fmt.Sprintf("%s\nSession state:\n%s", message, summary)
}

// Is reports whether the error matches ErrSessionStalled.
func (e *SessionStalledError) Is(target error) bool {
	return target == ErrSessionStalled
}

type EventType string

const (
	// EventAssistantText identifies streamed assistant prose from a Harness.
	EventAssistantText EventType = "assistant_text"
	// EventThinkingText identifies private reasoning text exposed by a Harness adapter.
	EventThinkingText EventType = "thinking_text"
	// EventToolUse identifies a tool call made by a Harness.
	EventToolUse EventType = "tool_use"
	// EventCompaction identifies a session context compaction.
	EventCompaction EventType = "compaction"
	// EventSubagentStarted identifies a newly spawned sub-agent.
	EventSubagentStarted EventType = "subagent_started"
	// EventSubagentFinished identifies a completed sub-agent.
	EventSubagentFinished EventType = "subagent_finished"
	// EventSession identifies the active Harness session.
	EventSession EventType = "session"
	// EventResult identifies the final result from a Harness.
	EventResult EventType = "result"
	// EventRaw identifies unclassified Harness output.
	EventRaw EventType = "raw"
)

type Event struct {
	Type          EventType
	Text          string
	ToolName      string
	ArgumentGist  string
	SubagentID    string
	SubagentLabel string
	SessionID     string
	IsError       bool
	Raw           string
}

// CompletionSignal names the transcript signal a role expects.
type CompletionSignal int

const (
	// CompletionReviewVerdict is the default for existing reviewer callers.
	CompletionReviewVerdict CompletionSignal = iota
	// CompletionTurnEnd accepts an assistant turn ending without a sentinel.
	CompletionTurnEnd
)

func (s CompletionSignal) String() string {
	if s == CompletionTurnEnd {
		return "turn end"
	}
	return "review verdict"
}

type Request struct {
	Completion  CompletionSignal
	Model       string
	Effort      config.Effort
	Prompt      string
	MCP         bool
	SandboxMode config.SandboxMode
}

type Stream interface {
	Events() <-chan Event
	Wait() error
}

// SessionStream exposes a session ID chosen before the harness starts. A
// caller can record the session without recovering its ID from output events.
type SessionStream interface {
	Stream
	SessionID() string
}

// SessionTranscriptPathProvider returns the durable transcript path for a session.
type SessionTranscriptPathProvider interface {
	SessionTranscriptPath(sessionID string) string
}

// SessionTranscriptError includes the durable transcript path in a session failure.
type SessionTranscriptError struct {
	Cause   error
	Path    string
	Details string
}

func (e *SessionTranscriptError) Error() string {
	return fmt.Sprintf("%v\n%s", e.Cause, e.Details)
}

func (e *SessionTranscriptError) Unwrap() error { return e.Cause }

type Adapter interface {
	Run(ctx context.Context, request Request) (Stream, error)
	Resume(ctx context.Context, sessionID string, request Request) (Stream, error)
	Attach(ctx context.Context, request Request) error
	AttachSession(ctx context.Context, sessionID string, request Request) error
}
