// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

// TerminalRenderer interprets one output stream as a simple terminal would, so
// progress bars and multi-line ANSI redraws become clean log lines.
//
//   - onCommit(lines, frames) gets a finalized commit group: one line on '\n',
//     or all rows of a redraw once it settles. frames is the throttled history
//     of earlier region snapshots, without the final state.
//   - onProvisional(epoch, rows) gets the live region, which never goes to disk.
//     It replaces the last one of the same epoch. A region reset raises epoch,
//     so a stale snapshot never paints over a fresh region.
type TerminalRenderer struct {
	onCommit      func(lines []committedLine, frames [][]string)
	onProvisional func(epoch int, rows []string)
	nowMs         func() int64 // wall-clock ms source for history throttling

	pending []byte       // bytes of an incomplete sequence/grapheme carried across Write calls
	parser  *ansi.Parser // collects CSI/ESC command + params during decode

	rows   []*termRow // the live region; rows[0] is the top
	curRow int        // cursor row index into rows
	curCol int        // cursor column (cell index) within the current row

	savedRow, savedCol int
	hasSaved           bool

	// screenLocked is set once the stream moves the cursor up or to an absolute
	// position. '\n' then doesn't finalize rows: the region stays a live overlay
	// until it outgrows maxRegionRows, the screen is cleared or the stream ends.
	screenLocked bool

	// curPen is the interned id of the current SGR state; 0 is unstyled.
	curPen   uint16
	penText  string // raw accumulated SGR string for curPen (best-effort round-trip)
	pens     []string
	penIndex map[string]uint16

	// pendingContinued means the next line continues an oversized one that was
	// committed without a newline (events.Continued).
	pendingContinued bool

	epoch       int
	dirty       bool // region changed since the last provisional snapshot
	lastSnapLen int  // rows in the last provisional snapshot (to detect shrink)

	// regionFrames is the throttled history of region snapshots for the next commit
	// group.
	regionFrames    [][]string
	lastFrameMs     int64 // nowMs of the last captured frame
	frameIntervalMs int64 // min ms between captures; doubles on decimation
}

// committedLine is one finalized line; continued marks an oversized split.
type committedLine struct {
	text      string
	continued bool
}

type termCell struct {
	r   rune
	pen uint16
}

type termRow struct {
	cells []termCell
}

const (
	// maxRegionRows bounds a redraw region, and so the rows held in memory. Beyond
	// it the top row scrolls out and is finalized.
	maxRegionRows = 64
	// maxRowCells caps a row before it is committed as an oversized split.
	maxRowCells = MaxLineBufferSize
	// maxPenLen bounds the SGR string of a stream that never resets its colours.
	maxPenLen = 256
	// maxHistoryFrames caps the frames of one commit group. Beyond it every other
	// frame is dropped, which keeps the full timespan.
	maxHistoryFrames = 40
	// defaultFrameIntervalMs is the least time between captured frames. A bar that
	// prints every percentage at once collapses to about one.
	defaultFrameIntervalMs = 250
)

// NewTerminalRenderer creates a renderer for one stream. onProvisional may be
// nil; a nil nowMs means time.Now.
func NewTerminalRenderer(onCommit func(lines []committedLine, frames [][]string), onProvisional func(epoch int, rows []string), nowMs func() int64) *TerminalRenderer {
	if nowMs == nil {
		nowMs = func() int64 { return time.Now().UnixMilli() }
	}
	return &TerminalRenderer{
		onCommit:        onCommit,
		onProvisional:   onProvisional,
		nowMs:           nowMs,
		parser:          ansi.NewParser(),
		rows:            []*termRow{{}},
		penIndex:        map[string]uint16{},
		frameIntervalMs: defaultFrameIntervalMs,
	}
}

// Write feeds raw bytes. An escape sequence or character cut off at the end
// waits for the next chunk. It never fails.
func (tr *TerminalRenderer) Write(chunk []byte) (int, error) {
	if len(chunk) == 0 {
		return 0, nil
	}
	tr.pending = append(tr.pending, chunk...)
	b := tr.pending
	off := 0
	for off < len(b) {
		seq, _, n, newState := ansi.DecodeSequence(b[off:], ansi.NormalState, tr.parser)
		if n == 0 {
			break
		}
		atEnd := off+n >= len(b)
		if atEnd && newState != ansi.NormalState {
			break // incomplete escape sequence; wait for more bytes
		}
		if atEnd && len(seq) > 0 && seq[0] >= 0x80 && !utf8.Valid(seq) {
			break // incomplete trailing UTF-8 grapheme; wait for more bytes
		}
		tr.handleToken(seq)
		off += n
	}
	tr.pending = append(tr.pending[:0], b[off:]...)
	tr.emitProvisional()
	return len(chunk), nil
}

