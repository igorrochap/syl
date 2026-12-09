package ui

import (
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
)

// virtualTerminal models the escape sequences the live region writes. It
// models auto-wrap with a pending-wrap column and, on resize, either reflows
// wrapped rows or keeps rows and truncates them, optionally moving the cursor
// away from the frame. Its own width and the width the operating system
// reports are separate because iTerm2 reflows its screen before the program
// can read the new size.
type virtualTerminal struct {
	mu             sync.Mutex
	writes         [][]byte
	writeCh        chan int
	sizeReads      int
	sizeReadCh     chan int
	width          int
	reportedWidth  int
	height         int
	reportedHeight int
	kind           terminalKind
	rows           []virtualRow
	row            int
	column         int
	pending        bool
}

type virtualRow struct {
	cells   []rune
	wrapped bool
}

const virtualTerminalHeight = 24

// terminalKind is how an emulated terminal treats its screen on a resize.
// The cursor placement follows what real terminals did in the #319 checks:
// Terminal.app moved the cursor to the bottom row after reflowing.
type terminalKind struct {
	name                   string
	reflows                bool
	movesCursorToBottomRow bool
	wrapsImmediately       bool
}

var terminalKinds = []terminalKind{
	{name: "iTerm2 reflow", reflows: true, wrapsImmediately: true},
	{name: "non-reflowing"},
	{name: "Terminal.app reflow", reflows: true, movesCursorToBottomRow: true},
}

func newVirtualTerminal(width int, kind terminalKind) *virtualTerminal {
	return &virtualTerminal{
		width:          width,
		reportedWidth:  width,
		height:         virtualTerminalHeight,
		reportedHeight: virtualTerminalHeight,
		kind:           kind,
		rows:           []virtualRow{{}},
		writeCh:        make(chan int, 4096),
		sizeReadCh:     make(chan int, 4096),
	}
}

func (terminal *virtualTerminal) Fd() uintptr { return 42 }

func (terminal *virtualTerminal) Size() (int, int, error) {
	terminal.mu.Lock()
	terminal.sizeReads++
	read := terminal.sizeReads
	width, height := terminal.reportedWidth, terminal.reportedHeight
	terminal.mu.Unlock()
	select {
	case terminal.sizeReadCh <- read:
	default:
	}
	return width, height, nil
}

func (terminal *virtualTerminal) Write(value []byte) (int, error) {
	terminal.mu.Lock()
	terminal.writes = append(terminal.writes, append([]byte(nil), value...))
	terminal.interpret(stripSGR(string(value)))
	writes := len(terminal.writes)
	terminal.mu.Unlock()
	select {
	case terminal.writeCh <- writes:
	default:
	}
	return len(value), nil
}

func stripSGR(value string) string {
	var builder strings.Builder
	for index := 0; index < len(value); index++ {
		if value[index] != '\x1b' || index+1 >= len(value) || value[index+1] != '[' {
			builder.WriteByte(value[index])
			continue
		}
		end := index + 2
		for end < len(value) && (value[end] < 0x40 || value[end] > 0x7e) {
			end++
		}
		if end < len(value) && value[end] != 'm' {
			builder.WriteString(value[index : end+1])
		}
		index = end
	}
	return builder.String()
}

func (terminal *virtualTerminal) interpret(value string) {
	runes := []rune(value)
	for index := 0; index < len(runes); index++ {
		switch runes[index] {
		case '\r':
			terminal.column, terminal.pending = 0, false
		case '\n':
			terminal.lineFeed()
		case '\x1b':
			index = terminal.control(runes, index)
		default:
			terminal.print(runes[index])
		}
	}
}

func (terminal *virtualTerminal) control(runes []rune, start int) int {
	end := start + 2
	for end < len(runes) && (runes[end] < '@' || runes[end] > '~') {
		end++
	}
	parameter, err := strconv.Atoi(string(runes[start+2 : end]))
	count := parameter
	if err != nil {
		parameter, count = 0, 1
	}
	terminal.pending = false
	switch runes[end] {
	case 'A':
		terminal.row = max(0, terminal.row-count)
	case 'B':
		terminal.row += count
		terminal.ensureRow()
	case 'C':
		terminal.column = min(terminal.width-1, terminal.column+count)
	case 'K':
		terminal.eraseRowFromCursor()
	case 'H':
		terminal.row, terminal.column = 0, 0
	case 'J':
		terminal.eraseDisplay(parameter)
	}
	return end
}

func (terminal *virtualTerminal) eraseDisplay(mode int) {
	if mode == 2 {
		for index := range terminal.rows {
			terminal.rows[index] = virtualRow{}
		}
		return
	}
	terminal.eraseRowFromCursor()
	terminal.rows = terminal.rows[:terminal.row+1]
}

func (terminal *virtualTerminal) eraseRowFromCursor() {
	current := &terminal.rows[terminal.row]
	current.cells = current.cells[:min(len(current.cells), terminal.column)]
	current.wrapped = false
}

func (terminal *virtualTerminal) lineFeed() {
	terminal.row++
	terminal.column = 0
	terminal.pending = false
	terminal.ensureRow()
}

func (terminal *virtualTerminal) ensureRow() {
	for len(terminal.rows) <= terminal.row {
		terminal.rows = append(terminal.rows, virtualRow{})
	}
}

func (terminal *virtualTerminal) print(value rune) {
	if terminal.pending {
		terminal.rows[terminal.row].wrapped = true
		terminal.row++
		terminal.column, terminal.pending = 0, false
		terminal.ensureRow()
		terminal.rows[terminal.row] = virtualRow{}
	}
	current := &terminal.rows[terminal.row]
	for len(current.cells) < terminal.column {
		current.cells = append(current.cells, ' ')
	}
	if terminal.column < len(current.cells) {
		current.cells[terminal.column] = value
	} else {
		current.cells = append(current.cells, value)
	}
	terminal.column++
	if terminal.column >= terminal.width {
		if terminal.kind.wrapsImmediately {
			terminal.rows[terminal.row].wrapped = true
			terminal.row++
			terminal.column, terminal.pending = 0, false
			terminal.ensureRow()
		} else {
			terminal.column, terminal.pending = terminal.width-1, true
		}
	}
}

func (terminal *virtualTerminal) resize(width int) {
	terminal.resizeBeforeReporting(width)
	terminal.reportSize()
}

func (terminal *virtualTerminal) reportSize() {
	terminal.mu.Lock()
	defer terminal.mu.Unlock()
	terminal.reportedWidth = terminal.width
	terminal.reportedHeight = terminal.height
}

func (terminal *virtualTerminal) reportSizeAs(width, height int) {
	terminal.mu.Lock()
	terminal.reportedWidth = width
	terminal.reportedHeight = height
	terminal.mu.Unlock()
}

func (terminal *virtualTerminal) resizeHeight(height int) {
	terminal.mu.Lock()
	defer terminal.mu.Unlock()
	terminal.height = height
	terminal.reportedHeight = height
}

func (terminal *virtualTerminal) resizeBeforeReporting(width int) {
	terminal.mu.Lock()
	defer terminal.mu.Unlock()
	if terminal.kind.reflows {
		terminal.reflow(width)
	} else {
		terminal.truncate(width)
	}
	terminal.width = width
	terminal.pending = false
	if terminal.kind.movesCursorToBottomRow {
		terminal.row = len(terminal.rows) + 3
		terminal.ensureRow()
	}
}

func (terminal *virtualTerminal) truncate(width int) {
	for index := range terminal.rows {
		row := &terminal.rows[index]
		row.cells = row.cells[:min(len(row.cells), width)]
		row.wrapped = false
	}
	terminal.column = min(terminal.column, width-1)
}

func (terminal *virtualTerminal) reflow(width int) {
	var rows []virtualRow
	cursorRow, cursorColumn := 0, 0
	var logical []rune
	cursorOffset := -1
	for index, row := range terminal.rows {
		if index == terminal.row {
			cursorOffset = len(logical) + terminal.column
		}
		logical = append(logical, row.cells...)
		if row.wrapped && index+1 < len(terminal.rows) {
			continue
		}
		start := len(rows)
		for offset := 0; offset == 0 || offset < len(logical); offset += width {
			chunk := logical[offset:min(len(logical), offset+width)]
			rows = append(rows, virtualRow{cells: append([]rune(nil), chunk...), wrapped: offset+width < len(logical)})
		}
		if cursorOffset >= 0 {
			cursorRow = start + min(cursorOffset/width, len(rows)-start-1)
			cursorColumn = min(cursorOffset-(cursorRow-start)*width, width-1)
			cursorOffset = -1
		}
		logical = nil
	}
	terminal.rows, terminal.row, terminal.column = rows, cursorRow, cursorColumn
}

func (terminal *virtualTerminal) screen() []string {
	terminal.mu.Lock()
	defer terminal.mu.Unlock()
	var screen []string
	for _, row := range terminal.rows {
		screen = append(screen, strings.TrimRight(string(row.cells), " "))
	}
	for len(screen) > 0 && screen[len(screen)-1] == "" {
		screen = screen[:len(screen)-1]
	}
	return screen
}

type resizeHarness struct {
	t        *testing.T
	terminal *virtualTerminal
	clock    *resizeTestClock
	span     *ActivitySpanView
}

type resizeTestClock struct {
	mu            sync.Mutex
	now           time.Time
	tickers       map[chan time.Time]struct{}
	tickerCount   int
	tickerCreated chan struct{}
}

func (clock *resizeTestClock) Now() time.Time {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	return clock.now
}

