package orchestration

import (
	"fmt"
	"io"
	"strings"

	"github.com/igorrochap/syl/internal/harness"
	"github.com/igorrochap/syl/internal/ui"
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
