package runrecord

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestQuestionAnswerFirstSubmissionWins(t *testing.T) {
	runDir := t.TempDir()
	questionID := "span-000001"

	if err := SubmitQuestionAnswer(runDir, QuestionAnswer{
		QuestionID: questionID,
		Answer:     "Use option A.",
		Source:     QuestionAnswerTerminal,
	}); err != nil {
		t.Fatalf("SubmitQuestionAnswer() error = %v", err)
	}
	if err := SubmitQuestionAnswer(runDir, QuestionAnswer{
		QuestionID: questionID,
		Answer:     "Use option B.",
		Source:     QuestionAnswerWeb,
	}); !errors.Is(err, ErrQuestionAlreadyAnswered) {
		t.Fatalf("second SubmitQuestionAnswer() error = %v, want ErrQuestionAlreadyAnswered", err)
	}

	answer, found, err := ReadQuestionAnswer(runDir, questionID)
	if err != nil {
		t.Fatalf("ReadQuestionAnswer() error = %v", err)
	}
	if !found || answer.Answer != "Use option A." || answer.Source != QuestionAnswerTerminal {
		t.Fatalf("ReadQuestionAnswer() = %#v, %v, want first terminal answer", answer, found)
	}
}

func TestQuestionAnswerConcurrentSubmissionsHaveOneWinner(t *testing.T) {
	runDir := t.TempDir()
	const submissions = 12
	var wait sync.WaitGroup
	results := make(chan error, submissions)
	for index := 0; index < submissions; index++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			results <- SubmitQuestionAnswer(runDir, QuestionAnswer{
				QuestionID: "span-000002",
				Answer:     "answer",
				Source:     QuestionAnswerTerminal,
			})
		}()
	}
	wait.Wait()
	close(results)

	wins := 0
	for err := range results {
		if err == nil {
			wins++
			continue
		}
		if !errors.Is(err, ErrQuestionAlreadyAnswered) {
			t.Fatalf("SubmitQuestionAnswer() error = %v, want first-wins conflict", err)
		}
	}
	if wins != 1 {
		t.Fatalf("successful submissions = %d, want one", wins)
	}

	path, err := QuestionAnswerPath(runDir, "span-000002")
	if err != nil {
		t.Fatalf("QuestionAnswerPath() error = %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("stat winning answer %s: %v", filepath.Base(path), err)
	}
}

func TestQuestionAnswerRejectsInvalidQuestionID(t *testing.T) {
	for _, questionID := range []string{"", "../other", "span/000001"} {
		if _, err := QuestionAnswerPath(t.TempDir(), questionID); err == nil {
			t.Errorf("QuestionAnswerPath(%q) error = nil, want invalid id error", questionID)
		}
	}
}
