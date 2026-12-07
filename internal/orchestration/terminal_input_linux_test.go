package orchestration

import (
	"context"
	"io"
	"os"
	"testing"

	"github.com/igorrochap/syl/internal/runrecord"
)

func TestQuestionHandlerReadsRegularFileInputWhenEpollDoesNotSupportIt(t *testing.T) {
	terminal, err := os.CreateTemp(t.TempDir(), "terminal-input-")
	if err != nil {
		t.Fatalf("create terminal input file: %v", err)
	}
	t.Cleanup(func() {
		if err := terminal.Close(); err != nil {
			t.Errorf("close terminal input file: %v", err)
		}
	})
	if _, err := io.WriteString(terminal, "Answer from redirected input\n"); err != nil {
		t.Fatalf("write terminal input: %v", err)
	}
	if _, err := terminal.Seek(0, io.SeekStart); err != nil {
		t.Fatalf("rewind terminal input: %v", err)
	}

	runDir := t.TempDir()
	questions := NewQuestionHandler(terminal, io.Discard, "#306", nil, nil)
	questions.setAnswerRunDirectory(runDir)
	answer, err := questions.handle(context.Background(), "implement", "Which option?", compactQuestionPresentation{})
	if err != nil {
		t.Fatalf("handle question from regular-file stdin: %v", err)
	}
	if answer != "Answer from redirected input" {
		t.Fatalf("answer = %q, want redirected input", answer)
	}
	recorded, found, err := runrecord.ReadQuestionAnswer(runDir, "span-000001")
	if err != nil || !found || recorded.Source != runrecord.QuestionAnswerTerminal {
		t.Fatalf("recorded answer = %#v, found=%v, error=%v; want terminal answer", recorded, found, err)
	}
}
