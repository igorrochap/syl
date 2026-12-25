package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/igorrochap/syl/internal/harness"
	"github.com/igorrochap/syl/internal/harness/claude/transcript"
)

type transcriptProgress struct {
	hasProgress      bool
	mainEntry        bool
	terminalActivity bool
	complete         bool
}

type transcriptMonitor struct {
	reader              transcript.Reader
	path                string
	projectRoot         string
	sessionID           string
	readState           func() (SessionState, error)
	subagentSizes       map[string]int64
	subagentSeenEntries map[string]int
	subagentIDs         map[string]string
	finishedSubagents   map[string]bool
	subagentStartState  subagentStartState
	output              *terminalOutput
	events              chan<- harness.Event
	seenEntries         int
	completion          harness.CompletionSignal
	// Completion stays latched across later polls that contain no new entries.
	complete              bool
	startupTrustPrompt    bool
	resetNoProgressTimer  func()
	stallWindow           time.Duration
	stallSince            time.Time
	terminalActivityCount int64
}

func (m *transcriptMonitor) checkProcessExit(waitErr error) error {
	progress, err := m.checkProgress()
	if err != nil {
		return m.describeSessionFailure(err)
	}
	if progress.complete {
		return nil
	}
	if waitErr != nil {
		return fmt.Errorf("claude code exited unsuccessfully: %w", waitErr)
	}
	return m.describeSessionFailure(fmt.Errorf("claude code exited before producing a %s", m.completion))
}

func (m *transcriptMonitor) checkCompletion() (bool, error) {
	progress, err := m.checkProgress()
	if err != nil {
		return true, m.describeSessionFailure(err)
	}
	if progress.complete {
		return true, nil
	}
	return m.checkStalledSession(progress, time.Now().UTC())
}

func (m *transcriptMonitor) checkNoProgressLimit() (bool, error) {
	progress, err := m.checkProgress()
	if err != nil {
		return true, m.describeSessionFailure(err)
	}
	if progress.complete {
		return true, nil
	}
	stalled, stallErr := m.checkStalledSession(progress, time.Now().UTC())
	if stalled || stallErr != nil {
		return true, stallErr
	}
	if progress.hasProgress {
		return false, nil
	}
	stateSummary := "unavailable"
	if m.readState != nil {
		state, stateErr := m.readState()
		if stateErr == nil {
			stateSummary = state.String()
		} else {
			stateSummary = "unavailable: " + stateErr.Error()
		}
	}
	limitError := &harness.SessionStalledError{
		SessionID:    m.sessionID,
		Limit:        harness.NoProgressLimit,
		Completion:   m.completion.String(),
		StateSummary: stateSummary,
		Reports:      readFinishedSubagentReports(m.reader, m.projectRoot, m.sessionID, m.path, m.subagentStartState),
	}
	return true, m.describeSessionFailure(limitError)
}

func (m *transcriptMonitor) checkStalledSession(progress transcriptProgress, now time.Time) (bool, error) {
	// The queued-subagent pattern is checked only for review sessions. Implementer
	// sessions use the no-progress limit until their own detector is added.
	if m.completion != harness.CompletionReviewVerdict {
		m.stallSince = time.Time{}
		return false, nil
	}
	if progress.mainEntry {
		m.stallSince = time.Time{}
		return false, nil
	}
	if m.readState == nil {
		m.stallSince = time.Time{}
		return false, nil
	}
	state, err := m.readState()
	if err != nil {
		m.stallSince = time.Time{}
		// Defer state read failures to the no-progress limit so recovery receives
		// a typed stall error with a tolerant summary.
		return false, nil
	}
	if !sessionStateCanStall(state) {
		m.stallSince = time.Time{}
		return false, nil
	}
	if m.stallSince.IsZero() {
		m.stallSince = now
		return false, nil
	}
	if now.Sub(m.stallSince) < m.stallWindow {
		return false, nil
	}
	stalled := &harness.SessionStalledError{
		SessionID:    m.sessionID,
		Limit:        harness.StallWindowLimit,
		StateSummary: state.String(),
		Reports:      readFinishedSubagentReports(m.reader, m.projectRoot, m.sessionID, m.path, m.subagentStartState),
	}
	return true, m.describeSessionFailure(stalled)
}