// Close treats buffered incomplete bytes as printable and finalizes the rest.
func (tr *TerminalRenderer) Close() {
	if len(tr.pending) > 0 {
		for _, r := range string(tr.pending) {
			tr.writeRune(r)
		}
		tr.pending = tr.pending[:0]
	}
	tr.commitAll()
	tr.rows = []*termRow{{}}
	tr.curRow, tr.curCol = 0, 0
	if tr.onProvisional != nil && tr.lastSnapLen > 0 {
		tr.onProvisional(tr.epoch, nil)
		tr.lastSnapLen = 0
	}
}

// commitAll finalizes every region row but the trailing empty ones.
func (tr *TerminalRenderer) commitAll() {
	end := len(tr.rows)
	for end > 0 && len(tr.rows[end-1].cells) == 0 {
		end--
	}
	if end == 0 {
		// Nothing drawn: no line to anchor the history to.
		tr.takeFrames(nil)
		return
	}
	tr.commitRows(tr.rows[:end], true)
}

func (tr *TerminalRenderer) handleToken(seq []byte) {
	if len(seq) == 0 {
		return
	}
	switch {
	case ansi.HasCsiPrefix(seq):
		tr.handleCSI()
	case ansi.HasOscPrefix(seq), ansi.HasDcsPrefix(seq), ansi.HasApcPrefix(seq),
		ansi.HasSosPrefix(seq), ansi.HasPmPrefix(seq):
		// String sequences (titles, hyperlinks) are ignored.
	case ansi.HasEscPrefix(seq):
		tr.handleESC(seq)
	case len(seq) == 1 && (seq[0] < 0x20 || seq[0] == 0x7f):
		tr.handleControl(seq[0])
	default:
		for _, r := range string(seq) {
			tr.writeRune(r)
		}
	}
}

func (tr *TerminalRenderer) handleControl(c byte) {
	switch c {
	case '\n':
		tr.newline()
	case '\r':
		tr.recordRegionFrame()
		tr.curCol = 0
	case '\b':
		if tr.curCol > 0 {
			tr.curCol--
		}
	case '\t':
		next := min((tr.curCol/8+1)*8, maxRowCells)
		for tr.curCol < next {
			tr.writeRune(' ')
		}
	}
}

func (tr *TerminalRenderer) handleESC(seq []byte) {
	if len(seq) < 2 {
		return
	}
	switch seq[len(seq)-1] {
	case '7': // DECSC save cursor
		tr.saveCursor()
	case '8': // DECRC restore cursor
		tr.restoreCursor()
	case 'c': // RIS full reset
		tr.resetScreen()
	}
}

func (tr *TerminalRenderer) handleCSI() {
	cmd := ansi.Cmd(tr.parser.Command())
	if cmd.Prefix() != 0 {
		if cmd.Prefix() == '?' && (cmd.Final() == 'h' || cmd.Final() == 'l') {
			tr.handlePrivateMode(cmd.Final() == 'h')
		}
		return
	}
	switch cmd.Final() {
	case 'A': // cursor up
		tr.cursorUp(tr.param(0, 1))
	case 'B': // cursor down
		tr.cursorDown(tr.param(0, 1))
	case 'C': // cursor forward
		tr.advanceCol(tr.param(0, 1))
	case 'D': // cursor back
		tr.curCol -= tr.param(0, 1)
		if tr.curCol < 0 {
			tr.curCol = 0
		}
	case 'E': // cursor next line
		tr.cursorDown(tr.param(0, 1))
		tr.curCol = 0
	case 'F': // cursor previous line
		tr.cursorUp(tr.param(0, 1))
		tr.curCol = 0
	case 'G': // cursor horizontal absolute (1-based)
		tr.curCol = min(max(0, tr.param(0, 1)-1), maxRowCells)
	case 'H', 'f': // cursor position row;col (1-based)
		tr.cursorPos(tr.param(0, 1), tr.param(1, 1))
	case 'J': // erase in display
		tr.eraseDisplay(tr.param(0, 0))
	case 'K': // erase in line
		tr.eraseLine(tr.param(0, 0))
	case 'm': // SGR
		tr.applySGR()
	case 's': // save cursor (ANSI.SYS)
		tr.saveCursor()
	case 'u': // restore cursor (ANSI.SYS)
		tr.restoreCursor()
	}
}

