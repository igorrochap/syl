package web

import (
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/igorrochap/syl/internal/pageview"
	"github.com/igorrochap/syl/internal/readmodel"
	"github.com/igorrochap/syl/internal/runrecord"
)

const maxGateOutputLines = 200

var errUnsupportedActivity = errors.New("activity has no span panel")

type spanPanelData struct {
	Title        string
	Live         bool
	Outcome      string
	OutcomeClass string
	Fields       []spanPanelField
	Content      string
	ContentLabel string
	ArtifactURL  string
}

type spanPanelField struct {
	Label string
	Value string
	URL   string
}

func (s *Server) spanPanel(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet {
		writer.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	runDir, err := runrecord.ResolveRunDirectory(request.URL.Query().Get("path"))
	if err != nil {
		writeRunPathError(writer, err)
		return
	}
	spanID := strings.TrimSpace(request.URL.Query().Get("span"))
	if !validSpanID(spanID) {
		writer.WriteHeader(http.StatusBadRequest)
		return
	}
	details, err := s.spanModel(runDir, spanID)
	if errors.Is(err, readmodel.ErrActivitySpanNotFound) || errors.Is(err, errUnsupportedActivity) {
		writer.WriteHeader(http.StatusNotFound)
		return
	}
	if err != nil {
		writeServerError(writer, err)
		return
	}
	data, err := s.buildSpanPanel(runDir, details)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, errUnsupportedActivity) {
		writer.WriteHeader(http.StatusNotFound)
		return
	}
	if err != nil {
		writeServerError(writer, err)
		return
	}
	s.render(writer, renderedPage{template: "span-panel", data: data}, false)
}

func (s *Server) buildSpanPanel(runDir string, details readmodel.ActivitySpanDetails) (spanPanelData, error) {
	start, end := details.Start, details.End
	data := spanPanelData{
		Title: start.Label, Outcome: "running", Live: details.Live,
	}
	if end != nil {
		data.Outcome = end.Outcome
	}
	data.OutcomeClass = pageview.ActivitySpanClass(readmodel.ActivitySpanOutcome(data.Outcome))
	switch start.Activity {
	case runrecord.Implementing, runrecord.HandingOff, runrecord.Reviewing:
		return s.buildAgentSpanPanel(runDir, start, data)
	case runrecord.Preparing:
		return buildPreparationSpanPanel(runDir, details.Metadata, data)
	case runrecord.Gating:
		return buildGateSpanPanel(runDir, start, data)
	default:
		return buildFinalizedSpanPanel(details, data)
	}
}

func buildFinalizedSpanPanel(details readmodel.ActivitySpanDetails, data spanPanelData) (spanPanelData, error) {
	start, end := details.Start, details.End
	switch start.Activity {
	case runrecord.Committing:
		data.ContentLabel = "Commit"
		if end != nil {
			data.Content = end.Details
		}
	case runrecord.Pushing:
		data.Fields = []spanPanelField{
			{Label: "Remote", Value: "origin"},
			{Label: "Branch", Value: details.Metadata.Branch},
		}
		if end != nil && end.Outcome == "failed" {
			data.ContentLabel = "Push output"
			data.Content = end.Details
		}
	case runrecord.Publishing:
		return buildPullRequestSpanPanel(details.Publication, end, data), nil
	case runrecord.AwaitingAnswer:
		return buildAnswerSpanPanel(start, end, details.Live, data), nil
	default:
		return spanPanelData{}, errUnsupportedActivity
	}
	return data, nil
}

func (s *Server) buildAgentSpanPanel(
	runDir string,
	start runrecord.ActivitySpanStart,
	data spanPanelData,
) (spanPanelData, error) {
	expectedTranscript := runrecord.SpanTranscriptPath(start.SpanID)
	if start.TranscriptPath != expectedTranscript {
		return spanPanelData{}, errUnsupportedActivity
	}
	transcriptPath, err := runrecord.ResolveArtifact(runDir, filepath.FromSlash(expectedTranscript))
	if err != nil {
		return spanPanelData{}, err
	}
	contents, err := os.ReadFile(transcriptPath)
	if err != nil {
		return spanPanelData{}, err
	}
	data.ContentLabel = "Transcript"
	data.Content = string(contents)
	return data, nil
}