func sessionStateCanStall(state SessionState) bool {
	// The queued-subagent pattern requires a pending notification and finished subagents.
	hasPendingTaskNotification := state.EnqueuedTaskNotifications > state.DequeuedOrRemovedTaskNotifications
	hasFinishedSubagents := state.SubagentCount > 0 && state.SubagentCount == state.FinishedSubagentCount
	return hasPendingTaskNotification && hasFinishedSubagents
}

func (m *transcriptMonitor) describeSessionFailure(err error) error {
	if errors.Is(err, harness.ErrWorkspaceTrustRequired) {
		return err
	}
	status := ""
	if _, statErr := os.Stat(m.path); errors.Is(statErr, os.ErrNotExist) {
		status = " (missing: file does not exist)"
	}
	var stalled *harness.SessionStalledError
	stateSummary := ""
	if !errors.As(err, &stalled) {
		stateSummary = "Session state summary unavailable"
		if m.readState != nil {
			state, stateErr := m.readState()
			if stateErr == nil {
				stateSummary = "Session state:\n" + state.String()
			} else {
				stateSummary += ": " + stateErr.Error()
			}
		}
	}
	details := fmt.Sprintf("Session id: %s\nSession transcript: %s%s",
		m.sessionID, m.path, status)
	if stateSummary != "" {
		details += "\n" + stateSummary
	}
	if m.output != nil {
		if tail := m.output.describeTail(); tail != "" {
			details += "\n" + tail
		}
	}
	return &harness.SessionTranscriptError{Cause: err, Path: m.path, Details: details}
}

func (m *transcriptMonitor) checkProgress() (transcriptProgress, error) {
	mainEntry, complete, err := m.readMainTranscriptProgress()
	if err != nil {
		return transcriptProgress{}, err
	}
	if err := m.checkStartupTrustPrompt(mainEntry); err != nil {
		return transcriptProgress{}, err
	}
	if complete {
		m.complete = true
	}
	newSubagentActivity, err := m.checkSubagentProgress()
	if err != nil {
		return transcriptProgress{}, err
	}
	terminalActivityCount := m.terminalActivityCount
	if m.output != nil {
		terminalActivityCount = m.output.activityCountValue()
	}
	newTerminalActivity := terminalActivityCount > m.terminalActivityCount
	m.terminalActivityCount = terminalActivityCount
	progress := transcriptProgress{
		hasProgress:      mainEntry || newSubagentActivity || newTerminalActivity,
		mainEntry:        mainEntry,
		terminalActivity: newTerminalActivity,
		complete:         m.complete,
	}
	if progress.hasProgress {
		m.resetNoProgressTimer()
	}
	return progress, nil
}

func (m *transcriptMonitor) readMainTranscriptProgress() (bool, bool, error) {
	entryCount, complete, err := readTranscript(
		m.reader, m.path, m.seenEntries, m.events, m.completion, m.linkSubagent,
	)
	if errors.Is(err, os.ErrNotExist) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	mainEntry := entryCount > m.seenEntries
	if mainEntry {
		m.seenEntries = entryCount
	}
	return mainEntry, complete, nil
}

func (m *transcriptMonitor) checkStartupTrustPrompt(mainEntry bool) error {
	if mainEntry {
		m.startupTrustPrompt = false
	}
	shouldCheckStartupTrust := m.startupTrustPrompt && m.output != nil
	if !shouldCheckStartupTrust {
		return nil
	}
	if !m.output.workspaceTrustRequired() {
		return nil
	}
	return workspaceTrustRequiredError(m.projectRoot)
}

func (m *transcriptMonitor) checkSubagentProgress() (bool, error) {
	sizes, err := subagentTranscriptSizes(m.reader, m.projectRoot, m.sessionID)
	if err != nil {
		return false, err
	}
	hasProgress := false
	for path, size := range sizes {
		m.linkSubagentFromMetadata(path)
		previousSize, exists := m.subagentSizes[path]
		isNewOrGrown := !exists || size > previousSize
		if isNewOrGrown {
			hasProgress = true
		}
		if err := m.processSubagentTranscript(path, isNewOrGrown); err != nil {
			return false, err
		}
	}
	m.subagentSizes = sizes
	return hasProgress, nil
}

func (m *transcriptMonitor) linkSubagentFromMetadata(path string) {
	metadata, ok := readSubagentSpanMetadata(path)
	if !ok || metadata.ToolUseID == "" {
		return
	}
	m.linkSubagent(agentTranscriptID(path), metadata.ToolUseID)
}

