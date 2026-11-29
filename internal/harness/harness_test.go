package harness

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestSessionStalledErrorCarriesSessionSummary(t *testing.T) {
	wantSummary := "Task notifications: 2 enqueued, 0 dequeued or removed"
	stalled := &SessionStalledError{SessionID: "review-session", StateSummary: wantSummary}
	if !errors.Is(stalled, ErrSessionStalled) {
		t.Fatalf("errors.Is() = false, want ErrSessionStalled")
	}
	var typed *SessionStalledError
	if !errors.As(stalled, &typed) || typed.SessionID != "review-session" || typed.StateSummary != wantSummary {
		t.Fatalf("errors.As() = %#v, want session id and summary", typed)
	}
	if message := stalled.Error(); !strings.Contains(message, "review-session") || !strings.Contains(message, wantSummary) {
		t.Fatalf("Error() = %q, want session id and summary", message)
	}
}

func TestSessionStalledErrorUsesFallbackForEmptySummary(t *testing.T) {
	message := (&SessionStalledError{SessionID: "review-session"}).Error()
	if !strings.Contains(message, "Session state:\nunavailable") {
		t.Fatalf("Error() = %q, want unavailable summary", message)
	}
}

func TestSessionTranscriptErrorIncludesDetailsAndWrapsCause(t *testing.T) {
	cause := errors.New("session failed")
	failure := &SessionTranscriptError{
		Cause:   cause,
		Path:    "/sessions/review.jsonl",
		Details: "Session transcript: /sessions/review.jsonl",
	}

	if got, want := failure.Error(), "session failed\nSession transcript: /sessions/review.jsonl"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
	if !errors.Is(failure, cause) {
		t.Fatalf("errors.Is() = false, want wrapped cause %v", cause)
	}
}

func TestWorkspaceTrustRequiredErrorIncludesInteractiveInstructions(t *testing.T) {
	workRoot := filepath.Join(t.TempDir(), "worktree")
	failure := NewWorkspaceTrustRequiredError("Claude Code", "claude", workRoot)

	if !errors.Is(failure, ErrWorkspaceTrustRequired) {
		t.Fatalf("errors.Is() = false, want ErrWorkspaceTrustRequired")
	}
	for _, want := range []string{
		"Claude Code",
		workRoot,
		"`claude`",
		"review the trust prompt",
		"confirm trust if appropriate",
		"retry the `syl` command",
	} {
		if !strings.Contains(failure.Error(), want) {
			t.Errorf("Error() = %q, want %q", failure, want)
		}
	}
}

func TestIsWorkspaceTrustRequiredDiagnostic(t *testing.T) {
	for _, diagnostic := range []string{
		"Do you trust the files in this folder?",
		"Is this a project you created or one you trust?",
		"Not inside a trusted directory and --skip-git-repo-check was not specified.",
		"Workspace not trusted",
	} {
		if !IsWorkspaceTrustRequiredDiagnostic(diagnostic) {
			t.Errorf("IsWorkspaceTrustRequiredDiagnostic(%q) = false, want true", diagnostic)
		}
	}
	for _, diagnostic := range []string{
		"Could not load project configuration",
		"The trusted directory list could not be read",
	} {
		if IsWorkspaceTrustRequiredDiagnostic(diagnostic) {
			t.Errorf("IsWorkspaceTrustRequiredDiagnostic(%q) = true, want false", diagnostic)
		}
	}
}
