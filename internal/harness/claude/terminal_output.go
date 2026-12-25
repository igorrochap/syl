package claude

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/igorrochap/syl/internal/harness"
)

type terminalOutput struct {
	mu                sync.Mutex
	state             terminalEscapeState
	escapeSequence    []byte
	tail              []byte
	activityCount     int64
	activitySegment   []byte
	synchronizedFrame []byte
	synchronized      bool
	frameTooLarge     bool
}

type terminalEscapeState int

const (
	terminalText terminalEscapeState = iota
	terminalEscape
	terminalCSI
	terminalEscapeIntermediate
	terminalString
	terminalStringEscape
)

func (o *terminalOutput) capture(data []byte) {
	o.mu.Lock()
	defer o.mu.Unlock()
	// Keep parser state across reads so split or truncated escapes never leak
	// into the bounded tail, even when their payload exceeds the tail limit.
	for _, value := range data {
		o.captureByte(value)
	}
	o.flushActivitySegment()
	if len(o.tail) > terminalTailLimit {
		start := len(o.tail) - terminalTailLimit
		copy(o.tail, o.tail[start:])
		o.tail = o.tail[:terminalTailLimit]
	}
}

func (o *terminalOutput) activityCountValue() int64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.activityCount
}

func (o *terminalOutput) captureByte(value byte) {
	switch o.state {
	case terminalText:
		o.captureText(value)
	case terminalEscape:
		o.state = beginTerminalEscape(value)
		if o.state == terminalCSI {
			o.escapeSequence = o.escapeSequence[:0]
		}
	case terminalCSI:
		o.captureCSIByte(value)
	case terminalEscapeIntermediate:
		o.finishTerminalEscape(value)
	case terminalString, terminalStringEscape:
		o.finishTerminalString(value)
	}
}

func (o *terminalOutput) captureText(value byte) {
	if value == '\x1b' {
		o.state = terminalEscape
		return
	}
	if value == '\r' {
		if !o.synchronized {
			o.finishActivitySegment()
		}
		return
	}
	if value == '\n' || value == '\t' {
		if !o.synchronized {
			o.finishActivitySegment()
		}
		o.tail = append(o.tail, value)
		return
	}
	o.capturePrintable(value)
}

func (o *terminalOutput) capturePrintable(value byte) {
	if value < ' ' || value == '\x7f' {
		o.finishActivitySegment()
		return
	}
	o.tail = append(o.tail, value)
	if o.synchronized {
		if len(o.synchronizedFrame) < terminalActivitySegmentLimit {
			o.synchronizedFrame = append(o.synchronizedFrame, value)
		} else {
			o.frameTooLarge = true
		}
		return
	}
	o.activitySegment = append(o.activitySegment, value)
	if len(o.activitySegment) >= terminalActivitySegmentLimit {
		o.finishActivitySegment()
	}
}

const terminalActivitySegmentLimit = 4096

// The held-request capture shows spinner glyphs and elapsed-time counters in
// synchronized frames. Match their visible characters so cursor geometry,
// read boundaries, and missing synchronization markers do not affect progress.
func (o *terminalOutput) finishActivitySegment() {
	if len(o.activitySegment) == 0 {
		return
	}
	heartbeat, complete := capturedHeldRequestHeartbeat(o.activitySegment)
	if heartbeat {
		if complete {
			o.activitySegment = o.activitySegment[:0]
		}
		return
	}
	o.activityCount++
	o.activitySegment = o.activitySegment[:0]
}

func (o *terminalOutput) flushActivitySegment() {
	if o.synchronized {
		return
	}
	o.finishActivitySegment()
}

