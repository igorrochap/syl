package orchestration

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/igorrochap/syl/internal/runrecord"
)

// QuestionInputHelp explains how to answer a question asked by a Harness.
const QuestionInputHelp = "When a harness asks a QUESTION, syl prints it as a block and accepts a single-line answer from stdin or the Run page. A trailing backslash continues onto the next line; an empty answer re-prompts; EOF without an answer is an error."

// QuestionHandler coordinates harness questions with terminal input and Run state.
type QuestionHandler struct {
	input                io.Reader
	output               io.Writer
	notifier             Notifier
	target               string
	stateObserver        questionStateObserver
	span                 *activitySpan
	runDir               string
	nextQuestion         int
	discardTerminalInput bool
}

// NewQuestionHandler creates a question handler bound to the Run lifecycle observer.
func NewQuestionHandler(
	input io.Reader,
	output io.Writer,
	target string,
	notifier Notifier,
	observer questionStateObserver,
) *QuestionHandler {
	return &QuestionHandler{
		input:         input,
		output:        output,
		notifier:      notifier,
		target:        questionTarget(target),
		stateObserver: observer,
	}
}

// Handle asks the user to answer a harness question.
func (h *QuestionHandler) Handle(ctx context.Context, question string) (string, error) {
	return h.handle(ctx, "harness", question, framedQuestionPresentation{})
}

func questionAnswerable(questions *QuestionHandler, sessionID string) error {
	if questions == nil {
		return errors.New("harness asked a question but no terminal question handler is configured")
	}
	if sessionID == "" {
		return errors.New("harness asked a question before emitting a session id")
	}
	return nil
}

func (h *QuestionHandler) setActivitySpan(span *activitySpan) {
	if h != nil {
		h.span = span
	}
}

func (h *QuestionHandler) handle(ctx context.Context, role, question string, presentation questionPresentation) (answer string, returnErr error) {
	role = questionRole(role)
	session, err := h.beginQuestion(question, presentation)
	if session != nil {
		defer func() { returnErr = errors.Join(returnErr, session.close(ctx, returnErr)) }()
	}
	if err != nil {
		return "", err
	}
	questionID := h.questionID(session)
	if err := h.prepareQuestion(ctx, role, question, questionID, presentation); err != nil {
		return "", err
	}
	var source runrecord.QuestionAnswerSource
	answer, source, err = h.readAnswer(ctx, presentation, questionID)
	if err != nil {
		return "", err
	}
	if err := h.completeQuestion(role, answer, source, session, presentation); err != nil {
		return "", err
	}
	return answer, nil
}

func (h *QuestionHandler) prepareQuestion(
	ctx context.Context,
	role, question, questionID string,
	presentation questionPresentation,
) error {
	if err := h.discardTerminalInputBeforeNextQuestion(); err != nil {
		return err
	}
	if h.stateObserver != nil {
		h.stateObserver.questionAsked(question, questionID)
	}
	if h.notifier != nil {
		_ = h.notifier.Notify(ctx, fmt.Sprintf("syl is waiting for your answer on %s", h.target))
	}
	return presentation.printQuestion(h, role, question)
}

func (h *QuestionHandler) completeQuestion(
	role, answer string,
	source runrecord.QuestionAnswerSource,
	session *questionSpanSession,
	presentation questionPresentation,
) error {
	if source == runrecord.QuestionAnswerWeb {
		h.discardTerminalInput = true
		if err := presentation.recordWebAnswer(h, answer); err != nil {
			return err
		}
	} else {
		presentation.recordAnswer(h, answer)
	}
	if err := session.answer(answer); err != nil {
		return err
	}
	if h.stateObserver != nil {
		h.stateObserver.questionAnswered()
	}
	return presentation.printResume(h, role)
}

func (h *QuestionHandler) setAnswerRunDirectory(runDir string) {
	h.runDir = runDir
}

func (h *QuestionHandler) questionID(session *questionSpanSession) string {
	if session != nil && session.child != nil {
		return session.child.start.SpanID
	}
	h.nextQuestion++
	return fmt.Sprintf("span-%06d", h.nextQuestion)
}

func (h *QuestionHandler) beginQuestion(question string, presentation questionPresentation) (*questionSpanSession, error) {
	session := &questionSpanSession{span: h.span, presentation: presentation}
	if h.span == nil {
		return session, nil
	}
	child, err := h.span.startAwaitingAnswer(question)
	if err != nil {
		return nil, err
	}
	session.child = child
	session.paused = true
	return session, presentation.pause(h.span)
}

type questionSpanSession struct {
	span         *activitySpan
	child        *childActivitySpan
	presentation questionPresentation
	paused       bool
}

func (session *questionSpanSession) answer(answer string) error {
	if session.child == nil {
		return nil
	}
	return session.span.finishAwaitingAnswer(session.child, answer, activitySpanCompleted)
}

func (session *questionSpanSession) close(ctx context.Context, operationErr error) error {
	var closeErr error
	if session.child != nil && !session.child.ended {
		outcome := activitySpanOutcomeFor(ctx, operationErr, activitySpanCompleted)
		closeErr = session.span.finishAwaitingAnswer(session.child, "", outcome)
	}
	if !session.paused {
		return closeErr
	}
	return errors.Join(closeErr, session.presentation.resume(session.span))
}
