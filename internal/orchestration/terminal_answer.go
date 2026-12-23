package orchestration

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/igorrochap/syl/internal/runrecord"
)

type terminalAnswerLine struct {
	line string
	err  error
	eof  bool
}

var errTerminalInputUnavailable = errors.New("cannot answer harness question: terminal input is unavailable")

func (h *QuestionHandler) readAnswer(
	ctx context.Context,
	presentation questionPresentation,
	questionID string,
) (string, runrecord.QuestionAnswerSource, error) {
	if h.runDir != "" {
		return h.readAnswerFromSources(ctx, presentation, questionID)
	}
	if h.input == nil {
		return "", "", errTerminalInputUnavailable
	}
	answer, err := h.readAnswerLines(presentation)
	return answer, runrecord.QuestionAnswerTerminal, err
}

func (h *QuestionHandler) readAnswerFromSources(
	ctx context.Context,
	presentation questionPresentation,
	questionID string,
) (string, runrecord.QuestionAnswerSource, error) {
	recorded, found, err := runrecord.ReadQuestionAnswer(h.runDir, questionID)
	if err != nil {
		return "", "", err
	}
	if found {
		return recorded.Answer, recorded.Source, nil
	}
	if h.input == nil {
		return h.waitForWebAnswer(ctx, questionID)
	}
	return h.readAnswerWithCancellableInput(ctx, presentation, questionID)
}

func (h *QuestionHandler) readAnswerWithCancellableInput(
	ctx context.Context,
	presentation questionPresentation,
	questionID string,
) (answer string, source runrecord.QuestionAnswerSource, returnErr error) {
	reader, cancellable, err := newTerminalAnswerReader(h.input)
	if err != nil {
		return "", "", err
	}
	if !cancellable {
		return h.readTerminalAnswerForQuestion(presentation, questionID)
	}
	defer func() {
		if closeErr := reader.Close(); closeErr != nil {
			returnErr = errors.Join(returnErr, fmt.Errorf("close terminal answer reader: %w", closeErr))
		}
	}()
	return h.waitForTerminalOrWebAnswer(ctx, presentation, questionID, reader)
}

func (h *QuestionHandler) waitForTerminalOrWebAnswer(
	ctx context.Context,
	presentation questionPresentation,
	questionID string,
	reader *terminalAnswerReader,
) (string, runrecord.QuestionAnswerSource, error) {
	draft := answerDraft{}
	for {
		recorded, input, err := h.waitForQuestionAnswer(ctx, questionID, reader.lines)
		if err != nil {
			return "", "", err
		}
		if input == nil {
			return recorded.Answer, recorded.Source, nil
		}
		if input.err != nil {
			return "", "", input.err
		}
		if err := h.processTerminalAnswerLine(*input, questionID, &draft, presentation); err != nil {
			return "", "", err
		}
	}
}

func (h *QuestionHandler) waitForQuestionAnswer(
	ctx context.Context,
	questionID string,
	lines <-chan terminalAnswerLine,
) (runrecord.QuestionAnswer, *terminalAnswerLine, error) {
	checkInterval := time.NewTicker(50 * time.Millisecond)
	defer checkInterval.Stop()
	for {
		answer, found, err := runrecord.ReadQuestionAnswer(h.runDir, questionID)
		if err != nil {
			return runrecord.QuestionAnswer{}, nil, err
		}
		if found {
			return answer, nil, nil
		}
		select {
		case <-ctx.Done():
			return runrecord.QuestionAnswer{}, nil, ctx.Err()
		case input, open := <-lines:
			if !open {
				return runrecord.QuestionAnswer{}, nil, errTerminalInputUnavailable
			}
			return runrecord.QuestionAnswer{}, &input, nil
		case <-checkInterval.C:
		}
	}
}

func (h *QuestionHandler) readTerminalAnswerForQuestion(
	presentation questionPresentation,
	questionID string,
) (string, runrecord.QuestionAnswerSource, error) {
	answer, err := h.readAnswerLines(presentation)
	if err != nil {
		return "", "", err
	}
	winner, err := h.submitTerminalAnswer(questionID, answer)
	if err != nil {
		return "", "", err
	}
	return winner.Answer, winner.Source, nil
}

func (h *QuestionHandler) waitForWebAnswer(
	ctx context.Context,
	questionID string,
) (string, runrecord.QuestionAnswerSource, error) {
	answer, _, err := h.waitForQuestionAnswer(ctx, questionID, nil)
	return answer.Answer, answer.Source, err
}

func (h *QuestionHandler) submitTerminalAnswer(questionID, answer string) (runrecord.QuestionAnswer, error) {
	terminalAnswer := runrecord.QuestionAnswer{
		QuestionID: questionID,
		Answer:     answer,
		Source:     runrecord.QuestionAnswerTerminal,
	}
	err := runrecord.SubmitQuestionAnswer(h.runDir, terminalAnswer)
	if errors.Is(err, runrecord.ErrQuestionAlreadyAnswered) {
		winner, found, readErr := runrecord.ReadQuestionAnswer(h.runDir, questionID)
		if readErr != nil {
			return runrecord.QuestionAnswer{}, readErr
		}
		if found {
			return winner, nil
		}
		return runrecord.QuestionAnswer{}, errors.New("question answer was already submitted but could not be read")
	}
	if err != nil {
		return runrecord.QuestionAnswer{}, fmt.Errorf("submit terminal answer: %w", err)
	}
	return terminalAnswer, nil
}

func (h *QuestionHandler) discardTerminalInputBeforeNextQuestion() error {
	if !h.discardTerminalInput {
		return nil
	}
	h.discardTerminalInput = false
	if _, ok := h.input.(terminalFileInput); !ok {
		return nil
	}
	return h.discardReadyTerminalInput()
}