func (clock *resizeTestClock) NewTicker(time.Duration) Ticker {
	channel := make(chan time.Time, 1)
	clock.mu.Lock()
	if clock.tickers == nil {
		clock.tickers = make(map[chan time.Time]struct{})
	}
	clock.tickers[channel] = struct{}{}
	clock.tickerCount++
	clock.mu.Unlock()
	select {
	case clock.tickerCreated <- struct{}{}:
	default:
	}
	return resizeTestTicker{clock: clock, channel: channel}
}

func (clock *resizeTestClock) advance(elapsed time.Duration) {
	clock.mu.Lock()
	clock.now = clock.now.Add(elapsed)
	now := clock.now
	channels := make([]chan time.Time, 0, len(clock.tickers))
	for channel := range clock.tickers {
		channels = append(channels, channel)
	}
	clock.mu.Unlock()
	for _, channel := range channels {
		select {
		case channel <- now:
		default:
			select {
			case <-channel:
			default:
			}
			channel <- now
		}
	}
}

func (clock *resizeTestClock) setNow(now time.Time) {
	clock.mu.Lock()
	clock.now = now
	clock.mu.Unlock()
}

func (clock *resizeTestClock) waitForTickerCount(t *testing.T, count int) {
	t.Helper()
	for {
		clock.mu.Lock()
		created := clock.tickerCount
		clock.mu.Unlock()
		if created >= count {
			return
		}
		select {
		case <-clock.tickerCreated:
		case <-time.After(time.Second):
			t.Fatalf("clock created %d tickers, want at least %d", created, count)
		}
	}
}

func (clock *resizeTestClock) waitForActiveTicker(t *testing.T) {
	t.Helper()
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	for {
		clock.mu.Lock()
		active := len(clock.tickers) > 0
		clock.mu.Unlock()
		if active {
			return
		}
		select {
		case <-clock.tickerCreated:
		case <-deadline.C:
			t.Fatal("clock has no active ticker for the Activity span")
		}
	}
}

func (clock *resizeTestClock) tickerCountValue() int {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	return clock.tickerCount
}

type resizeTestTicker struct {
	clock   *resizeTestClock
	channel chan time.Time
}

func (ticker resizeTestTicker) C() <-chan time.Time { return ticker.channel }

func (ticker resizeTestTicker) Stop() {
	ticker.clock.mu.Lock()
	delete(ticker.clock.tickers, ticker.channel)
	ticker.clock.mu.Unlock()
}

func newResizeHarness(t *testing.T, width int, kind terminalKind, options ...ActivitySpanOption) *resizeHarness {
	t.Helper()
	previousTerminal := isTerminal
	isTerminal = func(fd uintptr) bool { return fd == 42 }
	t.Cleanup(func() { isTerminal = previousTerminal })
	terminal := newVirtualTerminal(width, kind)
	clock := &resizeTestClock{
		now: time.Date(2026, 11, 28, 15, 0, 0, 0, time.UTC), tickerCreated: make(chan struct{}, 32),
	}
	options = append([]ActivitySpanOption{WithTerminalSize(terminal)}, options...)
	span := NewActivitySpanView(terminal, Caps{Unicode: true, Color: true}, clock, time.Second, options...)
	return &resizeHarness{t: t, terminal: terminal, clock: clock, span: span}
}

func (harness *resizeHarness) start() {
	harness.t.Helper()
	if _, err := harness.terminal.Write([]byte(historyRow + "\n")); err != nil {
		harness.t.Fatal(err)
	}
	if err := harness.span.Start(resizeSpanLabel, harness.clock.Now()); err != nil {
		harness.t.Fatalf("Start() error = %v", err)
	}
	harness.clock.waitForTickerCount(harness.t, 1)
}

func (terminal *virtualTerminal) writeCount() int {
	terminal.mu.Lock()
	defer terminal.mu.Unlock()
	return len(terminal.writes)
}

func (terminal *virtualTerminal) sizeReadCount() int {
	terminal.mu.Lock()
	defer terminal.mu.Unlock()
	return terminal.sizeReads
}

func (terminal *virtualTerminal) writesSince(index int) [][]byte {
	terminal.mu.Lock()
	defer terminal.mu.Unlock()
	writes := make([][]byte, len(terminal.writes)-index)
	for writeIndex, value := range terminal.writes[index:] {
		writes[writeIndex] = append([]byte(nil), value...)
	}
	return writes
}

// redraw fires one ticker frame and waits until the renderer finishes, so the
// test controls exactly which frames land between resizes.
func (harness *resizeHarness) redraw() {
	harness.redrawAfter(time.Second)
}

func (harness *resizeHarness) redrawAfter(elapsed time.Duration) [][]byte {
	harness.t.Helper()
	harness.clock.waitForActiveTicker(harness.t)
	beforeWrites := harness.terminal.writeCount()
	beforeReads := harness.terminal.sizeReadCount()
	harness.clock.advance(elapsed)
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	for harness.terminal.sizeReadCount() <= beforeReads && harness.terminal.writeCount() <= beforeWrites {
		select {
		case <-harness.terminal.sizeReadCh:
		case <-harness.terminal.writeCh:
		case <-deadline.C:
			harness.t.Fatal("ticker frame did not read terminal size")
		}
	}
	harness.span.renderMu.Lock()
	writes := harness.terminal.writesSince(beforeWrites)
	harness.span.renderMu.Unlock()
	return writes
}

func (harness *resizeHarness) end() {
	harness.t.Helper()
	if err := harness.span.End(harness.clock.Now(), "completed"); err != nil {
		harness.t.Fatalf("End() error = %v", err)
	}
}

func (harness *resizeHarness) writeOutput(value string) {
	harness.t.Helper()
	value = "\r" + value
	if _, err := harness.terminal.Write([]byte(value)); err != nil {
		harness.t.Fatal(err)
	}
	harness.span.RecordOutput(value)
}

func callBoundaryAfterResize(harness *resizeHarness, call func() error) {
	harness.t.Helper()
	created := harness.clock.tickerCountValue()
	done := make(chan error, 1)
	go func() { done <- call() }()
	harness.clock.waitForTickerCount(harness.t, created+1)
	advanceBoundaryClock(harness.t, harness, activitySpanResizeSettleWindow)
	if err := awaitBoundaryCall(harness.t, done); err != nil {
		harness.t.Fatalf("boundary call error = %v", err)
	}
}

func endAfterResize(harness *resizeHarness) {
	ended := harness.clock.Now()
	callBoundaryAfterResize(harness, func() error {
		return harness.span.End(ended, "completed")
	})
}

func pauseForQuestionAfterResize(harness *resizeHarness) {
	callBoundaryAfterResize(harness, harness.span.PauseForQuestion)
}

func resizeUntilBoundaryCap(t *testing.T, harness *resizeHarness, done <-chan error) {
	t.Helper()
	for step := range 10 {
		harness.terminal.resize(79 - step%2)
		advanceBoundaryClock(t, harness, 100*time.Millisecond)
		if step < 9 {
			assertBoundaryCallPending(t, done)
		}
	}
}

const (
	resizeTerminalWidth            = 26
	resizeOutcomeLineAtNarrowWidth = "1/5 — implementing the re…"
	resizeSpanLabel                = "1/5 — implementing the resize-aware live region"
)

func assertActivityOutcome(t *testing.T, screen []string) {
	t.Helper()
	if got := countRowsContaining(screen, resizeOutcomeLineAtNarrowWidth); got != 1 {
		t.Fatalf("permanent outcome rows = %d, want 1; screen = %q", got, screen)
	}
	assertRowsFit(t, screen, resizeTerminalWidth)
}

func assertResizedAnchorUnchanged(t *testing.T, before string, after []string) {
	t.Helper()
	if got := strings.Join(after, "\n"); got != before {
		t.Fatalf("screen after anchored redraw = %q, want unchanged resized screen %q", got, before)
	}
	if got := countRowsContaining(after, "1/5 —"); got != 1 {
		t.Fatalf("span label rows = %d, want 1; screen = %q", got, after)
	}
}

func countRowsContaining(screen []string, text string) int {
	count := 0
	for _, row := range screen {
		if strings.Contains(row, text) {
			count++
		}
	}
	return count
}

func assertRowsFit(t *testing.T, screen []string, width int) {
	t.Helper()
	for _, row := range screen {
		if lipgloss.Width(row) > width {
			t.Fatalf("screen row %q is %d cells wide, want at most %d; screen = %q", row, lipgloss.Width(row), width, screen)
		}
	}
}

const historyRow = "permanent history row"

func newCompactTranscriptResizeHarness(t *testing.T, width int, kind terminalKind) (*resizeHarness, *CompactTranscript) {
	t.Helper()
	transcript := NewCompactTranscript()
	harness := newResizeHarness(t, width, kind, WithCompactTranscript(transcript))
	return harness, transcript
}

type compactTranscriptSeedOptions struct {
	unicode                bool
	placeLiveFrameAtBottom bool
}