// handlePrivateMode acts on the private DEC modes that signal an in-place
// redraw. set is true for `h`, false for `l`.
func (tr *TerminalRenderer) handlePrivateMode(set bool) {
	for i := 0; ; i++ {
		p, ok := tr.parser.Param(i, 0)
		if !ok {
			break
		}
		switch {
		case (p == 1049 || p == 47 || p == 1047) && set:
			// Entering the alternate screen.
			tr.resetScreen()
			tr.screenLocked = true
		case (p == 1049 || p == 47 || p == 1047) && !set:
			// Leaving it returns to forward output. Otherwise everything printed afterwards
			// would stay provisional and never be persisted.
			tr.resetScreen()
		case p == 25 && !set:
			// Hiding the cursor almost always precedes an in-place redraw.
			tr.screenLocked = true
		case p == 25 && set:
			// Showing the cursor again usually ends it.
			tr.resetScreen()
		}
	}
}

func (tr *TerminalRenderer) param(i, def int) int {
	v, _ := tr.parser.Param(i, def)
	if v < 0 {
		return def
	}
	return v
}

func (tr *TerminalRenderer) cur() *termRow {
	if tr.curRow < 0 {
		tr.curRow = 0
	}
	// The backstop for every cursor move: a hostile "CSI 999999999H" must not
	// allocate unbounded rows.
	if tr.curRow > maxRegionRows {
		tr.curRow = maxRegionRows
	}
	for tr.curRow >= len(tr.rows) {
		tr.rows = append(tr.rows, &termRow{})
	}
	return tr.rows[tr.curRow]
}

// advanceCol moves the cursor right, clamped so a huge CSI C cannot allocate
// unbounded padding.
func (tr *TerminalRenderer) advanceCol(n int) {
	if n > maxRowCells || tr.curCol > maxRowCells-n {
		tr.curCol = maxRowCells
		return
	}
	tr.curCol += n
}

func (tr *TerminalRenderer) writeRune(r rune) {
	if tr.curCol > maxRowCells {
		tr.curCol = maxRowCells
	}
	row := tr.cur()
	for len(row.cells) < tr.curCol {
		row.cells = append(row.cells, termCell{r: ' '})
	}
	if tr.curCol < len(row.cells) {
		row.cells[tr.curCol] = termCell{r: r, pen: tr.curPen}
	} else {
		row.cells = append(row.cells, termCell{r: r, pen: tr.curPen})
	}
	tr.curCol++
	tr.dirty = true
	if len(row.cells) > maxRowCells {
		// Oversized: commit without history, since the redraw hasn't settled.
		tr.commitRows([]*termRow{row}, false)
		tr.pendingContinued = true
		*row = termRow{}
		tr.curCol = 0
	}
}

func (tr *TerminalRenderer) newline() {
	if !tr.screenLocked {
		// Forward mode: finalize the row and start a new empty tail.
		row := tr.rows[tr.curRow]
		tr.commitRows([]*termRow{row}, true)
		*row = termRow{}
		tr.curCol = 0
		tr.dirty = true
		return
	}
	// Redraw mode: move down, scrolling when the region overflows.
	tr.curRow++
	tr.curCol = 0
	tr.cur()
	tr.scrollIfNeeded()
	tr.dirty = true
}

func (tr *TerminalRenderer) scrollIfNeeded() {
	for len(tr.rows) > maxRegionRows {
		// The top row leaves mid-redraw. The history stays with the region.
		tr.commitRows(tr.rows[:1], false)
		tr.rows = tr.rows[1:]
		if tr.curRow > 0 {
			tr.curRow--
		}
	}
}

func (tr *TerminalRenderer) cursorUp(n int) {
	tr.recordRegionFrame()
	tr.screenLocked = true
	tr.curRow -= n
	if tr.curRow < 0 {
		tr.curRow = 0
	}
	tr.dirty = true
}