func (m *transcriptMonitor) processSubagentTranscript(path string, hasTranscriptChanges bool) error {
	roleSubagentID := m.subagentIDs[agentTranscriptID(path)]
	if roleSubagentID == "" {
		return nil
	}
	if hasTranscriptChanges {
		if err := m.emitSubagentEvents(path, roleSubagentID); err != nil {
			return err
		}
	}
	return m.emitSubagentFinished(path, roleSubagentID)
}

func (m *transcriptMonitor) emitSubagentEvents(path, roleSubagentID string) error {
	entries, err := m.reader.Read(path)
	if err != nil {
		return err
	}
	seenEntries := m.subagentSeenEntries[path]
	if seenEntries > len(entries) {
		seenEntries = 0
	}
	for _, entry := range entries[seenEntries:] {
		decoded, decodeErr := decodeTranscriptEntry(entry.Raw)
		if decodeErr != nil {
			return fmt.Errorf("decode Claude subagent transcript %s line %d: %w", path, entry.Line, decodeErr)
		}
		m.emitSubagentTranscriptEvents(decoded, roleSubagentID)
	}
	m.subagentSeenEntries[path] = len(entries)
	return nil
}

func (m *transcriptMonitor) emitSubagentTranscriptEvents(events []harness.Event, roleSubagentID string) {
	for _, event := range events {
		switch event.Type {
		case harness.EventAssistantText, harness.EventThinkingText, harness.EventToolUse:
			event.SubagentID = roleSubagentID
		default:
			// Child transcripts are scoped to their own span; nested spawns are not Role children.
			continue
		}
		if event.Type == harness.EventToolUse {
			event.ArgumentGist = subagentToolGist(json.RawMessage(event.ArgumentGist))
		}
		event.Raw = ""
		m.events <- event
	}
}

func (m *transcriptMonitor) emitSubagentFinished(path, roleSubagentID string) error {
	if m.finishedSubagents[path] || !subagentIsFinished(path) {
		return nil
	}
	m.events <- harness.Event{Type: harness.EventSubagentFinished, SubagentID: roleSubagentID}
	m.finishedSubagents[path] = true
	return nil
}

func (m *transcriptMonitor) linkSubagent(agentID, toolUseID string) {
	agentID = strings.TrimSpace(agentID)
	toolUseID = strings.TrimSpace(toolUseID)
	if agentID == "" || toolUseID == "" {
		return
	}
	m.subagentIDs[agentID] = toolUseID
}

func subagentTranscriptSizes(reader transcript.Reader, projectRoot, sessionID string) (map[string]int64, error) {
	paths, err := reader.FindSubagents(projectRoot, sessionID)
	if err != nil {
		return nil, err
	}
	sizes := make(map[string]int64, len(paths))
	for _, path := range paths {
		name := filepath.Base(path)
		isAgentTranscript := strings.HasPrefix(name, "agent-") && strings.HasSuffix(name, ".jsonl")
		if !isAgentTranscript {
			continue
		}
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("stat Claude subagent transcript %s: %w", path, err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		sizes[path] = info.Size()
	}
	return sizes, nil
}

type transcriptMessage struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
	Message struct {
		Role       string          `json:"role"`
		StopReason string          `json:"stop_reason"`
		Content    json.RawMessage `json:"content"`
	} `json:"message"`
}

func readTranscript(
	reader transcript.Reader,
	path string,
	seenEntries int,
	events chan<- harness.Event,
	completion harness.CompletionSignal,
	linkSubagent func(agentID, toolUseID string),
) (int, bool, error) {
	entries, err := reader.Read(path)
	if err != nil {
		return seenEntries, false, err
	}
	if seenEntries > len(entries) {
		seenEntries = 0
	}
	newEntries := entries[seenEntries:]
	for _, entry := range newEntries {
		if agentID, toolUseID := transcriptSubagentLink(entry.Raw); agentID != "" && linkSubagent != nil {
			linkSubagent(agentID, toolUseID)
		}
		decoded, decodeErr := decodeTranscriptEntry(entry.Raw)
		if decodeErr != nil {
			return seenEntries, false, fmt.Errorf(
				"decode Claude transcript %s line %d: %w",
				path,
				entry.Line,
				decodeErr,
			)
		}
		for _, event := range decoded {
			events <- event
		}
	}
	return len(entries), latestCompletedTurnIsComplete(newEntries, completion), nil
}

