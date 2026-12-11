package runrecord

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/igorrochap/syl/internal/atomicfile"
)

const fileName = "run-state.json"

// Status is the lifecycle outcome recorded by a Run.
type Status string

const (
	// Running means the Run has started and has not recorded a final outcome.
	Running Status = "running"
	// Approved means the final review verdict approved the Run.
	Approved Status = "approved"
	// Exhausted means the Run reached an iteration or Gate attempt limit.
	Exhausted Status = "exhausted"
	// Failed means the Run returned an error.
	Failed Status = "failed"
	// Cancelled means the Run's context was cancelled.
	Cancelled Status = "cancelled"
)

// Activity is the work currently being performed by a running Run.
type Activity string

const (
	// Preparing means the Run is creating its initial artifacts.
	Preparing Activity = "preparing"
	// Implementing means the implementer Role is active.
	Implementing Activity = "implementing"
	// HandingOff means the implementer Role is writing a Rollover handoff document.
	HandingOff Activity = "handing-off"
	// Gating means syl is running the branch-point Gates.
	Gating Activity = "gating"
	// Reviewing means the reviewer Role is active.
	Reviewing Activity = "reviewing"
	// AwaitingAnswer means the Run is paused for a user answer.
	AwaitingAnswer Activity = "awaiting-answer"
	// Committing means syl is creating the approved implementation commit.
	Committing Activity = "committing"
	// Pushing means syl is pushing the approved implementation branch.
	Pushing Activity = "pushing"
	// Publishing means syl is opening the pull request for the approved implementation.
	Publishing Activity = "publishing"
)

// Kind identifies the command that created a Run.
type Kind string

const (
	// Implement identifies an implement-and-review Run.
	Implement Kind = "implement"
	// Review identifies a standalone review Run.
	Review Kind = "review"
)

// NitBudgetOverride records an approve Verdict continued as a revision.
type NitBudgetOverride struct {
	Iteration int `json:"iteration"`
	NitCount  int `json:"nit_count"`
	Budget    int `json:"budget"`
}

// String formats an override for Run summaries.
func (override NitBudgetOverride) String() string {
	return fmt.Sprintf("Nit budget override: iteration %d, %d nits (budget %d)", override.Iteration, override.NitCount, override.Budget)
}

// State is the on-disk representation of one Run's current or final state.
type State struct {
	Status             Status              `json:"status"`
	Activity           Activity            `json:"activity,omitempty"`
	Iteration          int                 `json:"iteration"`
	MaxIterations      int                 `json:"max_iterations"`
	Question           string              `json:"question,omitempty"`
	QuestionID         string              `json:"question_id,omitempty"`
	ExhaustionReason   string              `json:"exhaustion_reason,omitempty"`
	NitBudgetOverrides []NitBudgetOverride `json:"nit_budget_overrides,omitempty"`
	PID                int                 `json:"pid"`
	Hostname           string              `json:"hostname"`
	StartedAt          time.Time           `json:"started_at"`
	UpdatedAt          time.Time           `json:"updated_at"`
	EndedAt            *time.Time          `json:"ended_at,omitempty"`
	Kind               Kind                `json:"kind"`
	TicketRef          string              `json:"ticket_ref"`
}

// Path returns the state file path inside a Run directory.
func Path(runDir string) string {
	return filepath.Join(runDir, fileName)
}

// New returns the initial state for a newly created Run.
func New(kind Kind, ticketRef string, iteration, maxIterations int, now time.Time) State {
	hostname, err := os.Hostname()
	if err != nil {
		hostname = ""
	}
	return State{
		Status:        Running,
		Activity:      Preparing,
		Iteration:     iteration,
		MaxIterations: maxIterations,
		PID:           os.Getpid(),
		Hostname:      hostname,
		StartedAt:     now.UTC(),
		UpdatedAt:     now.UTC(),
		Kind:          kind,
		TicketRef:     ticketRef,
	}
}

// Write atomically replaces the state file with state.
func Write(path string, state State) error {
	if err := validate(state); err != nil {
		return err
	}
	contents, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("encode run state: %w", err)
	}
	contents = append(contents, '\n')

	if err := atomicfile.Write(path, contents, 0o644); err != nil {
		return fmt.Errorf("replace run state %s: %w", path, err)
	}
	return nil
}

// Read parses one Run state file.
func Read(path string) (State, error) {
	contents, err := os.ReadFile(path)
	if err != nil {
		return State{}, err
	}
	return Parse(path, contents)
}

// Parse decodes and validates a Run state from contents.
func Parse(path string, contents []byte) (State, error) {
	var state State
	if err := json.Unmarshal(contents, &state); err != nil {
		return State{}, fmt.Errorf("decode run state %s: %w", path, err)
	}
	// Run records written before the rename used "verifying" for this Activity.
	if state.Activity == Activity("verifying") {
		state.Activity = Gating
	}
	if err := validate(state); err != nil {
		return State{}, fmt.Errorf("decode run state %s: %w", path, err)
	}
	return state, nil
}

func validate(state State) error {
	switch state.Status {
	case Running, Approved, Exhausted, Failed, Cancelled:
	default:
		return fmt.Errorf("invalid run status %q", state.Status)
	}
	return nil
}
