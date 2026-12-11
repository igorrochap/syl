package codex

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/igorrochap/syl/internal/config"
	"github.com/igorrochap/syl/internal/harness"
)

func codexEffortSetting(effort config.Effort) (string, error) {
	// Codex accepts these four normalized values directly. Keep the explicit
	// mapping here so the adapter owns the translation if either vocabulary
	// changes independently.
	switch effort {
	case config.EffortLow:
		return "low", nil
	case config.EffortMedium:
		return "medium", nil
	case config.EffortHigh:
		return "high", nil
	case config.EffortXHigh:
		return "xhigh", nil
	default:
		return "", fmt.Errorf("unsupported Codex effort %q", effort)
	}
}

func composePrompt(prompt string) string {
	trimmed := strings.TrimLeft(prompt, " \t\r\n")
	lineEnd := strings.IndexByte(trimmed, '\n')
	commandEnd := lineEnd
	if commandEnd == -1 {
		commandEnd = len(trimmed)
	}
	command := strings.TrimSpace(trimmed[:commandEnd])
	if !strings.HasPrefix(command, "/") || len(command) == 1 || strings.ContainsAny(command[1:], " \t") {
		return prompt
	}
	if lineEnd == -1 {
		return "$" + command[1:]
	}
	return "$" + command[1:] + trimmed[lineEnd:]
}

type codexEvent struct {
	Type     string `json:"type"`
	ThreadID string `json:"thread_id"`
	Message  string `json:"message"`
	Error    struct {
		Message string `json:"message"`
	} `json:"error"`
	Item codexItem `json:"item"`
}

type codexItem struct {
	ID                string                     `json:"id"`
	Type              string                     `json:"type"`
	Text              string                     `json:"text"`
	Command           string                     `json:"command"`
	Tool              string                     `json:"tool"`
	Status            string                     `json:"status"`
	Prompt            string                     `json:"prompt"`
	ReceiverThreadIDs []string                   `json:"receiver_thread_ids"`
	AgentsStates      map[string]codexAgentState `json:"agents_states"`
}

type codexAgentState struct {
	Status string `json:"status"`
}

type codexDecoder struct {
	startedCommands  map[string]struct{}
	startedSubagents []string
}

func (d *codexDecoder) decodeLine(raw string) []harness.Event {
	var message codexEvent
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &message); err != nil {
		return []harness.Event{{Type: harness.EventRaw, Raw: raw}}
	}
	events := d.decodeMessage(message)
	if len(events) == 0 {
		return []harness.Event{{Type: harness.EventRaw, Raw: raw}}
	}
	for index := range events {
		events[index].Raw = raw
	}
	return events
}

func (d *codexDecoder) decodeMessage(message codexEvent) []harness.Event {
	switch message.Type {
	case "thread.started":
		if message.ThreadID != "" {
			return []harness.Event{{Type: harness.EventSession, SessionID: message.ThreadID}}
		}
	case "item.started":
		return d.decodeItemStarted(message.Item)
	case "item.completed":
		return d.decodeItemCompleted(message.Item)
	case "turn.completed":
		return []harness.Event{{Type: harness.EventResult}}
	case "turn.failed":
		return []harness.Event{{Type: harness.EventResult, Text: message.Error.Message, IsError: true}}
	case "error":
		return []harness.Event{{Type: harness.EventResult, Text: message.Message, IsError: true}}
	}
	return nil
}

func (d *codexDecoder) decodeItemStarted(item codexItem) []harness.Event {
	switch item.Type {
	case "command_execution":
		if item.Command == "" {
			return nil
		}
		if d.startedCommands == nil {
			d.startedCommands = make(map[string]struct{})
		}
		d.startedCommands[item.ID] = struct{}{}
		return []harness.Event{commandEvent(item.Command)}
	case "collab_tool_call":
		if item.Tool == "spawn_agent" {
			return d.startSubagents(item)
		}
	}
	return nil
}

func (d *codexDecoder) startSubagents(item codexItem) []harness.Event {
	var events []harness.Event
	for _, id := range item.ReceiverThreadIDs {
		if id == "" || slices.Contains(d.startedSubagents, id) {
			continue
		}
		d.startedSubagents = append(d.startedSubagents, id)
		events = append(events, harness.Event{
			Type: harness.EventSubagentStarted, SubagentID: id, SubagentLabel: subagentLabel(item.Prompt),
		})
	}
	return events
}

func subagentLabel(prompt string) string {
	label := strings.TrimSpace(prompt)
	if firstLine, _, ok := strings.Cut(label, "\n"); ok {
		label = strings.TrimSpace(firstLine)
	}
	if label == "" {
		return "Codex sub-agent"
	}
	return commandGist(label)
}

// decodeItemCompleted leaves error items undecoded: they are non-fatal
// warnings (such as a resumed thread's model mismatch) and the turn continues.
// Failures arrive as turn.failed or a top-level error event.
func (d *codexDecoder) decodeItemCompleted(item codexItem) []harness.Event {
	switch item.Type {
	case "agent_message":
		return decodeAssistantMessage(item)
	case "command_execution":
		return d.decodeCompletedCommand(item)
	case "collab_tool_call":
		return d.decodeCompletedCollaboration(item)
	}
	return nil
}

func decodeAssistantMessage(item codexItem) []harness.Event {
	if item.Text == "" {
		return nil
	}
	return []harness.Event{{Type: harness.EventAssistantText, Text: item.Text}}
}

func (d *codexDecoder) decodeCompletedCommand(item codexItem) []harness.Event {
	if _, started := d.startedCommands[item.ID]; started {
		return nil
	}
	if item.Command == "" {
		return nil
	}
	return []harness.Event{commandEvent(item.Command)}
}

func (d *codexDecoder) decodeCompletedCollaboration(item codexItem) []harness.Event {
	switch item.Tool {
	case "spawn_agent":
		spawnFailed := item.Status == "failed" || item.Status == "interrupted"
		if spawnFailed {
			return nil
		}
		return d.startSubagents(item)
	case "wait":
		return d.finishSubagents(item)
	}
	return nil
}

func (d *codexDecoder) finishSubagents(item codexItem) []harness.Event {
	var events []harness.Event
	var remaining []string
	for _, id := range d.startedSubagents {
		state, hasState := item.AgentsStates[id]
		isReportedTarget := len(item.ReceiverThreadIDs) == 0 || slices.Contains(item.ReceiverThreadIDs, id)
		// A wait can return for activity or timeout, so only its final agent states close spans.
		isFinished := hasState && isFinalAgentStatus(state.Status)
		if isReportedTarget && isFinished {
			events = append(events, harness.Event{Type: harness.EventSubagentFinished, SubagentID: id})
			continue
		}
		remaining = append(remaining, id)
	}
	d.startedSubagents = remaining
	return events
}

func isFinalAgentStatus(status string) bool {
	switch status {
	case "completed", "errored", "interrupted", "shutdown", "not_found":
		return true
	default:
		return false
	}
}

func commandEvent(command string) harness.Event {
	return harness.Event{
		Type:         harness.EventToolUse,
		ToolName:     "Bash",
		ArgumentGist: commandGist(command),
	}
}

func commandGist(command string) string {
	command = strings.Join(strings.Fields(command), " ")
	const maxGistLength = 160
	if len(command) > maxGistLength {
		return command[:maxGistLength-1] + "…"
	}
	return command
}