func buildPreparationSpanPanel(runDir string, metadata runrecord.Metadata, data spanPanelData) (spanPanelData, error) {
	data.Fields = []spanPanelField{
		{Label: "Worktree path", Value: metadata.WorkRoot},
		{Label: "Branch", Value: metadata.Branch},
		{Label: "Branch point", Value: metadata.BranchPoint},
	}
	contents, err := readOptionalArtifact(runDir, runrecord.WorktreeSetupOutputFile)
	if err != nil {
		return spanPanelData{}, err
	}
	data.ContentLabel = "Setup command output"
	data.Content = contents
	if data.Content == "" {
		data.Content = "No setup command output recorded."
	}
	return data, nil
}

func buildGateSpanPanel(runDir string, start runrecord.ActivitySpanStart, data spanPanelData) (spanPanelData, error) {
	if start.Attempt <= 0 {
		return data, nil
	}
	iteration, err := strconv.Atoi(start.Iteration)
	if err != nil || iteration <= 0 {
		return data, nil
	}
	artifactName := runrecord.GateAttemptOutputFilename(iteration, start.Attempt)
	contents, err := readOptionalArtifact(runDir, artifactName)
	if err != nil {
		return spanPanelData{}, err
	}
	data.Fields = []spanPanelField{{Label: "Outcome", Value: data.Outcome}}
	data.ContentLabel = "Gate output"
	data.Content = lastLines(contents, maxGateOutputLines)
	if contents != "" {
		data.ArtifactURL = "/runs/artifact?path=" + url.QueryEscape(runDir) + "&artifact=" + url.QueryEscape(artifactName)
	}
	return data, nil
}

func buildPullRequestSpanPanel(
	publication runrecord.Publication,
	end *runrecord.ActivitySpanEnd,
	data spanPanelData,
) spanPanelData {
	if end != nil && end.Details != "" {
		if pullRequestURL, ok := parsePullRequestURL(end.Details); ok {
			data.Fields = []spanPanelField{{Label: "Pull request", Value: pullRequestURL, URL: pullRequestURL}}
		} else {
			data.ContentLabel = "Error"
			data.Content = end.Details
		}
		return data
	}
	if publication.URL != "" {
		data.Fields = []spanPanelField{{Label: "Pull request", Value: publication.URL, URL: publication.URL}}
		return data
	}
	if publication.Error != "" {
		data.ContentLabel = "Error"
		data.Content = publication.Error
	}
	return data
}

func parsePullRequestURL(value string) (string, bool) {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" {
		return "", false
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", false
	}
	return value, true
}

func buildAnswerSpanPanel(
	start runrecord.ActivitySpanStart,
	end *runrecord.ActivitySpanEnd,
	pending bool,
	data spanPanelData,
) spanPanelData {
	data.Fields = []spanPanelField{{Label: "Question", Value: start.Label}}
	answer := ""
	switch {
	case pending:
		answer = "answer in the terminal"
	case end != nil && end.Answer != "":
		answer = end.Answer
	case end != nil:
		answer = end.Outcome
	}
	if answer == "" {
		answer = "No answer recorded."
	}
	data.Fields = append(data.Fields, spanPanelField{Label: "Answer", Value: answer})
	return data
}

func readOptionalArtifact(runDir, artifactName string) (string, error) {
	path, err := runrecord.ResolveArtifact(runDir, artifactName)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return string(contents), nil
}

func lastLines(contents string, limit int) string {
	lines := strings.Split(strings.TrimRight(contents, "\n"), "\n")
	if len(lines) <= limit {
		return contents
	}
	return strings.Join(lines[len(lines)-limit:], "\n")
}

func validSpanID(spanID string) bool {
	if spanID == "" {
		return false
	}
	for _, character := range spanID {
		if !spanIDCharacterAllowed(character) {
			return false
		}
	}
	return true
}

func spanIDCharacterAllowed(character rune) bool {
	if character == '-' || character == '_' {
		return true
	}
	return isASCIIAlphaNumeric(character)
}

func isASCIIAlphaNumeric(character rune) bool {
	return character >= 'a' && character <= 'z' ||
		character >= 'A' && character <= 'Z' ||
		character >= '0' && character <= '9'
}