func (tr *TerminalRenderer) cursorDown(n int) {
	tr.recordRegionFrame()
	tr.screenLocked = true
	if n > maxRegionRows || tr.curRow > maxRegionRows-n {
		tr.curRow = maxRegionRows
	} else {
		tr.curRow += n
	}
	tr.cur()
	tr.scrollIfNeeded()
	tr.dirty = true
}

func (tr *TerminalRenderer) cursorPos(row, col int) {
	tr.recordRegionFrame()
	tr.screenLocked = true
	tr.curRow = min(max(0, row-1), maxRegionRows)
	tr.curCol = min(max(0, col-1), maxRowCells)
	tr.cur()
	tr.scrollIfNeeded()
	tr.dirty = true
}

func (tr *TerminalRenderer) saveCursor() {
	tr.savedRow, tr.savedCol = tr.curRow, tr.curCol
	tr.hasSaved = true
}

func (tr *TerminalRenderer) restoreCursor() {
	if !tr.hasSaved {
		return
	}
	tr.recordRegionFrame()
	tr.screenLocked = true
	tr.curRow, tr.curCol = tr.savedRow, tr.savedCol
	tr.cur()
	tr.dirty = true
}

func (tr *TerminalRenderer) eraseLine(mode int) {
	tr.recordRegionFrame()
	row := tr.cur()
	switch mode {
	case 0: // cursor to end
		if tr.curCol < len(row.cells) {
			row.cells = row.cells[:tr.curCol]
		}
	case 1: // start to cursor
		for i := 0; i < tr.curCol && i < len(row.cells); i++ {
			row.cells[i] = termCell{r: ' '}
		}
	case 2: // whole line
		row.cells = row.cells[:0]
	}
	tr.dirty = true
}

func (tr *TerminalRenderer) eraseDisplay(mode int) {
	tr.recordRegionFrame()
	switch mode {
	case 0: // cursor to end of screen
		tr.eraseLine(0)
		if tr.curRow+1 < len(tr.rows) {
			tr.rows = tr.rows[:tr.curRow+1]
		}
	case 1: // start of screen to cursor
		tr.eraseLine(1)
		for i := 0; i < tr.curRow; i++ {
			tr.rows[i] = &termRow{}
		}
	default: // 2 or 3: whole screen
		tr.resetScreen()
	}
	tr.dirty = true
}

// resetScreen finalizes what is visible, so a clear doesn't lose it, and starts
// a fresh region under a new epoch.
func (tr *TerminalRenderer) resetScreen() {
	tr.commitAll()
	tr.rows = []*termRow{{}}
	tr.curRow, tr.curCol = 0, 0
	tr.screenLocked = false
	tr.hasSaved = false
	tr.epoch++
	tr.dirty = true
}

func (tr *TerminalRenderer) applySGR() {
	// CSI m and CSI 0 m clear the pen; anything else accumulates.
	first, ok := tr.parser.Param(0, 0)
	if !ok || (first == 0 && !hasSecondParam(tr.parser)) {
		tr.penText = ""
		tr.curPen = 0
		return
	}
	raw := encodeSGR(tr.parser)
	if first == 0 {
		tr.penText = raw
	} else {
		tr.penText += raw
		if len(tr.penText) > maxPenLen {
			tr.penText = raw
		}
	}
	tr.curPen = tr.internPen(tr.penText)
}

func hasSecondParam(p *ansi.Parser) bool {
	_, ok := p.Param(1, -1)
	return ok
}

// encodeSGR rebuilds the raw SGR escape from the parser's params.
func encodeSGR(p *ansi.Parser) string {
	var b strings.Builder
	b.WriteString("\x1b[")
	for i := 0; ; i++ {
		v, ok := p.Param(i, 0)
		if !ok {
			break
		}
		if i > 0 {
			b.WriteByte(';')
		}
		b.WriteString(strconv.Itoa(v))
	}
	b.WriteByte('m')
	return b.String()
}

func (tr *TerminalRenderer) internPen(s string) uint16 {
	if s == "" {
		return 0
	}
	if id, ok := tr.penIndex[s]; ok {
		return id
	}
	if len(tr.pens) >= 1<<16-2 {
		return 0 // pen table exhausted; degrade to default
	}
	tr.pens = append(tr.pens, s)
	id := uint16(len(tr.pens)) // 0 is reserved for default, so ids start at 1
	tr.penIndex[s] = id
	return id
}

