package runrecord

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const questionAnswersDirectory = ".question-answers"

// ErrQuestionAlreadyAnswered means another source already submitted an answer.
var ErrQuestionAlreadyAnswered = errors.New("question already answered")

// QuestionAnswerSource identifies where an answer was submitted.
type QuestionAnswerSource string

const (
	// QuestionAnswerTerminal identifies an answer entered in the terminal.
	QuestionAnswerTerminal QuestionAnswerSource = "terminal"
	// QuestionAnswerWeb identifies an answer submitted from the Run page.
	QuestionAnswerWeb QuestionAnswerSource = "web"
)

// QuestionAnswer is the first answer submitted for one pending question.
type QuestionAnswer struct {
	QuestionID string               `json:"question_id"`
	Answer     string               `json:"answer"`
	Source     QuestionAnswerSource `json:"source"`
}

// QuestionAnswerPath returns the mailbox file for one question in a Run.
func QuestionAnswerPath(runDir, questionID string) (string, error) {
	if strings.TrimSpace(runDir) == "" {
		return "", errors.New("run directory is required")
	}
	if !validQuestionID(questionID) {
		return "", fmt.Errorf("invalid question ID %q", questionID)
	}
	return filepath.Join(runDir, questionAnswersDirectory, questionID+".json"), nil
}

// SubmitQuestionAnswer atomically publishes an answer if no source won yet.
func SubmitQuestionAnswer(runDir string, answer QuestionAnswer) (returnErr error) {
	path, err := QuestionAnswerPath(runDir, answer.QuestionID)
	if err != nil {
		return err
	}
	if err := validateQuestionAnswer(answer); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create question answer directory: %w", err)
	}

	temporaryPath, err := writeTemporaryQuestionAnswer(filepath.Dir(path), answer)
	if temporaryPath != "" {
		defer func() {
			if removeErr := removeTemporaryQuestionAnswer(temporaryPath); removeErr != nil {
				returnErr = errors.Join(returnErr, removeErr)
			}
		}()
	}
	if err != nil {
		return err
	}
	return publishQuestionAnswer(temporaryPath, path)
}

func validateQuestionAnswer(answer QuestionAnswer) error {
	if strings.TrimSpace(answer.Answer) == "" {
		return errors.New("question answer must not be empty")
	}
	if !validQuestionAnswerSource(answer.Source) {
		return fmt.Errorf("invalid question answer source %q", answer.Source)
	}
	return nil
}

// writeTemporaryQuestionAnswer returns the temporary file's path whenever the
// file was created, even on error, so the caller can remove it.
func writeTemporaryQuestionAnswer(directory string, answer QuestionAnswer) (string, error) {
	contents, err := json.Marshal(answer)
	if err != nil {
		return "", fmt.Errorf("encode question answer: %w", err)
	}
	temporary, err := os.CreateTemp(directory, ".answer-*")
	if err != nil {
		return "", fmt.Errorf("create temporary question answer: %w", err)
	}
	if _, err := temporary.Write(contents); err != nil {
		_ = temporary.Close()
		return temporary.Name(), fmt.Errorf("write question answer: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return temporary.Name(), fmt.Errorf("close question answer: %w", err)
	}
	return temporary.Name(), nil
}

func removeTemporaryQuestionAnswer(temporaryPath string) error {
	err := os.Remove(temporaryPath)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return fmt.Errorf("remove temporary question answer: %w", err)
}

// publishQuestionAnswer links the written answer into place; the link fails if
// another source already published one.
func publishQuestionAnswer(temporaryPath, path string) error {
	err := os.Link(temporaryPath, path)
	if errors.Is(err, os.ErrExist) {
		return ErrQuestionAlreadyAnswered
	}
	if err != nil {
		return fmt.Errorf("publish question answer: %w", err)
	}
	return nil
}

// ReadQuestionAnswer reads a published answer, if one exists.
func ReadQuestionAnswer(runDir, questionID string) (QuestionAnswer, bool, error) {
	path, err := QuestionAnswerPath(runDir, questionID)
	if err != nil {
		return QuestionAnswer{}, false, err
	}
	contents, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return QuestionAnswer{}, false, nil
	}
	if err != nil {
		return QuestionAnswer{}, false, fmt.Errorf("read question answer: %w", err)
	}
	var answer QuestionAnswer
	if err := json.Unmarshal(contents, &answer); err != nil {
		return QuestionAnswer{}, false, fmt.Errorf("decode question answer: %w", err)
	}
	if answer.QuestionID != questionID || strings.TrimSpace(answer.Answer) == "" || !validQuestionAnswerSource(answer.Source) {
		return QuestionAnswer{}, false, errors.New("invalid question answer")
	}
	return answer, true, nil
}

func validQuestionID(questionID string) bool {
	if questionID == "" || len(questionID) > 128 {
		return false
	}
	for _, char := range questionID {
		if !questionIDChar(char) {
			return false
		}
	}
	return true
}

func questionIDChar(char rune) bool {
	return char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '-'
}

func validQuestionAnswerSource(source QuestionAnswerSource) bool {
	return source == QuestionAnswerTerminal || source == QuestionAnswerWeb
}
