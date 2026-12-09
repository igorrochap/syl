package orchestration

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/harness"
	"github.com/igorrochap/syl/internal/runrecord"
	"github.com/igorrochap/syl/internal/tracker"
)

func TestAnswerRecoveryQuestionUsesQuestionHandler(t *testing.T) {
	recovery := &RecoveryOptions{Iteration: 2, Question: "Which option?"}
	params := implementIterationsParams{
		recovery:  recovery,
		questions: NewQuestionHandler(strings.NewReader("Use option A.\n"), io.Discard, "#42", nil, nil),
	}
	answer, err := answerRecoveryQuestion(context.Background(), params, 2)
	if err != nil {
		t.Fatalf("answerRecoveryQuestion() error = %v", err)
	}
	if answer != "Use option A." {
		t.Fatalf("question answer = %q, want the user's answer", answer)
	}
	if _, err := answerRecoveryQuestion(context.Background(), params, 1); err != nil {
		t.Fatalf("answerRecoveryQuestion() for another iteration error = %v", err)
	}
}

func TestRecoveryReviewStartsFreshReviewerSession(t *testing.T) {
	params := implementIterationsParams{
		recovery: &RecoveryOptions{Iteration: 2, Activity: runrecord.Reviewing, ReviewerSession: "partial-review"},
	}
	if got := recoveryReviewerSession(params, 2, "partial-review"); got != "" {
		t.Fatalf("reviewer session = %q, want a fresh review", got)
	}
	if got := recoveryReviewerSession(params, 3, "previous-review"); got != "previous-review" {
		t.Fatalf("next iteration reviewer session = %q, want previous-review", got)
	}
}

func TestReviewQuestionAnswerIsSentWhenReviewerResumes(t *testing.T) {
	params := implementIterationsParams{
		ticket:        tracker.Ticket{Number: 42},
		projectConfig: config.Config{Roles: config.RolesConfig{Review: config.RoleConfig{Harness: config.HarnessClaude}}},
		recovery:      &RecoveryOptions{QuestionRole: "review", QuestionAnswer: "Use option A."},
	}
	options := buildReviewExecutionOptions(params, implementReviewParams{
		iteration: 2, previousReviewerSession: "review-2",
	}, reviewPromptContext{})
	if options.sessionID != "review-2" || !strings.Contains(options.resumePrompt, "Answer to your pending question: Use option A.") {
		t.Fatalf("review resume options = %#v, want same reviewer turn with its answer", options)
	}
	if options.request.Completion != harness.CompletionReviewVerdict {
		t.Fatalf("review completion = %q, want review verdict", options.request.Completion)
	}
}