func (h *QuestionHandler) discardReadyTerminalInput() error {
	for {
		reader, cancellable, err := newTerminalAnswerReader(h.input)
		if err != nil {
			return err
		}
		if !cancellable {
			return nil
		}
		input, available := reader.waitUntilQuiet(25 * time.Millisecond)
		closeErr := reader.Close()
		if closeErr != nil {
			return fmt.Errorf("close terminal input drain: %w", closeErr)
		}
		if !available || input.eof {
			return nil
		}
		if input.err != nil && !errors.Is(input.err, errTerminalReadCanceled) {
			return input.err
		}
	}
}

func (h *QuestionHandler) processTerminalAnswerLine(
	input terminalAnswerLine,
	questionID string,
	draft *answerDraft,
	presentation questionPresentation,
) error {
	answer, ready, err := processAnswerLine(h, input, draft, presentation)
	if err != nil || !ready {
		return err
	}
	_, err = h.submitTerminalAnswer(questionID, answer)
	return err
}

type terminalAnswerReader struct {
	input  terminalFileInput
	poller terminalFilePoller
	lines  chan terminalAnswerLine
	stop   chan struct{}
	done   chan struct{}
}

func newTerminalAnswerReader(input io.Reader) (*terminalAnswerReader, bool, error) {
	fileInput, ok := input.(terminalFileInput)
	if !ok {
		return nil, false, nil
	}
	poller, err := newTerminalFilePoller(fileInput.Fd())
	if err != nil {
		if errors.Is(err, errTerminalPollingUnsupported) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("prepare terminal answer reader: %w", err)
	}
	terminal := &terminalAnswerReader{
		input:  fileInput,
		poller: poller,
		lines:  make(chan terminalAnswerLine, 1),
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
	}
	go terminal.readLines()
	return terminal, true, nil
}

func (reader *terminalAnswerReader) readLines() {
	defer close(reader.done)
	defer close(reader.lines)
	input := terminalReadinessReader{input: reader.input, poller: reader.poller, stop: reader.stop}
	for {
		line, eof, err := readTerminalLine(input)
		if errors.Is(err, errTerminalReadCanceled) {
			return
		}
		input := terminalAnswerLine{line: line, err: err, eof: eof}
		select {
		case reader.lines <- input:
		case <-reader.stop:
			return
		}
		if err != nil || eof {
			return
		}
	}
}

func (reader *terminalAnswerReader) waitUntilQuiet(timeout time.Duration) (terminalAnswerLine, bool) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case input, open := <-reader.lines:
		if !open {
			return terminalAnswerLine{}, false
		}
		return input, true
	case <-timer.C:
		return terminalAnswerLine{}, false
	}
}

func (reader *terminalAnswerReader) Close() error {
	close(reader.stop)
	<-reader.done
	return reader.poller.Close()
}

type terminalFileInput interface {
	io.Reader
	Fd() uintptr
}

type terminalReadinessReader struct {
	input  terminalFileInput
	poller terminalFilePoller
	stop   <-chan struct{}
}

func (reader terminalReadinessReader) Read(contents []byte) (int, error) {
	for {
		select {
		case <-reader.stop:
			return 0, errTerminalReadCanceled
		default:
		}
		ready, err := reader.poller.Wait(50 * time.Millisecond)
		if err != nil {
			return 0, fmt.Errorf("wait for terminal input: %w", err)
		}
		if !ready {
			continue
		}
		read, err := reader.input.Read(contents)
		if read == 0 && err == nil {
			return 0, io.ErrNoProgress
		}
		return read, err
	}
}

type answerDraft struct {
	lines []string
}

func (draft *answerDraft) append(line string) (answer string, continuation bool) {
	line = strings.TrimSuffix(line, "\r")
	continuation = strings.HasSuffix(line, `\`)
	if continuation {
		line = strings.TrimSuffix(line, `\`)
	}
	draft.lines = append(draft.lines, line)
	answer = strings.TrimSpace(strings.Join(draft.lines, "\n"))
	if !continuation {
		draft.lines = nil
	}
	return answer, continuation
}

func (h *QuestionHandler) readAnswerLines(presentation questionPresentation) (string, error) {
	draft := answerDraft{}
	for {
		line, eof, err := readTerminalLine(h.input)
		if err != nil {
			return "", err
		}
		answer, ready, err := processAnswerLine(h, terminalAnswerLine{line: line, eof: eof}, &draft, presentation)
		if err != nil {
			return "", err
		}
		if ready {
			return answer, nil
		}
	}
}

func processAnswerLine(
	handler *QuestionHandler,
	input terminalAnswerLine,
	draft *answerDraft,
	presentation questionPresentation,
) (string, bool, error) {
	answer, continuation := draft.append(input.line)
	if continuation {
		if input.eof {
			return "", false, errTerminalInputUnavailable
		}
		return "", false, presentation.printAnswerPrompt(handler)
	}
	if answer != "" {
		return answer, true, nil
	}
	if input.eof {
		return "", false, errTerminalInputUnavailable
	}
	return "", false, presentation.printEmptyAnswerHint(handler)
}

func readTerminalLine(input io.Reader) (string, bool, error) {
	var line strings.Builder
	for {
		var next [1]byte
		read, err := input.Read(next[:])
		if read > 0 {
			if next[0] == '\n' {
				return line.String(), false, nil
			}
			line.WriteByte(next[0])
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return line.String(), true, nil
			}
			return "", false, fmt.Errorf("read answer to harness question: %w", err)
		}
		if read == 0 {
			return "", false, fmt.Errorf("read answer to harness question: %w", io.ErrNoProgress)
		}
	}
}