func (o *terminalOutput) captureCSIByte(value byte) {
	if value == '\x1b' {
		o.escapeSequence = o.escapeSequence[:0]
		o.state = terminalEscape
		return
	}
	if len(o.escapeSequence) < 8 {
		o.escapeSequence = append(o.escapeSequence, value)
	}
	if value < 0x40 || value > 0x7e {
		return
	}
	switch string(o.escapeSequence) {
	case "?2026h":
		o.finishActivitySegment()
		o.synchronized = true
		o.synchronizedFrame = o.synchronizedFrame[:0]
		o.frameTooLarge = false
	case "?2026l":
		if o.synchronized {
			if o.frameTooLarge || !isCapturedHeldRequestHeartbeat(o.synchronizedFrame) {
				o.activityCount++
			}
			o.synchronized = false
			o.synchronizedFrame = o.synchronizedFrame[:0]
			o.frameTooLarge = false
		}
	}
	o.escapeSequence = o.escapeSequence[:0]
	o.state = terminalText
}

func isCapturedHeldRequestHeartbeat(frame []byte) bool {
	heartbeat, complete := capturedHeldRequestHeartbeat(frame)
	return heartbeat && complete
}

func capturedHeldRequestHeartbeat(frame []byte) (heartbeat, complete bool) {
	for len(frame) > 0 {
		if !utf8.FullRune(frame) {
			return true, false
		}
		r, size := utf8.DecodeRune(frame)
		if !isHeldRequestHeartbeatRune(r) {
			return false, true
		}
		frame = frame[size:]
	}
	return true, true
}

func isHeldRequestHeartbeatRune(value rune) bool {
	return unicode.Is(unicode.So, value) || unicode.IsSpace(value) || value == 'h' || value == 'm' || value == 's' ||
		value == '(' || value == ')' || value >= '0' && value <= '9' || value == '·'
}

func beginTerminalEscape(value byte) terminalEscapeState {
	switch value {
	case '\x1b':
		return terminalEscape
	case '[':
		return terminalCSI
	case ']', 'P', 'X', '^', '_':
		return terminalString
	}
	if value >= 0x20 && value <= 0x2f {
		return terminalEscapeIntermediate
	}
	return terminalText
}

func (o *terminalOutput) finishTerminalEscape(value byte) {
	if value == '\x1b' {
		o.state = terminalEscape
		return
	}
	finalStart := byte(0x40)
	if o.state == terminalEscapeIntermediate {
		finalStart = 0x30
	}
	if value >= finalStart && value <= 0x7e {
		o.state = terminalText
	}
}

func (o *terminalOutput) finishTerminalString(value byte) {
	isTerminator := value == '\x07' || o.state == terminalStringEscape && value == '\\'
	if isTerminator {
		o.state = terminalText
		return
	}
	o.state = terminalString
	if value == '\x1b' {
		o.state = terminalStringEscape
	}
}

func (o *terminalOutput) describeTail() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if strings.TrimSpace(string(o.tail)) == "" {
		return ""
	}
	// A byte bound can split a UTF-8 rune at either end; omit partial runes.
	tail := bytes.ToValidUTF8(o.tail, nil)
	return fmt.Sprintf("Last terminal output (at most %d bytes):\n%s", terminalTailLimit, tail)
}

func (o *terminalOutput) workspaceTrustRequired() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return harness.IsWorkspaceTrustRequiredDiagnostic(string(o.tail))
}

func workspaceTrustRequiredError(workRoot string) error {
	return harness.NewWorkspaceTrustRequiredError("Claude Code", "claude", workRoot)
}

func watchClaudeTerminal(terminal io.Reader, idleSignals chan<- struct{}, output *terminalOutput) {
	marker := []byte(claudeIdleEscape)
	buffer := make([]byte, 4096)
	var tail []byte
	for {
		count, err := terminal.Read(buffer)
		if count > 0 {
			output.capture(buffer[:count])
			tail = append(tail, buffer[:count]...)
			if bytes.Contains(tail, marker) {
				select {
				case idleSignals <- struct{}{}:
				default:
				}
			}
			keep := len(marker) - 1
			if len(tail) < keep {
				keep = len(tail)
			}
			tail = append(tail[:0], tail[len(tail)-keep:]...)
		}
		if err != nil {
			return
		}
	}
}
