package orchestration

import (
	"fmt"
	"io"
	"strings"

	"github.com/igorrochap/syl/internal/harness"
	"github.com/igorrochap/syl/internal/ui"
)

// HarnessOutputMode selects how harness events are rendered.
type HarnessOutputMode uint8

const (
	// ParsedHarnessOutput renders assistant text and tool events.
	ParsedHarnessOutput HarnessOutputMode = iota
	// RawHarnessOutput passes the harness output through without parsing.
	RawHarnessOutput
	// ProgressHarnessOutput shows tool activity without assistant prose.
	ProgressHarnessOutput
)

type harnessEventRenderer interface {
	BeforeEvent() error
	Assistant(string) error
	Tool(string, string) error
	EndTurn() error
}

type harnessTurnRenderer interface {
	StartTurn()
}

func artifactHarnessOutputMode(mode HarnessOutputMode) HarnessOutputMode {
	if mode == ProgressHarnessOutput {
		return ParsedHarnessOutput
	}
	return mode
}

func renderFailureTail(output io.Writer, event harness.Event, parsed questionParseResult) error {
	if output == nil {
		return nil
	}
	return renderHarnessEvent(output, ParsedHarnessOutput, event, parsed, nil, nil)
}

func renderHarnessEvent(output io.Writer, mode HarnessOutputMode, event harness.Event, parsed questionParseResult, parser *questionParser, pendingRaw *[]harness.Event) error {
	if mode == RawHarnessOutput {
		return renderRawHarnessEvent(output, event, parsed, parser, pendingRaw)
	}
	if renderer, ok := output.(harnessEventRenderer); ok && mode != ProgressHarnessOutput && pausesActivity(event, parsed) {
		if err := renderer.BeforeEvent(); err != nil {
			return err
		}
	}
	return renderParsedHarnessEvent(output, mode, event, parsed)
}

func pausesActivity(event harness.Event, parsed questionParseResult) bool {
	if event.Type == harness.EventAssistantText {
		return true
	}
	return event.Type == harness.EventResult && parsed.VisibleText != ""
}

func renderParsedHarnessEvent(output io.Writer, mode HarnessOutputMode, event harness.Event, parsed questionParseResult) error {
	if event.Type == harness.EventToolUse && event.SubagentID != "" {
		return nil
	}
	if mode == ProgressHarnessOutput {
		if event.Type != harness.EventToolUse {
			return nil
		}
		renderer, ok := output.(harnessEventRenderer)
		if !ok {
			return nil
		}
		return renderer.Tool(event.ToolName, event.ArgumentGist)
	}
	visibleEvent := event
	visibleEvent.Text = parsed.VisibleText
	return writeParsedEvent(output, visibleEvent)
}

func renderRawHarnessEvent(output io.Writer, event harness.Event, parsed questionParseResult, parser *questionParser, pendingRaw *[]harness.Event) error {
	if parsed.Found {
		*pendingRaw = nil
		return nil
	}
	if parser.Pending() {
		*pendingRaw = append(*pendingRaw, event)
		return nil
	}
	if err := flushRawEvents(output, *pendingRaw); err != nil {
		return err
	}
	*pendingRaw = nil
	return writeRawEvent(output, event)
}

func flushRawEvents(output io.Writer, events []harness.Event) error {
	for _, event := range events {
		if err := writeRawEvent(output, event); err != nil {
			return err
		}
	}
	return nil
}

func isHarnessEventRenderer(output io.Writer) bool {
	_, ok := output.(harnessEventRenderer)
	return ok
}

func finishHarnessOutput(output io.Writer) error {
	if output == nil {
		return nil
	}
	renderer, ok := output.(harnessEventRenderer)
	if !ok {
		return nil
	}
	return renderer.EndTurn()
}

func startHarnessTurn(output io.Writer) {
	renderer, ok := output.(harnessTurnRenderer)
	if !ok {
		return
	}
	renderer.StartTurn()
}

