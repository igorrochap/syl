package ui

import (
	"strings"
	"sync"
)

// clearScreenForRepaint uses ED 0: ED 2 can move visible lines to scrollback,
// while ED 3 would delete the user's terminal history.
const clearScreenForRepaint = "\x1b[H\x1b[J"

// CompactTranscript keeps the permanent physical lines printed in the compact
// terminal view so a live Activity span can restore them after a resize.
type CompactTranscript struct {
	mu    sync.Mutex
	lines []outputLine
}

// NewCompactTranscript constructs an empty compact transcript.
func NewCompactTranscript() *CompactTranscript {
	return &CompactTranscript{}
}

func (transcript *CompactTranscript) record(lines []outputLine) {
	if transcript == nil || len(lines) == 0 {
		return
	}
	transcript.mu.Lock()
	transcript.lines = append(transcript.lines, lines...)
	transcript.mu.Unlock()
}

func (transcript *CompactTranscript) render(width int) []string {
	if transcript == nil {
		return nil
	}
	transcript.mu.Lock()
	lines := append([]outputLine(nil), transcript.lines...)
	transcript.mu.Unlock()
	rendered := make([]string, len(lines))
	if width <= 0 {
		for index, line := range lines {
			rendered[index] = line.style.Render(line.text)
		}
		return rendered
	}
	for index, line := range lines {
		rendered[index] = line.style.Render(truncateDisplayWidth(line.text, width))
	}
	return rendered
}

func (transcript *CompactTranscript) repaint(width int, liveLines []string) string {
	lines := transcript.render(liveActivityFrameWidth(width))
	if len(lines) == 0 {
		return clearScreenForRepaint + strings.Join(liveLines, "\r\n")
	}
	return clearScreenForRepaint + strings.Join(lines, "\r\n") + "\r\n" + strings.Join(liveLines, "\r\n")
}