func decodeTranscriptEntry(raw json.RawMessage) ([]harness.Event, error) {
	var message transcriptMessage
	if err := json.Unmarshal(raw, &message); err != nil {
		return nil, err
	}
	rawLine := string(raw) + "\n"
	if message.Type == "system" && message.Subtype == "compact_boundary" {
		return []harness.Event{{Type: harness.EventCompaction, Raw: rawLine}}, nil
	}
	var events []harness.Event
	if isAssistantTranscriptMessage(message) {
		var err error
		events, err = decodeAssistantTranscriptContent(message.Message.Content)
		if err != nil {
			return nil, fmt.Errorf("decode assistant content: %w", err)
		}
	}
	if len(events) == 0 {
		return []harness.Event{{Type: harness.EventRaw, Raw: rawLine}}, nil
	}
	return attachTranscriptRaw(events, rawLine), nil
}

func decodeAssistantTranscriptContent(raw json.RawMessage) ([]harness.Event, error) {
	blocks, err := transcriptContentBlocks(raw)
	if err != nil {
		return nil, err
	}
	var events []harness.Event
	for _, block := range blocks {
		events = append(events, decodeTranscriptContentBlock(block)...)
	}
	return events, nil
}

func decodeTranscriptContentBlock(block claudeContentBlock) []harness.Event {
	switch block.Type {
	case "thinking":
		thinking := block.Thinking
		if thinking == "" {
			thinking = block.Text
		}
		return []harness.Event{{Type: harness.EventThinkingText, Text: thinking}}
	case "text":
		return []harness.Event{{Type: harness.EventAssistantText, Text: block.Text}}
	case "tool_use":
		return decodeTranscriptToolUse(block)
	default:
		return nil
	}
}

func decodeTranscriptToolUse(block claudeContentBlock) []harness.Event {
	toolUse := harness.Event{
		Type: harness.EventToolUse, ToolName: block.Name, ArgumentGist: argumentGist(block.Input),
	}
	if !isSubagentTool(block.Name) || block.ID == "" {
		return []harness.Event{toolUse}
	}
	return []harness.Event{
		toolUse,
		harness.Event{
			Type: harness.EventSubagentStarted, SubagentID: block.ID,
			SubagentLabel: subagentToolLabel(block.Input),
		},
	}
}

func attachTranscriptRaw(events []harness.Event, rawLine string) []harness.Event {
	for index, event := range events {
		if event.Type == harness.EventThinkingText {
			// Preserve legacy raw rendering on visible content instead of thinking-only events.
			continue
		}
		events[index].Raw = rawLine
		return events
	}
	events[0].Raw = rawLine
	return events
}

func latestCompletedTurnIsComplete(entries []transcript.Entry, completion harness.CompletionSignal) bool {
	for index := len(entries) - 1; index >= 0; index-- {
		var message transcriptMessage
		if err := json.Unmarshal(entries[index].Raw, &message); err != nil {
			return false
		}
		if !isAssistantTranscriptMessage(message) || message.Message.StopReason != "end_turn" {
			continue
		}
		if completion == harness.CompletionTurnEnd {
			return true
		}
		return containsCompletionMarker(message)
	}
	return false
}

func containsCompletionMarker(message transcriptMessage) bool {
	blocks, err := transcriptContentBlocks(message.Message.Content)
	if err != nil {
		return false
	}
	var assistantText strings.Builder
	for _, block := range blocks {
		if block.Type != "text" {
			continue
		}
		assistantText.WriteString(block.Text)
	}
	text := assistantText.String()
	return strings.Contains(text, verdictMarker) || containsQuestionBlock(text)
}

func containsQuestionBlock(text string) bool {
	searchFrom := 0
	for {
		start := strings.Index(text[searchFrom:], questionStartMarker)
		if start == -1 {
			return false
		}
		start += searchFrom
		if (start == 0 || text[start-1] == '\n') && strings.Contains(
			text[start+len(questionStartMarker):],
			questionEndMarker,
		) {
			return true
		}
		searchFrom = start + len(questionStartMarker)
	}
}

func isAssistantTranscriptMessage(message transcriptMessage) bool {
	return message.Type == "assistant" || message.Message.Role == "assistant"
}

func transcriptContentBlocks(raw json.RawMessage) ([]claudeContentBlock, error) {
	var blocks []claudeContentBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, fmt.Errorf("decode assistant content: %w", err)
	}
	return blocks, nil
}