func newLiveHarnessOutput(output io.Writer, mode HarnessOutputMode, role string, span *ui.ActivitySpanView) io.Writer {
	if mode == RawHarnessOutput {
		return output
	}
	caps := ui.DetectCaps(output)
	return ui.NewStream(output, caps, ui.StreamOptions{
		Gutter:    liveHarnessGutter(caps),
		ShowTools: mode == ParsedHarnessOutput,
		Span:      span,
		Role:      role,
	})
}

func harnessOutputMode(verbose, raw bool) HarnessOutputMode {
	if raw {
		return RawHarnessOutput
	}
	if verbose {
		return ParsedHarnessOutput
	}
	return ProgressHarnessOutput
}

func writeRoleSection(output io.Writer, role string, transcript *ui.CompactTranscript) error {
	caps := ui.DetectCaps(output)
	if !caps.Color || caps.Width <= 0 {
		return nil
	}
	if err := ui.NewWithCompactTranscript(output, caps, transcript).Section(role); err != nil {
		return fmt.Errorf("write %s role section: %w", strings.ToLower(role), err)
	}
	return nil
}

func liveHarnessGutter(caps ui.Caps) string {
	if !caps.Color || caps.Width <= 0 {
		return ""
	}
	return "│ "
}

func newPlainHarnessOutput(output io.Writer, mode HarnessOutputMode) io.Writer {
	if mode == RawHarnessOutput {
		return output
	}
	return ui.NewStream(output, ui.Caps{Unicode: true}, ui.StreamOptions{ShowTools: true})
}

func writeRawEvent(output io.Writer, event harness.Event) error {
	if event.Raw == "" {
		return nil
	}
	if _, err := io.WriteString(output, event.Raw); err != nil {
		return fmt.Errorf("write raw harness output: %w", err)
	}
	return nil
}

func writeParsedEvent(output io.Writer, event harness.Event) error {
	if renderer, ok := output.(harnessEventRenderer); ok {
		return renderWithHarnessEventRenderer(renderer, event)
	}
	return writeLegacyParsedEvent(output, event)
}

func renderWithHarnessEventRenderer(renderer harnessEventRenderer, event harness.Event) error {
	switch event.Type {
	case harness.EventAssistantText, harness.EventResult:
		return renderer.Assistant(event.Text)
	case harness.EventToolUse:
		return renderer.Tool(event.ToolName, event.ArgumentGist)
	default:
		return nil
	}
}

func writeLegacyParsedEvent(output io.Writer, event harness.Event) error {
	switch event.Type {
	case harness.EventAssistantText:
		if _, err := io.WriteString(output, event.Text); err != nil {
			return fmt.Errorf("write assistant output: %w", err)
		}
	case harness.EventToolUse:
		if err := writeLineBreakIfNeeded(output); err != nil {
			return fmt.Errorf("separate tool output: %w", err)
		}
		if _, err := fmt.Fprintf(output, "tool: %s", event.ToolName); err != nil {
			return fmt.Errorf("write tool output: %w", err)
		}
		if event.ArgumentGist != "" {
			if _, err := fmt.Fprintf(output, " — %s", event.ArgumentGist); err != nil {
				return fmt.Errorf("write tool output: %w", err)
			}
		}
		if _, err := io.WriteString(output, "\n"); err != nil {
			return fmt.Errorf("write tool output: %w", err)
		}
	}
	return nil
}

func outputAtLineStart(output io.Writer) bool {
	if lineWriter, ok := output.(interface{ AtLineStart() bool }); ok {
		return lineWriter.AtLineStart()
	}
	if byteWriter, ok := output.(interface{ Bytes() []byte }); ok {
		return bytesAtLineStart(byteWriter.Bytes())
	}
	if stringWriter, ok := output.(interface{ String() string }); ok {
		return bytesAtLineStart([]byte(stringWriter.String()))
	}
	return true
}

func writeLineBreakIfNeeded(output io.Writer) error {
	if outputAtLineStart(output) {
		return nil
	}
	_, err := io.WriteString(output, "\n")
	return err
}

func bytesAtLineStart(value []byte) bool {
	if len(value) == 0 {
		return true
	}
	lastByte := value[len(value)-1]
	return lastByte == '\n' || lastByte == '\r'
}
