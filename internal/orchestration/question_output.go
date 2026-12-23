package orchestration

import (
	"fmt"
	"io"
	"strings"
)

type questionPresentation interface {
	pause(*activitySpan) error
	resume(*activitySpan) error
	printQuestion(*QuestionHandler, string, string) error
	printAnswerPrompt(*QuestionHandler) error
	printEmptyAnswerHint(*QuestionHandler) error
	recordAnswer(*QuestionHandler, string)
	recordWebAnswer(*QuestionHandler, string) error
	printResume(*QuestionHandler, string) error
}

type compactQuestionPresentation struct{}

type framedQuestionPresentation struct{}

func questionPresentationFor(mode HarnessOutputMode) questionPresentation {
	if mode == ProgressHarnessOutput {
		return compactQuestionPresentation{}
	}
	return framedQuestionPresentation{}
}

func (h *QuestionHandler) writeOutput(value, action string) error {
	if h.output == nil {
		return nil
	}
	if _, err := io.WriteString(h.output, value); err != nil {
		return fmt.Errorf("%s: %w", action, err)
	}
	return nil
}

func (h *QuestionHandler) writeFramedOutput(value, action string) error {
	if h.output == nil {
		return nil
	}
	if err := h.writeOutput(value, action); err != nil {
		return err
	}
	h.recordSpanOutput(value)
	return nil
}

func (h *QuestionHandler) recordSpanOutput(value string) {
	if h.span == nil {
		return
	}
	h.span.recordOutput(value)
}

func awaitingAnswerOutput(question string) string {
	var output strings.Builder
	output.WriteString("    awaiting answer\n")
	for _, line := range strings.Split(question, "\n") {
		fmt.Fprintf(&output, "    ┃ %s\n", line)
	}
	output.WriteString("    answer> ")
	return output.String()
}

func (compactQuestionPresentation) pause(span *activitySpan) error {
	return span.pauseForQuestion()
}

func (compactQuestionPresentation) resume(span *activitySpan) error {
	return span.resumeAfterQuestion()
}

func (compactQuestionPresentation) printQuestion(handler *QuestionHandler, _, question string) error {
	return handler.writeOutput(awaitingAnswerOutput(question), "print harness question")
}

func (compactQuestionPresentation) printAnswerPrompt(handler *QuestionHandler) error {
	return handler.writeOutput("\n    answer> ", "print harness answer prompt")
}

func (compactQuestionPresentation) printEmptyAnswerHint(handler *QuestionHandler) error {
	value := "\n    answer cannot be empty; please try again\n    answer> "
	return handler.writeOutput(value, "print harness answer hint")
}

func (compactQuestionPresentation) recordAnswer(*QuestionHandler, string) {}

func (compactQuestionPresentation) recordWebAnswer(handler *QuestionHandler, answer string) error {
	return handler.writeOutput("\n    answer from web: "+answer+"\n", "print web question answer")
}

func (compactQuestionPresentation) printResume(*QuestionHandler, string) error {
	return nil
}

func (framedQuestionPresentation) pause(span *activitySpan) error {
	span.pauseForFramedQuestion()
	return nil
}

func (framedQuestionPresentation) resume(span *activitySpan) error {
	span.resumeAfterFramedQuestion()
	return nil
}

func (framedQuestionPresentation) printQuestion(handler *QuestionHandler, role, question string) error {
	value := fmt.Sprintf("\n---\n%s question on %s\n%s\nanswer> ", role, handler.target, question)
	return handler.writeFramedOutput(value, "print harness question")
}

func (framedQuestionPresentation) printAnswerPrompt(handler *QuestionHandler) error {
	return handler.writeFramedOutput("\nanswer> ", "print harness answer prompt")
}

func (framedQuestionPresentation) printEmptyAnswerHint(handler *QuestionHandler) error {
	value := "\nanswer cannot be empty; please try again\nanswer> "
	return handler.writeFramedOutput(value, "print harness answer hint")
}

func (framedQuestionPresentation) recordAnswer(handler *QuestionHandler, answer string) {
	handler.recordSpanOutput(answer + "\n")
}

func (framedQuestionPresentation) recordWebAnswer(handler *QuestionHandler, answer string) error {
	return handler.writeFramedOutput("\nanswer from web: "+answer+"\n", "print web question answer")
}

func (framedQuestionPresentation) printResume(handler *QuestionHandler, role string) error {
	value := fmt.Sprintf("\nanswer sent — resuming %s…\n--- %s output resumes ---\n", roleNoun(role), role)
	return handler.writeFramedOutput(value, "print harness resume confirmation")
}

func questionRole(role string) string {
	role = strings.TrimSpace(role)
	if role == "" {
		return "harness"
	}
	return role
}

func roleNoun(role string) string {
	switch role = questionRole(role); role {
	case "implement":
		return "implementer"
	case "review":
		return "reviewer"
	default:
		return role
	}
}

func questionTarget(reference string) string {
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return "review"
	}
	if strings.HasPrefix(reference, "#") {
		return reference
	}
	return "#" + reference
}