func seedCompactTranscript(t *testing.T, harness *resizeHarness, transcript *CompactTranscript, options compactTranscriptSeedOptions) {
	t.Helper()
	started := harness.clock.Now()
	if err := harness.span.Start("preparing worktree", started); err != nil {
		t.Fatal(err)
	}
	if err := harness.span.End(started.Add(2900*time.Millisecond), activityChildOutcomeCompleted); err != nil {
		t.Fatal(err)
	}
	harness.clock.setNow(started.Add(2900 * time.Millisecond))

	caps := Caps{Color: true, Width: harness.terminal.width, Unicode: options.unicode}
	renderer := NewWithCompactTranscript(harness.terminal, caps, transcript)
	if err := renderer.Banner(Banner{
		Title: "syl implement #329 — resize repaint",
		Rows: []Field{
			{Label: "implementer", Value: "codex"},
			{Label: "reviewer", Value: "claude"},
			{Label: "max iterations", Value: "3"},
			{Label: "run artifacts", Value: ".syl/runs/329"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := renderer.Section("Implementer"); err != nil {
		t.Fatal(err)
	}

	finishedAt := harness.clock.Now().Add(3 * time.Second)
	if err := harness.span.Start("1/3 — finished preparation", finishedAt); err != nil {
		t.Fatal(err)
	}
	if err := harness.span.SubagentStarted("child", "finished child activity", finishedAt); err != nil {
		t.Fatal(err)
	}
	if err := harness.span.SubagentFinished("child", finishedAt.Add(1200*time.Millisecond), activityChildOutcomeCompleted); err != nil {
		t.Fatal(err)
	}
	if err := harness.span.End(finishedAt.Add(2*time.Second), activityChildOutcomeCompleted); err != nil {
		t.Fatal(err)
	}
	if err := renderer.ReviewVerdict(ReviewVerdict{
		Status: "revise", Summary: strings.Repeat("a", 71) + " second summary row survives resizing",
		Findings: []Finding{{Kind: "nit", Location: "activity span", Issue: "keep verdict lines in compact transcript"}},
	}); err != nil {
		t.Fatal(err)
	}

	activeAt := finishedAt.Add(2 * time.Second)
	harness.clock.setNow(activeAt)
	if options.placeLiveFrameAtBottom {
		if _, err := harness.terminal.Write([]byte("shell prompt before Run\n")); err != nil {
			t.Fatal(err)
		}
		for harness.terminal.row < harness.terminal.height-1 {
			if _, err := harness.terminal.Write([]byte("\n")); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := harness.span.Start("1/3 — implementing", activeAt); err != nil {
		t.Fatal(err)
	}
}

func assertCompactTranscriptScreen(t *testing.T, screen []string, transcript *CompactTranscript, width int, liveLabel string) {
	t.Helper()
	lines := transcript.render(liveActivityFrameWidth(width))
	want := make([]string, len(lines))
	for index, line := range lines {
		want[index] = stripSGR(line)
	}
	if len(screen) != len(want)+1 {
		t.Fatalf("screen rows = %q, want transcript rows %q followed by one live row", screen, want)
	}
	for index, row := range want {
		if screen[index] != row {
			t.Fatalf("transcript row %d = %q, want %q; screen = %q", index, screen[index], row, screen)
		}
	}
	if !strings.Contains(screen[len(screen)-1], liveLabel) {
		t.Fatalf("last row = %q, want live frame %q; screen = %q", screen[len(screen)-1], liveLabel, screen)
	}
	if got := countRowsContaining(screen, liveLabel); got != 1 {
		t.Fatalf("live frame rows = %d, want 1; screen = %q", got, screen)
	}
	assertRowsFit(t, screen, width)
}

func assertCompactRepaintEscapes(t *testing.T, writes [][]byte) {
	t.Helper()
	if len(writes) != 1 {
		t.Fatalf("repaint writes = %q, want one write", writes)
	}
	value := string(writes[0])
	if !strings.Contains(value, clearScreenForRepaint) {
		t.Fatalf("repaint = %q, want ESC[H ESC[J", value)
	}
	for _, forbidden := range []string{"\x1b[2J", "\x1b[3J"} {
		if strings.Contains(value, forbidden) {
			t.Fatalf("repaint = %q, must not contain %q", value, forbidden)
		}
	}
}

func TestActivitySpanRepaintsCompactTranscriptAfterFiveSettledResizes(t *testing.T) {
	harness, transcript := newCompactTranscriptResizeHarness(t, 80, terminalKinds[0])
	seedCompactTranscript(t, harness, transcript, compactTranscriptSeedOptions{unicode: true})

	for _, width := range []int{45, 63, 38, 70, 34} {
		harness.terminal.resize(width)
		if writes := harness.redrawAfter(time.Millisecond); len(writes) != 0 {
			t.Fatalf("first resize ticker at width %d writes = %q, want no bytes", width, writes)
		}
		writes := harness.redrawAfter(250 * time.Millisecond)
		assertCompactRepaintEscapes(t, writes)
		if !strings.Contains(string(writes[0]), "\x1b[1;38;2;125;211;252m") {
			t.Fatalf("repaint = %q, want the original styled header line", writes[0])
		}
		screen := harness.terminal.screen()
		assertCompactTranscriptScreen(t, screen, transcript, width, "1/3 — implementing")
		if got := countRowsContaining(screen, "second summary"); got != 1 {
			t.Fatalf("second summary rows = %d, want 1; screen = %q", got, screen)
		}
		if got := countRowsContaining(screen, "Implementer"); got != 1 {
			t.Fatalf("Role rows = %d, want 1; screen = %q", got, screen)
		}
		if got := countRowsContaining(screen, "finished child activity"); got != 1 {
			t.Fatalf("finished child rows = %d, want 1; screen = %q", got, screen)
		}
		if got := countRowsContaining(screen, "VERDICT: revise"); got != 1 {
			t.Fatalf("review verdict rows = %d, want 1; screen = %q", got, screen)
		}
	}
}

func TestActivitySpanReturnedWidthRepaintsFrameAtBottomAfterReflow(t *testing.T) {
	harness, transcript := newCompactTranscriptResizeHarness(t, 80, terminalKinds[0])
	seedCompactTranscript(t, harness, transcript, compactTranscriptSeedOptions{unicode: true, placeLiveFrameAtBottom: true})
	if harness.terminal.row != harness.terminal.height-1 {
		t.Fatalf("initial live frame row = %d, want bottom row %d", harness.terminal.row, harness.terminal.height-1)
	}

	harness.terminal.resize(28)
	if writes := harness.redrawAfter(100 * time.Millisecond); len(writes) != 0 {
		t.Fatalf("first narrow ticker writes = %q, want no bytes", writes)
	}
	harness.terminal.resize(80)
	if writes := harness.redrawAfter(100 * time.Millisecond); len(writes) != 0 {
		t.Fatalf("returned-width ticker writes = %q, want no bytes", writes)
	}
	if writes := harness.redrawAfter(249 * time.Millisecond); len(writes) != 0 {
		t.Fatalf("ticker before settle writes = %q, want no bytes", writes)
	}
	writes := harness.redrawAfter(time.Millisecond)
	assertCompactRepaintEscapes(t, writes)
	if screen := harness.terminal.screen(); countRowsContaining(screen, "shell prompt before Run") != 0 {
		t.Fatalf("screen after returned-width repaint = %q, want prompt and stale bottom frame erased", screen)
	}
	assertCompactTranscriptScreen(t, harness.terminal.screen(), transcript, 80, "1/3 — implementing")
}

func TestActivitySpanCompactTranscriptKeepsASCIIRoleGlyphFallback(t *testing.T) {
	harness, transcript := newCompactTranscriptResizeHarness(t, 80, terminalKinds[0])
	harness.span.mu.Lock()
	harness.span.caps.Unicode = false
	harness.span.mu.Unlock()
	seedCompactTranscript(t, harness, transcript, compactTranscriptSeedOptions{})
	harness.terminal.resize(40)
	harness.redrawAfter(time.Millisecond)
	writes := harness.redrawAfter(250 * time.Millisecond)
	assertCompactRepaintEscapes(t, writes)
	if got := countRowsContaining(harness.terminal.screen(), "* Implementer"); got != 1 {
		t.Fatalf("ASCII Role rows = %d, want 1; screen = %q", got, harness.terminal.screen())
	}
	assertCompactTranscriptScreen(t, harness.terminal.screen(), transcript, 40, "1/3 — implementing")
}

// assertScreenClearedForResize checks the repaint when the test has no saved
// compact transcript, so the live frame starts at the top row.
func assertScreenClearedForResize(t *testing.T, screen []string) {
	t.Helper()
	if countRowsContaining(screen, historyRow) != 0 || len(screen) == 0 || !strings.Contains(screen[0], "1/5 — ") {
		t.Fatalf("screen = %q, want the frame alone at the top after a resize", screen)
	}
}

// assertHistoryKept checks that a redraw without a resize never reaches above
// the frame.
func assertHistoryKept(t *testing.T, screen []string) {
	t.Helper()
	if len(screen) == 0 || screen[0] != historyRow {
		t.Fatalf("screen = %q, want permanent history above the live region", screen)
	}
}

func eachTerminalKind(t *testing.T, test func(t *testing.T, kind terminalKind)) {
	for _, kind := range terminalKinds {
		t.Run(kind.name, func(t *testing.T) { test(t, kind) })
	}
}

func TestActivitySpanRepaintsAfterNarrowerResize(t *testing.T) {
	eachTerminalKind(t, func(t *testing.T, kind terminalKind) {
		harness := newResizeHarness(t, 80, kind)
		harness.start()
		harness.redraw()
		harness.terminal.resize(30)
		for range 4 {
			harness.redraw()
		}

		screen := harness.terminal.screen()
		if got := countRowsContaining(screen, "1/5 — implementing"); got != 1 {
			t.Fatalf("label rows = %d, want 1; screen = %q", got, screen)
		}
		assertRowsFit(t, screen, 30)
		assertScreenClearedForResize(t, screen)
	})
}

func TestActivitySpanWaitsForWidthToSettleBeforeRedrawing(t *testing.T) {
	harness := newResizeHarness(t, 120, terminalKinds[0])
	harness.start()
	if writes := harness.redrawAfter(100 * time.Millisecond); len(writes) != 1 {
		t.Fatalf("baseline ticker writes = %d, want 1", len(writes))
	}
	before := activitySpanRow(t, harness.terminal.screen())
	harness.terminal.resize(119)
	if writes := harness.redrawAfter(100 * time.Millisecond); len(writes) != 0 {
		t.Fatalf("first unsettled ticker writes = %q, want no bytes", writes)
	}
	harness.terminal.resize(120)
	if writes := harness.redrawAfter(100 * time.Millisecond); len(writes) != 0 {
		t.Fatalf("return-to-original ticker writes = %q, want no bytes", writes)
	}
	if writes := harness.redrawAfter(249 * time.Millisecond); len(writes) != 0 {
		t.Fatalf("ticker before settle window writes = %q, want no bytes", writes)
	}
	writes := harness.redrawAfter(time.Millisecond)
	if len(writes) != 1 {
		t.Fatalf("first settled ticker writes = %d, want one redraw", len(writes))
	}
	assertCompactRepaintEscapes(t, writes)
	after := activitySpanRow(t, harness.terminal.screen())
	assertScreenClearedForResize(t, harness.terminal.screen())
	if got := countRowsContaining(harness.terminal.screen(), "1/5 — implementing"); got != 1 {
		t.Fatalf("live span rows = %d, want 1; screen = %q", got, harness.terminal.screen())
	}
	if spinnerOf(after) == spinnerOf(before) {
		t.Fatalf("settled spinner = %q, want a frame different from %q", spinnerOf(after), spinnerOf(before))
	}
	if elapsedOf(after) == elapsedOf(before) {
		t.Fatalf("settled elapsed time = %q, want a value different from %q", elapsedOf(after), elapsedOf(before))
	}
}

func TestActivitySpanEndWaitsForResizeBounceToSettleAndRepaints(t *testing.T) {
	for _, test := range []struct {
		name      string
		finalSize int
	}{
		{name: "returns to original width", finalSize: 80},
		{name: "settles at a new width", finalSize: resizeTerminalWidth},
	} {
		t.Run(test.name, func(t *testing.T) {
			transcript := NewCompactTranscript()
			harness := newResizeHarness(t, 80, terminalKinds[0], WithCompactTranscript(transcript))
			transcript.record([]outputLine{{text: historyRow}})
			harness.start()
			started := harness.clock.Now()
			beforeWrites := harness.terminal.writeCount()
			harness.terminal.resize(79)
			done := make(chan error, 1)
			go func() { done <- harness.span.End(started.Add(2*time.Second), "completed") }()
			harness.clock.waitForTickerCount(t, 2)

			advanceBoundaryClock(t, harness, 100*time.Millisecond)
			assertBoundaryCallPending(t, done)
			harness.terminal.resize(test.finalSize)
			advanceBoundaryClock(t, harness, 100*time.Millisecond)
			assertBoundaryCallPending(t, done)
			advanceBoundaryClock(t, harness, 249*time.Millisecond)
			assertBoundaryCallPending(t, done)
			advanceBoundaryClock(t, harness, time.Millisecond)
			if err := awaitBoundaryCall(t, done); err != nil {
				t.Fatalf("End() error = %v", err)
			}

			if elapsed := harness.clock.Now().Sub(started); elapsed != 450*time.Millisecond {
				t.Fatalf("End() returned after %s of Clock time, want 450ms", elapsed)
			}
			writes := harness.terminal.writesSince(beforeWrites)
			assertCompactRepaintEscapes(t, writes)
			if strings.Contains(string(writes[0]), "\x1b[2J") {
				t.Fatalf("End() repaint = %q, must not use ESC[2J", writes[0])
			}
			screen := harness.terminal.screen()
			if len(screen) < 2 || screen[0] != historyRow {
				t.Fatalf("screen after End() = %q, want compact transcript followed by permanent outcome", screen)
			}
			outcomeLabel := resizeSpanLabel
			if test.finalSize == resizeTerminalWidth {
				outcomeLabel = resizeOutcomeLineAtNarrowWidth
			}
			if got := countRowsContaining(screen, outcomeLabel); got != 1 {
				t.Fatalf("outcome rows = %d, want one; screen = %q", got, screen)
			}
			assertNoLiveActivityRows(t, screen)
			assertRowsFit(t, screen, test.finalSize)
		})
	}
}

func TestActivitySpanEndUsesAlreadySettledResizeWithoutWaiting(t *testing.T) {
	transcript := NewCompactTranscript()
	harness := newResizeHarness(t, 80, terminalKinds[0], WithCompactTranscript(transcript))
	transcript.record([]outputLine{{text: historyRow}})
	harness.start()
	harness.terminal.resize(79)
	if writes := harness.redrawAfter(100 * time.Millisecond); len(writes) != 0 {
		t.Fatalf("first unsettled ticker writes = %q, want no bytes", writes)
	}

	beforeReturn := harness.clock.Now().Add(250 * time.Millisecond)
	harness.clock.setNow(beforeReturn)
	tickerCount := harness.clock.tickerCountValue()
	beforeWrites := harness.terminal.writeCount()
	harness.end()
	if got := harness.clock.Now(); !got.Equal(beforeReturn) {
		t.Fatalf("End() waited after the resize was already settled: Clock advanced to %s, want %s", got, beforeReturn)
	}
	if got := harness.clock.tickerCountValue(); got != tickerCount {
		t.Fatalf("End() created %d Clock tickers after the resize was settled, want none", got-tickerCount)
	}
	writes := harness.terminal.writesSince(beforeWrites)
	assertCompactRepaintEscapes(t, writes)
	if strings.Contains(string(writes[0]), "\x1b[2J") {
		t.Fatalf("End() repaint = %q, must not use ESC[2J", writes[0])
	}
	screen := harness.terminal.screen()
	if screen[0] != historyRow || countRowsContaining(screen, resizeSpanLabel) != 1 {
		t.Fatalf("screen after already-settled End() = %q, want compact transcript and one outcome", screen)
	}
}

func TestActivitySpanEndResizeSettleCapWritesBelowOldFrame(t *testing.T) {
	harness := newResizeHarness(t, 80, terminalKinds[0])
	harness.start()
	started := harness.clock.Now()
	beforeWrites := harness.terminal.writeCount()
	harness.terminal.resize(79)
	done := make(chan error, 1)
	go func() { done <- harness.span.End(started.Add(2*time.Second), "completed") }()
	harness.clock.waitForTickerCount(t, 2)

	resizeUntilBoundaryCap(t, harness, done)
	if err := awaitBoundaryCall(t, done); err != nil {
		t.Fatalf("End() error = %v", err)
	}
	if elapsed := harness.clock.Now().Sub(started); elapsed != time.Second {
		t.Fatalf("End() returned after %s of Clock time, want the 1s cap", elapsed)
	}
	writes := harness.terminal.writesSince(beforeWrites)
	if len(writes) != 1 {
		t.Fatalf("End() timeout writes = %q, want one fallback write", writes)
	}
	if strings.ContainsAny(stripSGR(string(writes[0])), "\x1b") {
		t.Fatalf("End() timeout fallback = %q, want no cursor addressing or screen clear", writes[0])
	}
	screen := harness.terminal.screen()
	oldFrame := rowIndexContaining(screen, "1/5 — implementing")
	outcome := rowIndexStartingWith(screen, resizeSpanLabel)
	if oldFrame < 0 || outcome <= oldFrame {
		t.Fatalf("screen after capped End() = %q, want outcome below the old frame", screen)
	}
	assertRowsFit(t, screen, harness.terminal.width)
}

func TestActivitySpanPauseForQuestionWaitsAndRepaintsSettledSize(t *testing.T) {
	transcript := NewCompactTranscript()
	harness := newResizeHarness(t, 80, terminalKinds[0], WithCompactTranscript(transcript))
	transcript.record([]outputLine{{text: historyRow}})
	harness.start()
	started := harness.clock.Now()
	beforeWrites := harness.terminal.writeCount()
	harness.terminal.resize(79)
	done := make(chan error, 1)
	go func() { done <- harness.span.PauseForQuestion() }()
	harness.clock.waitForTickerCount(t, 2)

	harness.terminal.resize(79)
	advanceBoundaryClock(t, harness, 100*time.Millisecond)
	assertBoundaryCallPending(t, done)
	harness.terminal.resize(resizeTerminalWidth)
	advanceBoundaryClock(t, harness, 100*time.Millisecond)
	assertBoundaryCallPending(t, done)
	advanceBoundaryClock(t, harness, 250*time.Millisecond)
	if err := awaitBoundaryCall(t, done); err != nil {
		t.Fatalf("PauseForQuestion() error = %v", err)
	}
	if elapsed := harness.clock.Now().Sub(started); elapsed != 450*time.Millisecond {
		t.Fatalf("PauseForQuestion() returned after %s of Clock time, want 450ms", elapsed)
	}
	writes := harness.terminal.writesSince(beforeWrites)
	assertCompactRepaintEscapes(t, writes)
	if strings.Contains(string(writes[0]), "\x1b[2J") {
		t.Fatalf("PauseForQuestion() repaint = %q, must not use ESC[2J", writes[0])
	}
	screen := harness.terminal.screen()
	if len(screen) != 2 || screen[0] != historyRow || screen[1] != resizeOutcomeLineAtNarrowWidth {
		t.Fatalf("screen after PauseForQuestion() = %q, want compact transcript followed by static Role label", screen)
	}
	assertRowsFit(t, screen, resizeTerminalWidth)
}

func TestActivitySpanAnchoredBoundaryKeepsVerboseOutputAfterResizeBounce(t *testing.T) {
	for _, method := range []string{"End", "PauseForQuestion"} {
		t.Run(method, func(t *testing.T) {
			harness := newResizeHarness(t, 90, terminalKinds[0])
			harness.start()
			harness.span.Pause()
			harness.writeOutput("verbose output survives a returned resize")
			started := harness.clock.Now()
			beforeWrites := harness.terminal.writeCount()
			harness.terminal.resize(89)
			done := make(chan error, 1)
			if method == "End" {
				go func() { done <- harness.span.End(started.Add(2*time.Second), "completed") }()
			} else {
				go func() { done <- harness.span.PauseForQuestion() }()
			}
			harness.clock.waitForTickerCount(t, 2)

			advanceBoundaryClock(t, harness, 100*time.Millisecond)
			assertBoundaryCallPending(t, done)
			harness.terminal.resize(90)
			advanceBoundaryClock(t, harness, 100*time.Millisecond)
			assertBoundaryCallPending(t, done)
			advanceBoundaryClock(t, harness, 249*time.Millisecond)
			assertBoundaryCallPending(t, done)
			advanceBoundaryClock(t, harness, time.Millisecond)
			if err := awaitBoundaryCall(t, done); err != nil {
				t.Fatalf("%s() error = %v", method, err)
			}

			writes := harness.terminal.writesSince(beforeWrites)
			for _, write := range writes {
				if strings.Contains(string(write), clearScreenForRepaint) {
					t.Fatalf("%s() cleared verbose output during anchored resize: %q", method, write)
				}
			}
			screen := harness.terminal.screen()
			if got := countRowsContaining(screen, "verbose output survives a returned resize"); got != 1 {
				t.Fatalf("screen after %s() = %q, want verbose output preserved", method, screen)
			}
			if got := countRowsContaining(screen, resizeSpanLabel); got != 1 {
				t.Fatalf("screen after %s() has %d Role/outcome rows, want one: %q", method, got, screen)
			}
		})
	}
}

func TestActivitySpanPauseForQuestionResizeSettleCapWritesBelowOldFrame(t *testing.T) {
	harness := newResizeHarness(t, 80, terminalKinds[0])
	harness.start()
	started := harness.clock.Now()
	beforeWrites := harness.terminal.writeCount()
	harness.terminal.resize(79)
	done := make(chan error, 1)
	go func() { done <- harness.span.PauseForQuestion() }()
	harness.clock.waitForTickerCount(t, 2)

	resizeUntilBoundaryCap(t, harness, done)
	if err := awaitBoundaryCall(t, done); err != nil {
		t.Fatalf("PauseForQuestion() error = %v", err)
	}
	if elapsed := harness.clock.Now().Sub(started); elapsed != time.Second {
		t.Fatalf("PauseForQuestion() returned after %s of Clock time, want the 1s cap", elapsed)
	}
	writes := harness.terminal.writesSince(beforeWrites)
	if len(writes) != 1 || strings.ContainsAny(string(writes[0]), "\x1b") {
		t.Fatalf("PauseForQuestion() timeout writes = %q, want one non-addressing fallback write", writes)
	}
	screen := harness.terminal.screen()
	frame := rowIndexContaining(screen, "1/5 — implementing")
	if frame < 0 || len(screen) == 0 || len(screen)-1 <= frame || screen[len(screen)-1] != resizeSpanLabel {
		t.Fatalf("screen after capped PauseForQuestion() = %q, want static label below the old frame", screen)
	}
}

func TestActivitySpanPauseWaitsForSettledGeometryBeforeAnchoring(t *testing.T) {
	transcript := NewCompactTranscript()
	harness := newResizeHarness(t, 80, terminalKinds[0], WithCompactTranscript(transcript))
	transcript.record([]outputLine{{text: historyRow}})
	harness.start()
	started := harness.clock.Now()
	done := make(chan error, 1)
	harness.terminal.resize(resizeTerminalWidth)
	go func() { harness.span.Pause(); done <- nil }()
	harness.clock.waitForTickerCount(t, 2)

	advanceBoundaryClock(t, harness, 250*time.Millisecond)
	if err := awaitBoundaryCall(t, done); err != nil {
		t.Fatalf("Pause() error = %v", err)
	}
	if elapsed := harness.clock.Now().Sub(started); elapsed != 250*time.Millisecond {
		t.Fatalf("Pause() returned after %s of Clock time, want 250ms", elapsed)
	}
	if !harness.span.anchored || !harness.span.anchorVisible || harness.span.renderedGeometry.width != resizeTerminalWidth {
		t.Fatalf("Pause() anchor state = anchored:%v visible:%v geometry:%#v, want visible anchor at settled width %d",
			harness.span.anchored, harness.span.anchorVisible, harness.span.renderedGeometry, resizeTerminalWidth)
	}
	if harness.span.rowsBelow != harness.span.renderedRows {
		t.Fatalf("Pause() rowsBelow = %d, want renderedRows from settled frame %d", harness.span.rowsBelow, harness.span.renderedRows)
	}
	screen := harness.terminal.screen()
	if len(screen) != 2 || screen[0] != historyRow || !strings.Contains(screen[1], "1/5 — implement") {
		t.Fatalf("screen after settled Pause() = %q, want compact transcript and one settled live frame", screen)
	}
	assertRowsFit(t, screen, resizeTerminalWidth)
}

func TestActivitySpanPauseResizeSettleCapUsesAnchoredFallback(t *testing.T) {
	harness := newResizeHarness(t, 80, terminalKinds[0])
	harness.start()
	started := harness.clock.Now()
	done := make(chan error, 1)
	harness.terminal.resize(79)
	go func() { harness.span.Pause(); done <- nil }()
	harness.clock.waitForTickerCount(t, 2)

	resizeUntilBoundaryCap(t, harness, done)
	if err := awaitBoundaryCall(t, done); err != nil {
		t.Fatalf("Pause() error = %v", err)
	}
	if elapsed := harness.clock.Now().Sub(started); elapsed != time.Second {
		t.Fatalf("Pause() returned after %s of Clock time, want the 1s cap", elapsed)
	}
	if !harness.span.anchored || harness.span.anchorVisible || !harness.span.anchorResizeDetected {
		t.Fatalf("Pause() timeout anchor state = anchored:%v visible:%v resizeDetected:%v, want safe post-resize fallback",
			harness.span.anchored, harness.span.anchorVisible, harness.span.anchorResizeDetected)
	}
	harness.writeOutput("verbose output after capped Pause")
	harness.span.Resume()
	harness.span.Tool("Bash", "redraw after capped Pause")
	harness.redrawAfter(250 * time.Millisecond)
	harness.end()
	screen := harness.terminal.screen()
	prose := rowIndexContaining(screen, "verbose output after capped Pause")
	outcome := rowIndexStartingWith(screen, resizeSpanLabel)
	if prose < 0 || outcome <= prose {
		t.Fatalf("screen after capped anchored fallback = %q, want outcome below verbose output", screen)
	}
}

func TestActivitySpanBoundaryCallsDoNotWaitWhenGeometryIsSettled(t *testing.T) {
	for _, method := range []string{"End", "PauseForQuestion", "Pause"} {
		t.Run(method, func(t *testing.T) {
			harness := newResizeHarness(t, 80, terminalKinds[0])
			harness.start()
			before := harness.clock.Now()
			switch method {
			case "End":
				harness.end()
			case "PauseForQuestion":
				if err := harness.span.PauseForQuestion(); err != nil {
					t.Fatalf("PauseForQuestion() error = %v", err)
				}
			case "Pause":
				harness.span.Pause()
			}
			if got := harness.clock.Now(); !got.Equal(before) {
				t.Fatalf("%s() advanced Clock from %s to %s despite settled geometry", method, before, got)
			}
		})
	}
}

func TestActivitySpanBoundaryCallsDoNotWaitForRedirectedOutput(t *testing.T) {
	clock := &resizeTestClock{
		now: time.Date(2026, 11, 28, 15, 0, 0, 0, time.UTC), tickerCreated: make(chan struct{}, 4),
	}
	var output strings.Builder
	span := NewActivitySpanView(&output, Caps{Width: 80}, clock, time.Second)
	started := clock.Now()
	if err := span.Start("redirected", started); err != nil {
		t.Fatal(err)
	}
	span.Pause()
	if err := span.PauseForQuestion(); err != nil {
		t.Fatalf("PauseForQuestion() error = %v", err)
	}
	if err := span.End(clock.Now(), "completed"); err != nil {
		t.Fatalf("End() error = %v", err)
	}
	if got := output.String(); got != "starting redirected\nfinished redirected — completed (0.0s)\n" {
		t.Fatalf("redirected Activity span = %q, want the existing start and outcome lines", got)
	}
	if got := clock.tickerCountValue(); got != 0 {
		t.Fatalf("redirected boundary calls created %d Clock tickers, want none", got)
	}
	if got := clock.Now(); !got.Equal(started) {
		t.Fatalf("redirected boundary calls advanced Clock from %s to %s", started, got)
	}
}

func advanceBoundaryClock(t *testing.T, harness *resizeHarness, elapsed time.Duration) {
	t.Helper()
	reads := harness.terminal.sizeReadCount()
	harness.clock.advance(elapsed)
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	for harness.terminal.sizeReadCount() <= reads {
		select {
		case <-harness.terminal.sizeReadCh:
		case <-deadline.C:
			t.Fatal("boundary wait did not read terminal size after Clock advance")
		}
	}
}

func assertBoundaryCallPending(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("boundary call returned before it was settled: %v", err)
	default:
	}
}

func awaitBoundaryCall(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("boundary call did not return after its settle condition")
		return nil
	}
}

func assertNoLiveActivityRows(t *testing.T, screen []string) {
	t.Helper()
	for _, frame := range activityFrames {
		if got := countRowsContaining(screen, frame); got != 0 {
			t.Fatalf("live frame %q remains in screen %q", frame, screen)
		}
	}
}

func TestActivitySpanElapsedAfterQuestionIncludesResizeSettle(t *testing.T) {
	harness := newResizeHarness(t, 120, terminalKinds[0])
	started := harness.clock.Now()
	harness.start()
	harness.redrawAfter(100 * time.Millisecond)
	harness.terminal.resize(119)
	harness.redrawAfter(100 * time.Millisecond)
	harness.terminal.resize(120)
	harness.redrawAfter(100 * time.Millisecond)
	harness.redrawAfter(250 * time.Millisecond)

	if err := harness.span.PauseForQuestion(); err != nil {
		t.Fatalf("PauseForQuestion() error = %v", err)
	}
	if _, err := harness.terminal.Write([]byte("\rawaiting answer\n")); err != nil {
		t.Fatal(err)
	}
	if err := harness.span.ResumeAfterQuestion(); err != nil {
		t.Fatalf("ResumeAfterQuestion() error = %v", err)
	}
	row := liveActivitySpanRow(t, harness.terminal.screen())
	want := "(" + formatElapsed(harness.clock.Now().Sub(started)) + ")"
	if !strings.Contains(row, want) {
		t.Fatalf("live span after question = %q, want wall-clock elapsed %s", row, want)
	}
}

func TestActivitySpanEndAndChildTimersIncludeResizeSettle(t *testing.T) {
	harness := newResizeHarness(t, 120, terminalKinds[0])
	started := harness.clock.Now()
	harness.start()
	harness.redrawAfter(100 * time.Millisecond)
	childStarted := harness.clock.Now()
	if err := harness.span.SubagentStarted("child", "Child timer", childStarted); err != nil {
		t.Fatal(err)
	}
	harness.terminal.resize(119)
	harness.redrawAfter(100 * time.Millisecond)
	harness.terminal.resize(120)
	harness.redrawAfter(100 * time.Millisecond)
	harness.redrawAfter(250 * time.Millisecond)

	parentElapsed := formatElapsed(harness.clock.Now().Sub(started))
	childElapsed := formatElapsed(harness.clock.Now().Sub(childStarted))
	liveScreen := harness.terminal.screen()
	if !strings.Contains(activitySpanRow(t, liveScreen), "("+parentElapsed+")") {
		t.Fatalf("live parent row = %q, want wall-clock elapsed %s", activitySpanRow(t, liveScreen), parentElapsed)
	}
	if rowIndexContaining(liveScreen, "Child timer ("+childElapsed+")") < 0 {
		t.Fatalf("live children = %q, want wall-clock child elapsed %s", liveScreen, childElapsed)
	}

	harness.end()
	permanentScreen := harness.terminal.screen()
	if rowIndexContaining(permanentScreen, resizeSpanLabel+" ("+parentElapsed+")") < 0 {
		t.Fatalf("permanent parent line = %q, want ended - started = %s", permanentScreen, parentElapsed)
	}
	if rowIndexContaining(permanentScreen, "- Child timer ("+childElapsed+")") < 0 {
		t.Fatalf("permanent child line = %q, want ended - started = %s", permanentScreen, childElapsed)
	}
}

func TestActivitySpanDragWaitsForStableWidthOnReflowingTerminals(t *testing.T) {
	for _, model := range []struct {
		name string
		kind terminalKind
	}{
		{name: "iTerm2 reflow", kind: terminalKinds[0]},
		{name: "Terminal.app reflow", kind: terminalKinds[2]},
	} {
		t.Run(model.name, func(t *testing.T) {
			kind := model.kind
			harness := newResizeHarness(t, 120, kind)
			harness.start()
			for frame := range 10 {
				harness.terminal.resize(119 - frame)
				if writes := harness.redrawAfter(100 * time.Millisecond); len(writes) != 0 {
					t.Fatalf("drag ticker %d writes = %q, want no bytes", frame+1, writes)
				}
			}
			if writes := harness.redrawAfter(249 * time.Millisecond); len(writes) != 0 {
				t.Fatalf("ticker before settle window writes = %q, want no bytes", writes)
			}
			writes := harness.redrawAfter(time.Millisecond)
			if len(writes) != 1 {
				t.Fatalf("first settled ticker writes = %d, want one redraw", len(writes))
			}
			assertCompactRepaintEscapes(t, writes)
			screen := harness.terminal.screen()
			if len(screen) != 1 || countRowsContaining(screen, "1/5 — implementing") != 1 {
				t.Fatalf("screen after settled resize = %q, want exactly one live span row", screen)
			}
			assertRowsFit(t, screen, 110)
		})
	}
}

func TestActivitySpanUnanchoredHeightResizeDoesNotWaitOrClear(t *testing.T) {
	harness := newResizeHarness(t, 80, terminalKinds[0])
	harness.start()
	harness.terminal.resizeHeight(10)
	writes := harness.redrawAfter(100 * time.Millisecond)
	if len(writes) != 1 {
		t.Fatalf("height-only ticker writes = %d, want one immediate frame", len(writes))
	}
	if strings.Contains(string(writes[0]), "\x1b[2J") {
		t.Fatalf("height-only redraw = %q, want no screen clear", writes[0])
	}
	assertHistoryKept(t, harness.terminal.screen())
	if got := countRowsContaining(harness.terminal.screen(), "1/5 — implementing"); got != 1 {
		t.Fatalf("live span rows = %d, want 1; screen = %q", got, harness.terminal.screen())
	}
}

func TestActivitySpanLongLiveGistKeepsOneLabelRow(t *testing.T) {
	for _, kind := range terminalKinds {
		t.Run(kind.name, func(t *testing.T) {
			const width = 40
			harness := newResizeHarness(t, width, kind)
			harness.start()
			harness.span.Tool("Bash", strings.Repeat("g", width*2))
			for range 5 {
				harness.redrawAfter(100 * time.Millisecond)
			}

			screen := harness.terminal.screen()
			if got := countRowsContaining(screen, "1/5 — implementing"); got != 1 {
				t.Fatalf("live span label rows = %d, want 1 after a near-width gist redraw; screen = %q", got, screen)
			}
			assertRowsFit(t, screen, width)
		})
	}
}

func TestActivitySpanZeroWidthDoesNotStartResizeSettle(t *testing.T) {
	harness := newResizeHarness(t, 80, terminalKinds[0])
	harness.start()
	harness.terminal.reportSizeAs(0, virtualTerminalHeight)
	writes := harness.redrawAfter(100 * time.Millisecond)
	if len(writes) != 1 {
		t.Fatalf("ticker after invalid size read writes = %d, want immediate frame using last known size", len(writes))
	}
	if strings.Contains(string(writes[0]), "\x1b[2J") {
		t.Fatalf("invalid size read redraw = %q, want no resize clear", writes[0])
	}
	harness.terminal.resize(70)
	if writes := harness.redrawAfter(100 * time.Millisecond); len(writes) != 0 {
		t.Fatalf("first valid changed size ticker writes = %q, want resize settle to start", writes)
	}
}

func TestActivitySpanKeepsValidWidthWhenHeightReadIsZero(t *testing.T) {
	harness := newResizeHarness(t, 90, terminalKinds[0])
	harness.start()
	harness.terminal.resize(70)
	harness.terminal.resizeHeight(0)
	harness.redrawAfter(100 * time.Millisecond)
	harness.span.mu.Lock()
	width, height := harness.span.caps.Width, harness.span.caps.Height
	harness.span.mu.Unlock()
	if width != 70 || height != virtualTerminalHeight {
		t.Fatalf("remembered geometry after zero-height read = %dx%d, want 70x%d", width, height, virtualTerminalHeight)
	}
}

func TestActivitySpanAnchoredWidthBounceRedrawsAtAnchorAfterSettle(t *testing.T) {
	harness := newAnchoredResizeHarness(t, terminalKinds[0])
	before := harness.terminal.screen()
	beforeSpanRow := rowIndexContaining(before, "1/5 — implementing")
	beforeProseRow := rowIndexContaining(before, "anchored prose")
	harness.terminal.resize(89)
	if writes := harness.redrawAfter(100 * time.Millisecond); len(writes) != 0 {
		t.Fatalf("first unsettled anchored ticker writes = %q, want no bytes", writes)
	}
	harness.terminal.resize(90)
	if writes := harness.redrawAfter(100 * time.Millisecond); len(writes) != 0 {
		t.Fatalf("return-to-original anchored ticker writes = %q, want no bytes", writes)
	}
	if writes := harness.redrawAfter(249 * time.Millisecond); len(writes) != 0 {
		t.Fatalf("anchored ticker before settle window writes = %q, want no bytes", writes)
	}
	writes := harness.redrawAfter(time.Millisecond)
	if len(writes) != 1 {
		t.Fatalf("first settled anchored ticker writes = %d, want one redraw", len(writes))
	}
	if strings.Contains(string(writes[0]), "\x1b[2J") {
		t.Fatalf("anchored return-to-original redraw = %q, want in-place redraw", writes[0])
	}
	after := harness.terminal.screen()
	if got := rowIndexContaining(after, "1/5 — implementing"); got != beforeSpanRow {
		t.Fatalf("live span row = %d, want original anchor row %d; screen = %q", got, beforeSpanRow, after)
	}
	if got := rowIndexContaining(after, "anchored prose"); got != beforeProseRow {
		t.Fatalf("prose row = %d, want original row %d; screen = %q", got, beforeProseRow, after)
	}
}

func TestActivitySpanAnchoredSettledResizeUsesPostResizeFallback(t *testing.T) {
	harness := newAnchoredResizeHarness(t, terminalKinds[2])
	started := harness.clock.Now()
	harness.terminal.resize(80)
	if writes := harness.redrawAfter(100 * time.Millisecond); len(writes) != 0 {
		t.Fatalf("first unsettled anchored ticker writes = %q, want no bytes", writes)
	}
	if writes := harness.redrawAfter(250 * time.Millisecond); len(writes) != 0 {
		t.Fatalf("settled anchored resize ticker writes = %q, want the existing fallback to defer output", writes)
	}
	harness.end()
	screen := harness.terminal.screen()
	proseRow := rowIndexContaining(screen, "anchored prose")
	outcomeRow := rowIndexContaining(screen, resizeSpanLabel+" ("+formatElapsed(harness.clock.Now().Sub(started))+")")
	if proseRow < 0 || outcomeRow <= proseRow {
		t.Fatalf("screen after anchored resize fallback = %q, want permanent span line below prose", screen)
	}
	assertRowsFit(t, screen, 80)
}

func TestActivitySpanAnchoredOutputDuringResizeBounceUsesFallback(t *testing.T) {
	harness := newAnchoredResizeHarness(t, terminalKinds[0])
	started := harness.clock.Now()
	harness.terminal.resize(89)
	if writes := harness.redrawAfter(100 * time.Millisecond); len(writes) != 0 {
		t.Fatalf("first unsettled anchored ticker writes = %q, want no bytes", writes)
	}
	harness.writeOutput("output recorded during resize")
	harness.terminal.resize(90)
	if writes := harness.redrawAfter(100 * time.Millisecond); len(writes) != 0 {
		t.Fatalf("return-to-original anchored ticker writes = %q, want no bytes", writes)
	}
	if writes := harness.redrawAfter(250 * time.Millisecond); len(writes) != 0 {
		t.Fatalf("settled anchored resize with output writes = %q, want fallback without addressing the anchor", writes)
	}
	harness.end()
	screen := harness.terminal.screen()
	proseRow := rowIndexContaining(screen, "output recorded during resize")
	outcomeRow := rowIndexContaining(screen, resizeSpanLabel+" ("+formatElapsed(harness.clock.Now().Sub(started))+")")
	if proseRow < 0 || outcomeRow <= proseRow {
		t.Fatalf("screen after anchored output fallback = %q, want permanent span line below recorded output", screen)
	}
}

func newAnchoredResizeHarness(t *testing.T, kind terminalKind) *resizeHarness {
	t.Helper()
	harness := newResizeHarness(t, 90, kind)
	harness.start()
	harness.span.Pause()
	harness.writeOutput("anchored prose remains below the span")
	harness.span.Resume()
	return harness
}

func rowIndexContaining(screen []string, text string) int {
	for index, row := range screen {
		if strings.Contains(row, text) {
			return index
		}
	}
	return -1
}

func rowIndexStartingWith(screen []string, text string) int {
	for index, row := range screen {
		if strings.HasPrefix(row, text) {
			return index
		}
	}
	return -1
}

func activitySpanRow(t *testing.T, screen []string) string {
	t.Helper()
	for _, row := range screen {
		if strings.Contains(row, "1/5 — implementing") {
			return row
		}
	}
	t.Fatalf("screen = %q, want a live span row", screen)
	return ""
}

func liveActivitySpanRow(t *testing.T, screen []string) string {
	t.Helper()
	for index := len(screen) - 1; index >= 0; index-- {
		if strings.Contains(screen[index], "1/5 — implementing") && strings.Contains(screen[index], " (") {
			return screen[index]
		}
	}
	t.Fatalf("screen = %q, want a live span row with elapsed time", screen)
	return ""
}

func spinnerOf(row string) string {
	return strings.Fields(row)[0]
}

func elapsedOf(row string) string {
	start := strings.LastIndex(row, " (")
	if start == -1 {
		return ""
	}
	return row[start+2:]
}

func TestActivitySpanShowsFullLabelAfterWiderResize(t *testing.T) {
	eachTerminalKind(t, func(t *testing.T, kind terminalKind) {
		harness := newResizeHarness(t, 30, kind)
		harness.start()
		harness.redraw()
		harness.terminal.resize(100)
		harness.redraw()
		harness.redraw()

		screen := harness.terminal.screen()
		if got := countRowsContaining(screen, resizeSpanLabel); got != 1 {
			t.Fatalf("full label rows = %d, want 1; screen = %q", got, screen)
		}
		if len(screen) != 1 {
			t.Fatalf("screen = %q, want one live row only", screen)
		}
		assertScreenClearedForResize(t, screen)
	})
}

func TestActivitySpanRepaintsMultiRowFrameAfterResize(t *testing.T) {
	eachTerminalKind(t, func(t *testing.T, kind terminalKind) {
		harness := newResizeHarness(t, 90, kind)
		harness.start()
		harness.span.Tool("Bash", "go test ./internal/ui/... -run TestActivitySpan -count=1")
		if err := harness.span.SubagentStarted("a", "explore the live region code", harness.clock.Now()); err != nil {
			t.Fatal(err)
		}
		if err := harness.span.SubagentStarted("b", "review the terminal emulator", harness.clock.Now()); err != nil {
			t.Fatal(err)
		}
		harness.redraw()
		harness.terminal.resize(28)
		harness.redraw()
		harness.redraw()
		harness.terminal.resize(60)
		harness.redraw()
		harness.terminal.resize(24)
		harness.redraw()
		harness.redraw()

		screen := harness.terminal.screen()
		for _, text := range []string{"1/5 — impl", "└ Bash", "explore", "review"} {
			if got := countRowsContaining(screen, text); got != 1 {
				t.Fatalf("rows containing %q = %d, want 1; screen = %q", text, got, screen)
			}
		}
		assertRowsFit(t, screen, 24)
		assertScreenClearedForResize(t, screen)
	})
}

func TestActivitySpanEndWritesPermanentLineAtWidthOfEnd(t *testing.T) {
	eachTerminalKind(t, func(t *testing.T, kind terminalKind) {
		harness := newResizeHarness(t, 90, kind)
		harness.start()
		harness.span.Tool("Bash", "go test ./internal/ui/... -run TestActivitySpan -count=1")
		harness.redraw()
		harness.terminal.resize(26)
		endAfterResize(harness)

		screen := harness.terminal.screen()
		live := 0
		for _, frame := range activityFrames {
			live += countRowsContaining(screen, frame)
		}
		if live != 0 || countRowsContaining(screen, "└") != 0 {
			t.Fatalf("screen = %q, want no live-frame rows after End", screen)
		}
		if got := countRowsContaining(screen, "1/5 — implementing"); got != 1 {
			t.Fatalf("permanent label rows = %d, want 1; screen = %q", got, screen)
		}
		assertRowsFit(t, screen, 26)
		assertScreenClearedForResize(t, screen)
	})
}

type failingTerminalSize struct {
	width int
	err   error
}

func (size failingTerminalSize) Size() (int, int, error) { return size.width, 0, size.err }

// flakyTerminalSize reports a real width once, then fails like a terminal
// whose size query starts erroring mid-Run.
type flakyTerminalSize struct {
	mu      sync.Mutex
	first   int
	queried bool
	failure failingTerminalSize
}

func (size *flakyTerminalSize) Size() (int, int, error) {
	size.mu.Lock()
	defer size.mu.Unlock()
	if size.queried {
		return size.failure.Size()
	}
	size.queried = true
	return size.first, 24, nil
}

func TestActivitySpanKeepsLastKnownSizeWhenSizeQueryFails(t *testing.T) {
	for name, failure := range map[string]failingTerminalSize{
		"error":      {err: errors.New("no terminal")},
		"zero width": {width: 0},
	} {
		t.Run(name, func(t *testing.T) {
			size := &flakyTerminalSize{first: 40, failure: failure}
			harness := newResizeHarness(t, 40, terminalKinds[0], WithTerminalSize(size))
			harness.start()
			for range 3 {
				harness.redraw()
			}

			screen := harness.terminal.screen()
			if got := countRowsContaining(screen, "1/5 — implementing"); got != 1 {
				t.Fatalf("label rows = %d, want 1; screen = %q", got, screen)
			}
			assertRowsFit(t, screen, 40)
		})
	}
}

func TestActivitySpanRendersUntruncatedWhenNoSizeIsKnown(t *testing.T) {
	harness := newResizeHarness(t, 200, terminalKinds[0], WithTerminalSize(failingTerminalSize{err: errors.New("no terminal")}))
	harness.start()
	harness.redraw()
	harness.redraw()

	screen := harness.terminal.screen()
	if got := countRowsContaining(screen, resizeSpanLabel); got != 1 {
		t.Fatalf("full label rows = %d, want 1; screen = %q", got, screen)
	}
}

func TestActivitySpanRepaintsWhenTerminalReflowsBeforeReportingSize(t *testing.T) {
	eachTerminalKind(t, func(t *testing.T, kind terminalKind) {
		harness := newResizeHarness(t, 90, kind)
		harness.start()
		harness.span.Tool("Bash", "go test ./internal/ui/... -run TestActivitySpan -count=1")
		if err := harness.span.SubagentStarted("a", "explore the live region code", harness.clock.Now()); err != nil {
			t.Fatal(err)
		}
		harness.redraw()
		harness.terminal.resizeBeforeReporting(28)
		harness.redraw()
		harness.redraw()
		harness.terminal.reportSize()
		harness.redraw()
		harness.redraw()

		screen := harness.terminal.screen()
		for _, text := range []string{"1/5 — impl", "└ Bash", "explore"} {
			if got := countRowsContaining(screen, text); got != 1 {
				t.Fatalf("rows containing %q = %d, want 1; screen = %q", text, got, screen)
			}
		}
		assertRowsFit(t, screen, 28)
		assertScreenClearedForResize(t, screen)
	})
}

func TestActivitySpanKeepsHistoryWhenWidthDoesNotChange(t *testing.T) {
	eachTerminalKind(t, func(t *testing.T, kind terminalKind) {
		harness := newResizeHarness(t, 90, kind)
		harness.start()
		harness.span.Tool("Bash", "go test ./internal/ui/...")
		for range 3 {
			harness.redraw()
		}
		harness.end()

		screen := harness.terminal.screen()
		assertHistoryKept(t, screen)
		if got := countRowsContaining(screen, "1/5 — implementing"); got != 1 {
			t.Fatalf("label rows = %d, want 1; screen = %q", got, screen)
		}
	})
}

func TestActivitySpanResizePreservesOutputBelowAnchoredSpan(t *testing.T) {
	eachTerminalKind(t, func(t *testing.T, kind terminalKind) {
		harness := newResizeHarness(t, 90, kind)
		harness.start()
		harness.span.Pause()
		harness.writeOutput("Assistant prose remains untouched after the terminal gets narrower.")
		harness.terminal.resize(resizeTerminalWidth)

		beforeRedraw := strings.Join(harness.terminal.screen(), "\n")
		harness.span.Tool("Bash", "redraw after resize")
		harness.span.Tool("Bash", "redraw again after resize")
		afterRedraw := harness.terminal.screen()
		assertResizedAnchorUnchanged(t, beforeRedraw, afterRedraw)
		if !strings.Contains(strings.Join(afterRedraw, ""), "Assistant prose") {
			t.Fatalf("screen = %q, want the assistant prose intact", afterRedraw)
		}
	})
}

func TestActivitySpanHeightResizePreservesOutputBelowAnchoredSpan(t *testing.T) {
	harness := newResizeHarness(t, 90, terminalKinds[0])
	harness.start()
	harness.span.Pause()
	harness.writeOutput("Assistant prose remains visible after the terminal gets shorter.")
	harness.terminal.resizeHeight(5)

	beforeRedraw := strings.Join(harness.terminal.screen(), "\n")
	harness.span.Tool("Bash", "redraw after height resize")
	afterRedraw := harness.terminal.screen()
	assertResizedAnchorUnchanged(t, beforeRedraw, afterRedraw)
}

func TestActivitySpanQuestionPauseAfterResizePrintsLabelBelowProse(t *testing.T) {
	for _, test := range []struct {
		name        string
		width       int
		height      int
		endsNewline bool
	}{
		{name: "width resize mid-line", width: resizeTerminalWidth},
		{name: "width resize after newline", width: resizeTerminalWidth, endsNewline: true},
		{name: "height resize mid-line", height: 5},
		{name: "height resize after newline", height: 5, endsNewline: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			harness := newResizeHarness(t, 90, terminalKinds[0])
			harness.start()
			harness.span.Pause()
			prose := "Assistant prose before question prose-tail-marker"
			if test.endsNewline {
				prose += "\r\n"
			}
			harness.writeOutput(prose)
			if test.width > 0 {
				harness.terminal.resize(test.width)
			} else {
				harness.terminal.resizeHeight(test.height)
			}
			pauseForQuestionAfterResize(harness)
			if _, err := harness.terminal.Write([]byte("\r    awaiting answer\n")); err != nil {
				t.Fatal(err)
			}

			screen := harness.terminal.screen()
			label := resizeSpanLabel
			if test.width > 0 {
				label = resizeOutcomeLineAtNarrowWidth
			}
			labelRow, proseRow, questionRow := -1, -1, -1
			for index, row := range screen {
				if row == label {
					labelRow = index
				}
				if strings.Contains(row, "prose-tail-marker") {
					proseRow = index
				}
				if strings.Contains(row, "awaiting answer") {
					questionRow = index
				}
			}
			if proseRow < 0 || labelRow <= proseRow || questionRow <= labelRow {
				t.Fatalf("screen = %q, want prose, static Role label, and awaiting answer in order", screen)
			}
			if test.endsNewline && labelRow != proseRow+1 {
				t.Fatalf("screen = %q, want no blank row before the static Role label", screen)
			}
			width := test.width
			if width == 0 {
				width = 90
			}
			assertRowsFit(t, screen, width)
			harness.end()
		})
	}
}

func TestActivitySpanEndAfterAnchoredResizePrintsOneFittingOutcome(t *testing.T) {
	eachTerminalKind(t, func(t *testing.T, kind terminalKind) {
		harness := newResizeHarness(t, 90, kind)
		harness.start()
		harness.span.Pause()
		harness.writeOutput("Assistant prose ends in the middle of this line")
		harness.terminal.resize(resizeTerminalWidth)
		endAfterResize(harness)

		screen := harness.terminal.screen()
		assertActivityOutcome(t, screen)
		proseRow, outcomeRow := -1, -1
		permanentLine := resizeOutcomeLineAtNarrowWidth
		for index, row := range screen {
			if strings.Contains(row, "Assistant prose") {
				proseRow = index
			}
			if row == permanentLine {
				outcomeRow = index
			}
		}
		if proseRow < 0 || outcomeRow <= proseRow {
			t.Fatalf("screen = %q, want the permanent line after the partial prose line", screen)
		}
	})
}

func TestActivitySpanEndAfterHeightResizePrintsBelowMidLineProse(t *testing.T) {
	harness := newResizeHarness(t, 90, terminalKinds[0])
	harness.start()
	harness.span.Pause()
	harness.writeOutput("Assistant prose ends at a visible marker")
	harness.terminal.resizeHeight(5)
	endAfterResize(harness)

	screen := harness.terminal.screen()
	proseRow, outcomeRow := -1, -1
	for index, row := range screen {
		if strings.Contains(row, "visible marker") {
			proseRow = index
		}
		if strings.Contains(row, "1/5 — implementing the resize-aware live region (0.0s)") {
			outcomeRow = index
		}
	}
	if proseRow < 0 || outcomeRow <= proseRow {
		t.Fatalf("screen = %q, want the outcome below the partial prose line", screen)
	}
	assertRowsFit(t, screen, 90)
}

func TestActivitySpanEndAfterWidthResizeAfterNewlineHasNoBlankRow(t *testing.T) {
	harness := newResizeHarness(t, 90, terminalKinds[0])
	harness.start()
	harness.span.Pause()
	harness.writeOutput("Assistant prose ends cleanly with a final marker\r\n")
	harness.terminal.resize(resizeTerminalWidth)
	endAfterResize(harness)

	screen := harness.terminal.screen()
	proseRow, outcomeRow := -1, -1
	for index, row := range screen {
		if strings.Contains(row, "final marker") {
			proseRow = index
		}
		if row == resizeOutcomeLineAtNarrowWidth {
			outcomeRow = index
		}
	}
	if proseRow < 0 || outcomeRow != proseRow+1 {
		t.Fatalf("screen = %q, want the outcome immediately after the newline-terminated prose", screen)
	}
}

func TestActivitySpanResizeWhilePausedPreservesOutputAndEndsBelowIt(t *testing.T) {
	eachTerminalKind(t, func(t *testing.T, kind terminalKind) {
		harness := newResizeHarness(t, 90, kind)
		harness.start()
		harness.span.Pause()
		harness.writeOutput("Verbose output remains intact across a paused resize")
		harness.terminal.resize(resizeTerminalWidth)

		beforeResume := strings.Join(harness.terminal.screen(), "\n")
		harness.span.Resume()
		harness.span.Tool("Bash", "redraw after resume")
		afterResume := harness.terminal.screen()
		assertResizedAnchorUnchanged(t, beforeResume, afterResume)
		if !strings.Contains(strings.Join(afterResume, ""), "Verbose output remains") {
			t.Fatalf("screen = %q, want verbose output intact", afterResume)
		}

		endAfterResize(harness)
		assertActivityOutcome(t, harness.terminal.screen())
	})
}

func TestActivitySpanQuestionResumeUsesCurrentTerminalWidth(t *testing.T) {
	harness := newResizeHarness(t, 90, terminalKinds[0])
	harness.start()
	harness.span.Pause()
	harness.writeOutput("Assistant prose before the framed question")
	harness.terminal.resize(resizeTerminalWidth)

	pauseForQuestionAfterResize(harness)
	pausedScreen := harness.terminal.screen()
	if !strings.Contains(strings.Join(pausedScreen, ""), "Assistant prose before the framed question") ||
		pausedScreen[len(pausedScreen)-1] != resizeOutcomeLineAtNarrowWidth {
		t.Fatalf("screen after pausing for question = %q, want the static Role label below the prose", pausedScreen)
	}
	if _, err := harness.terminal.Write([]byte("\rFramed question?\n")); err != nil {
		t.Fatal(err)
	}
	if err := harness.span.ResumeAfterQuestion(); err != nil {
		t.Fatalf("ResumeAfterQuestion() error = %v", err)
	}

	screen := harness.terminal.screen()
	assertRowsFit(t, screen, resizeTerminalWidth)
	if len(screen) == 0 || !strings.Contains(screen[len(screen)-1], "1/5 —") {
		t.Fatalf("screen = %q, want a new live region below the question at width 26", screen)
	}
}
