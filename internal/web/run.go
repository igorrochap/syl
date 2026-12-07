package web

import (
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/igorrochap/syl/internal/pageview"
	"github.com/igorrochap/syl/internal/readmodel"
	"github.com/igorrochap/syl/internal/runrecord"
)

type runPageData struct {
	layoutData
	Page         pageview.Run
	AnswerNotice string
}

const (
	answerSentCode          = "sent"
	answerAlreadyAnswered   = "already-answered"
	answerNotAwaiting       = "not-awaiting"
	answerSentNotice        = "Answer submitted. syl is resuming the Role."
	answerAlreadyNotice     = "This question is already answered."
	answerNotAwaitingNotice = "This Run is not awaiting an answer."
)

func (s *Server) run(writer http.ResponseWriter, request *http.Request) {
	if request.URL.Path != "/runs" && request.URL.Path != "/runs/content" {
		writer.WriteHeader(http.StatusNotFound)
		return
	}
	runDir := request.URL.Query().Get("path")
	if strings.TrimSpace(runDir) == "" {
		writer.WriteHeader(http.StatusBadRequest)
		return
	}
	runDir, err := runrecord.ResolveRunDirectory(runDir)
	if err != nil {
		writeRunPathError(writer, err)
		return
	}
	model, err := s.runModel(runDir)
	if err != nil {
		if errors.Is(err, readmodel.ErrRunNotFound) || errors.Is(err, os.ErrNotExist) {
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		writeServerError(writer, err)
		return
	}
	page := pageview.BuildRun(model)
	data := runPageData{
		layoutData: layoutData{
			Port:       s.port,
			Token:      s.token,
			PageChrome: page.Chrome,
		},
		Page:         page,
		AnswerNotice: answerNotice(request.URL.Query().Get("answer")),
	}
	s.render(writer, renderedPage{template: "run", data: data}, request.URL.Path == "/runs/content")
}

func (s *Server) answerContent(writer http.ResponseWriter, request *http.Request) {
	if request.URL.Path != "/runs/answer/content" {
		writer.WriteHeader(http.StatusNotFound)
		return
	}
	runDir := strings.TrimSpace(request.URL.Query().Get("path"))
	if runDir == "" {
		writer.WriteHeader(http.StatusBadRequest)
		return
	}
	runDir, err := runrecord.ResolveRunDirectory(runDir)
	if err != nil {
		writeRunPathError(writer, err)
		return
	}
	model, err := s.runModel(runDir)
	if err != nil {
		if errors.Is(err, readmodel.ErrRunNotFound) || errors.Is(err, os.ErrNotExist) {
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		writeServerError(writer, err)
		return
	}
	page := pageview.BuildRun(model)
	data := runPageData{
		layoutData:   layoutData{Port: s.port, Token: s.token, PageChrome: page.Chrome},
		Page:         page,
		AnswerNotice: answerNotice(request.URL.Query().Get("answer")),
	}
	s.render(writer, renderedPage{template: "answer-panel", data: data}, false)
}

func (s *Server) answer(writer http.ResponseWriter, request *http.Request) {
	if request.URL.Path != "/runs/answer" {
		writer.WriteHeader(http.StatusNotFound)
		return
	}
	if !s.authorizeMutation(writer, request) {
		return
	}
	request.Body = http.MaxBytesReader(writer, request.Body, 1<<20)
	if err := request.ParseForm(); err != nil {
		writer.WriteHeader(http.StatusBadRequest)
		return
	}
	runDir := strings.TrimSpace(request.URL.Query().Get("path"))
	questionID := strings.TrimSpace(request.FormValue("question_id"))
	answer := strings.TrimSpace(request.FormValue("answer"))
	if runDir == "" || questionID == "" || answer == "" {
		writer.WriteHeader(http.StatusBadRequest)
		return
	}
	runDir, err := runrecord.ResolveRunDirectory(runDir)
	if err != nil {
		writeRunPathError(writer, err)
		return
	}
	if _, err := runrecord.QuestionAnswerPath(runDir, questionID); err != nil {
		writer.WriteHeader(http.StatusBadRequest)
		return
	}
	result, err := s.submitQuestionAnswer(runDir, questionID, answer)
	if err != nil {
		writeServerError(writer, err)
		return
	}
	writeAnswerResponse(writer, request, runDir, result)
}

func writeAnswerResponse(
	writer http.ResponseWriter,
	request *http.Request,
	runDir string,
	result answerSubmissionResult,
) {
	if request.Header.Get("HX-Request") == "true" {
		writeAnswerNotice(writer, result.statusCode, result.notice)
		return
	}
	destination := "/runs?path=" + url.QueryEscape(runDir) + "&answer=" + url.QueryEscape(result.noticeCode)
	http.Redirect(writer, request, destination, http.StatusSeeOther)
}

type answerSubmissionResult struct {
	notice     string
	noticeCode string
	statusCode int
}

func (s *Server) submitQuestionAnswer(runDir, questionID, answer string) (answerSubmissionResult, error) {
	_, found, err := runrecord.ReadQuestionAnswer(runDir, questionID)
	if err != nil {
		return answerSubmissionResult{}, err
	}
	if found {
		return questionAlreadyAnsweredResult(), nil
	}
	eligibility, answerable, err := s.questionAnswerability(runDir, questionID)
	if err != nil {
		return answerSubmissionResult{}, err
	}
	if !answerable {
		return eligibility, nil
	}
	err = runrecord.SubmitQuestionAnswer(runDir, runrecord.QuestionAnswer{
		QuestionID: questionID,
		Answer:     answer,
		Source:     runrecord.QuestionAnswerWeb,
	})
	if errors.Is(err, runrecord.ErrQuestionAlreadyAnswered) {
		return questionAlreadyAnsweredResult(), nil
	}
	if err != nil {
		return answerSubmissionResult{}, fmt.Errorf("submit web answer: %w", err)
	}
	return answerSubmissionResult{
		notice: answerSentNotice, noticeCode: answerSentCode, statusCode: http.StatusOK,
	}, nil
}

func (s *Server) questionAnswerability(runDir, questionID string) (answerSubmissionResult, bool, error) {
	page, err := s.runModel(runDir)
	if err != nil {
		return answerSubmissionResult{}, false, fmt.Errorf("observe Run before answering: %w", err)
	}
	if page.Run.Status != runrecord.ObservedRunning {
		return runNotAwaitingResult(), false, nil
	}
	state, err := runrecord.Read(runrecord.Path(runDir))
	if errors.Is(err, os.ErrNotExist) {
		return runNotAwaitingResult(), false, nil
	}
	if err != nil {
		return answerSubmissionResult{}, false, fmt.Errorf("read Run state before answering: %w", err)
	}
	if state.Status != runrecord.Running || state.Activity != runrecord.AwaitingAnswer {
		return runNotAwaitingResult(), false, nil
	}
	if state.QuestionID != questionID {
		return questionAlreadyAnsweredResult(), false, nil
	}
	return answerSubmissionResult{}, true, nil
}

func questionAlreadyAnsweredResult() answerSubmissionResult {
	return answerSubmissionResult{
		notice: answerAlreadyNotice, noticeCode: answerAlreadyAnswered, statusCode: http.StatusConflict,
	}
}

func runNotAwaitingResult() answerSubmissionResult {
	return answerSubmissionResult{
		notice: answerNotAwaitingNotice, noticeCode: answerNotAwaiting, statusCode: http.StatusConflict,
	}
}

func answerNotice(code string) string {
	switch code {
	case answerSentCode:
		return answerSentNotice
	case answerAlreadyAnswered:
		return answerAlreadyNotice
	case answerNotAwaiting:
		return answerNotAwaitingNotice
	default:
		return ""
	}
}

func writeAnswerNotice(writer http.ResponseWriter, status int, notice string) {
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	writer.WriteHeader(status)
	_, _ = fmt.Fprintf(writer, `<p role="status">%s</p>`, html.EscapeString(notice))
}

func writeRunPathError(writer http.ResponseWriter, err error) {
	if errors.Is(err, os.ErrNotExist) {
		writer.WriteHeader(http.StatusNotFound)
		return
	}
	writer.WriteHeader(http.StatusBadRequest)
}

func (s *Server) artifact(writer http.ResponseWriter, request *http.Request) {
	if request.URL.Path != "/runs/artifact" {
		writer.WriteHeader(http.StatusNotFound)
		return
	}
	runDir := request.URL.Query().Get("path")
	artifactName := request.URL.Query().Get("artifact")
	path, err := runrecord.ResolveArtifact(runDir, artifactName)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		writer.WriteHeader(http.StatusBadRequest)
		return
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		writeServerError(writer, err)
		return
	}
	writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = writer.Write(contents)
}

func (s *Server) dismiss(writer http.ResponseWriter, request *http.Request) {
	if !s.authorizeMutation(writer, request) {
		return
	}
	if err := request.ParseForm(); err != nil {
		writer.WriteHeader(http.StatusBadRequest)
		return
	}
	runDir := request.FormValue("run_dir")
	if strings.TrimSpace(runDir) == "" {
		writer.WriteHeader(http.StatusBadRequest)
		return
	}
	if err := s.dismissRun(runDir); err != nil {
		if errors.Is(err, readmodel.ErrRunMarkerNotFound) || errors.Is(err, readmodel.ErrRunNotInterrupted) {
			writer.WriteHeader(http.StatusConflict)
			return
		}
		writeServerError(writer, err)
		return
	}
	s.completeMutation(writer, request)
}