func (tr *TerminalRenderer) penString(id uint16) string {
	if id == 0 || int(id) > len(tr.pens) {
		return ""
	}
	return tr.pens[id-1]
}

// commitRows finalizes rows as one commit group. withHistory attaches and
// resets the frame history. It must be false for a scroll-off or oversized
// split, whose region goes on and still needs its history when it settles.
func (tr *TerminalRenderer) commitRows(rows []*termRow, withHistory bool) {
	// Used up here, so a split during a redraw can't mark every later commit.
	continued := tr.pendingContinued
	tr.pendingContinued = false
	lines := make([]committedLine, len(rows))
	finalRows := make([]string, len(rows))
	for i, row := range rows {
		t := tr.renderRow(row)
		lines[i] = committedLine{text: t, continued: i == 0 && continued}
		finalRows[i] = t
	}
	var frames [][]string
	if withHistory {
		frames = tr.takeFrames(finalRows)
	}
	tr.onCommit(lines, frames)
}

// recordRegionFrame adds the region to the frame history, at most once per
// frameIntervalMs. Call it before every destructive op (carriage return, cursor
// move, erase).
func (tr *TerminalRenderer) recordRegionFrame() {
	now := tr.nowMs()
	if len(tr.regionFrames) > 0 && now-tr.lastFrameMs < tr.frameIntervalMs {
		return
	}
	snap := tr.snapshotRows()
	if len(snap) == 0 {
		return
	}
	if n := len(tr.regionFrames); n > 0 && slices.Equal(tr.regionFrames[n-1], snap) {
		return
	}
	tr.lastFrameMs = now
	tr.regionFrames = append(tr.regionFrames, snap)
	if len(tr.regionFrames) > maxHistoryFrames {
		tr.decimateFrames()
	}
}

// snapshotRows renders the region's rows but the trailing empty ones.
func (tr *TerminalRenderer) snapshotRows() []string {
	out := make([]string, 0, len(tr.rows))
	for _, row := range tr.rows {
		out = append(out, tr.renderRow(row))
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}

// decimateFrames drops every other frame and doubles the capture interval,
// which keeps the full timespan.
func (tr *TerminalRenderer) decimateFrames() {
	kept := make([][]string, 0, len(tr.regionFrames)/2+1)
	for i := 0; i < len(tr.regionFrames); i += 2 {
		kept = append(kept, tr.regionFrames[i])
	}
	tr.regionFrames = kept
	tr.frameIntervalMs *= 2
}

// takeFrames returns and resets the history for a settling commit group.
// Trailing frames equal to the final rows are dropped: they aren't a prior
// state.
func (tr *TerminalRenderer) takeFrames(finalRows []string) [][]string {
	frames := tr.regionFrames
	tr.regionFrames = nil
	tr.lastFrameMs = 0
	tr.frameIntervalMs = defaultFrameIntervalMs
	for len(frames) > 0 && slices.Equal(frames[len(frames)-1], finalRows) {
		frames = frames[:len(frames)-1]
	}
	if len(frames) == 0 {
		return nil
	}
	return frames
}

func (tr *TerminalRenderer) renderRow(row *termRow) string {
	end := len(row.cells)
	for end > 0 && row.cells[end-1].pen == 0 && (row.cells[end-1].r == ' ' || row.cells[end-1].r == 0) {
		end--
	}
	var b strings.Builder
	last := uint16(0)
	for i := 0; i < end; i++ {
		c := row.cells[i]
		if c.pen != last {
			if c.pen == 0 {
				b.WriteString("\x1b[0m")
			} else {
				b.WriteString(tr.penString(c.pen))
			}
			last = c.pen
		}
		r := c.r
		if r == 0 {
			r = ' '
		}
		b.WriteRune(r)
	}
	if last != 0 {
		b.WriteString("\x1b[0m")
	}
	return b.String()
}

func (tr *TerminalRenderer) emitProvisional() {
	if tr.onProvisional == nil || !tr.dirty {
		return
	}
	tr.dirty = false
	snap := tr.snapshotRows()
	if len(snap) == 0 && tr.lastSnapLen == 0 {
		return
	}
	tr.lastSnapLen = len(snap)
	tr.onProvisional(tr.epoch, snap)
}
