// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package logpane is the scrollable log viewer of the exec view and debug pages:
// scrolling, follow mode, ANSI-aware rendering and line numbers.
package logpane

import (
	"slices"
	"strconv"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

const (
	HScrollStep    = 8
	hScrollPadding = 6 // extra cols past the longest visible line so the user can confirm they reached the end
)

// Line keeps its stream (stdout/stderr/system) so renderers can colour by origin.
type Line struct {
	Stream string
	Text   string
	// FrameCount is how many earlier frames a settled progress bar or redraw has, 0
	// for a plain line.
	FrameCount int
}

type Config struct {
	MaxLines    int
	LineNumbers bool
	HScroll     bool
}

// Pane is a scrollable log buffer. The owning views read and write its scroll
// state through the exported fields.
type Pane struct {
	Cfg             Config
	Lines           []Line
	TotalLines      int
	Scroll          int
	HScroll         int
	Follow          bool
	Width           int
	Height          int
	HeaderH         int
	FirstLoadedLine int
	// FirstAvailable is the lowest line number the server still holds after rotation.
	// NeedsOlder stops there.
	FirstAvailable int
	// HighlightLine is an absolute line number, 0 for none.
	HighlightLine int64
	// Cursor is the buffer index of the selected frame-history anchor line, or -1.
	Cursor int
	// FindRanges returns the [start, end) byte offsets of find matches in a line's
	// ANSI-stripped text. Nil when no find is active.
	FindRanges func(text string) [][]int
	// regions holds each stream's current live frame (a progress bar or redraw). It is
	// drawn after the committed lines and is never part of them.
	regions map[string][]string
}

func NewPane(cfg Config) Pane {
	return Pane{
		Cfg:    cfg,
		Follow: true,
		Cursor: -1,
	}
}

func (p *Pane) SetSize(w, h int) {
	p.Width = w
	p.Height = h
	p.clampScroll()
}

// clampScroll snaps back to the tail when following, so a resize doesn't leave a
// stale offset.
func (p *Pane) clampScroll() {
	if p.Follow {
		p.Scroll = p.maxScroll()
		return
	}
	p.Scroll = max(min(p.Scroll, p.maxScroll()), 0)
}

func (p *Pane) SetHeaderHeight(h int) {
	p.HeaderH = h
	p.clampScroll()
}

func (p *Pane) SetLineNumbers(enabled bool) {
	p.Cfg.LineNumbers = enabled
}

func (p *Pane) VisibleLines() int {
	return max(p.Height-p.HeaderH, 1)
}

// effectiveEndPadding is the empty lines after the last log line, at most half the
// viewport.
func (p *Pane) effectiveEndPadding() int {
	return min(7, p.VisibleLines()/2)
}

func (p *Pane) maxScroll() int {
	return max(p.renderableLen()-p.VisibleLines()+p.effectiveEndPadding(), 0)
}

// SetRegion replaces a stream's live frame, as frames are full snapshots. Empty
// rows clear it.
func (p *Pane) SetRegion(stream string, rows []string) {
	if len(rows) == 0 {
		delete(p.regions, stream)
	} else {
		if p.regions == nil {
			p.regions = make(map[string][]string)
		}
		sanitized := make([]string, len(rows))
		for i, r := range rows {
			sanitized[i] = uikit.SanitizeControls(r)
		}
		p.regions[stream] = sanitized
	}
	if p.Follow {
		p.Scroll = p.maxScroll()
	}
}

// ClearRegions runs when the run ends, so a dropped clear-frame can't leave a stale
// animating tail.
func (p *Pane) ClearRegions() {
	if len(p.regions) == 0 {
		return
	}
	p.regions = nil
	if p.Follow {
		p.Scroll = p.maxScroll()
	}
}

func (p *Pane) overlayLines() []Line {
	if len(p.regions) == 0 {
		return nil
	}
	var out []Line
	for _, s := range orderedStreams(p.regions) {
		for _, row := range p.regions[s] {
			out = append(out, Line{Stream: s, Text: row})
		}
	}
	return out
}

// orderedStreams returns stdout, then stderr, then the rest sorted.
func orderedStreams(regions map[string][]string) []string {
	out := make([]string, 0, len(regions))
	for _, preferred := range []string{"stdout", "stderr"} {
		if _, ok := regions[preferred]; ok {
			out = append(out, preferred)
		}
	}
	rest := make([]string, 0, len(regions))
	for s := range regions {
		if s != "stdout" && s != "stderr" {
			rest = append(rest, s)
		}
	}
	slices.Sort(rest)
	return append(out, rest...)
}

// renderableLen counts committed lines plus the live overlay tail.
func (p *Pane) renderableLen() int {
	return len(p.Lines) + p.overlayCount()
}

func (p *Pane) overlayCount() int {
	n := 0
	for _, rows := range p.regions {
		n += len(rows)
	}
	return n
}

func (p *Pane) evictAndFollow() {
	if p.Cfg.MaxLines > 0 && len(p.Lines) > p.Cfg.MaxLines {
		excess := len(p.Lines) - p.Cfg.MaxLines
		p.Lines = p.Lines[excess:]
		p.FirstLoadedLine += excess
		p.Scroll -= excess
		p.Scroll = max(p.Scroll, 0)
		p.shiftCursor(-excess)
	}
	if p.Follow {
		p.Scroll = p.maxScroll()
	}
}

// AppendLine uses the line number to size the gutter before all lines arrived.
func (p *Pane) AppendLine(n int64, stream, text string) {
	p.AppendLogLine(n, stream, text, 0)
}

// AppendLogLine is AppendLine plus the line's frame-history count.
func (p *Pane) AppendLogLine(n int64, stream, text string, frameCount int) {
	if len(p.Lines) == 0 && p.FirstLoadedLine == 0 && n > 0 {
		p.FirstLoadedLine = int(n)
	}
	p.Lines = append(p.Lines, Line{Stream: stream, Text: uikit.SanitizeControls(text), FrameCount: frameCount})
	p.SetTotalLines(int(n) + 1)
	p.evictAndFollow()
}

// EvictBelow drops lines the server rotated away.
func (p *Pane) EvictBelow(firstAvailable int) {
	p.SetFirstAvailable(firstAvailable)
	if firstAvailable <= p.FirstLoadedLine {
		return
	}
	skip := firstAvailable - p.FirstLoadedLine
	if skip >= len(p.Lines) {
		p.Lines = p.Lines[:0]
	} else {
		p.Lines = p.Lines[skip:]
	}
	p.FirstLoadedLine = firstAvailable
	p.Scroll -= skip
	p.Scroll = max(p.Scroll, 0)
	p.shiftCursor(-skip)
}

func (p *Pane) ScrollBy(n int) {
	if n < 0 {
		p.ScrollUp(-n)
	} else {
		p.ScrollDown(n)
	}
}

func (p *Pane) ScrollUp(n int) {
	if p.Scroll > 0 {
		p.Scroll -= n
		p.Scroll = max(p.Scroll, 0)
		p.Follow = false
	}
}

// JumpToLine highlights a line and centres the pane on it when off-screen. If the
// line isn't loaded, only the highlight is recorded: refetch around it and call
// this again.
func (p *Pane) JumpToLine(absLine int64) {
	p.HighlightLine = absLine
	bufIdx := int(absLine) - p.FirstLoadedLine - 1
	if bufIdx < 0 || bufIdx >= len(p.Lines) {
		return
	}
	p.Follow = false
	if bufIdx >= p.Scroll && bufIdx < p.Scroll+p.VisibleLines() {
		return
	}
	p.Scroll = min(max(bufIdx-p.VisibleLines()/2, 0), p.maxScroll())
}

// shiftCursor follows lines added or removed at the front, and drops the cursor to
// -1 when it falls out of the buffer.
func (p *Pane) shiftCursor(delta int) {
	if p.Cursor < 0 {
		return
	}
	p.Cursor += delta
	if p.Cursor < 0 || p.Cursor >= len(p.Lines) {
		p.Cursor = -1
	}
}

func (p *Pane) HasAnchors() bool {
	return slices.ContainsFunc(p.Lines, func(l Line) bool { return l.FrameCount > 0 })
}

// MoveCursorToAnchor selects the next (dir>0) or previous (dir<0) anchor line and
// scrolls to it. Without a cursor it starts from the visible edge.
func (p *Pane) MoveCursorToAnchor(dir int) bool {
	if len(p.Lines) == 0 || dir == 0 {
		return false
	}
	start := p.Cursor
	if start < 0 {
		// Seed just outside the window, so the first hit is on-screen.
		if dir > 0 {
			start = p.Scroll - 1
		} else {
			start = p.Scroll + p.VisibleLines()
		}
	}
	for i := start + dir; i >= 0 && i < len(p.Lines); i += dir {
		if p.Lines[i].FrameCount > 0 {
			p.Cursor = i
			p.scrollCursorIntoView()
			return true
		}
	}
	return false
}

// scrollCursorIntoView also leaves follow mode, as the operator is browsing.
func (p *Pane) scrollCursorIntoView() {
	if p.Cursor < 0 {
		return
	}
	vis := p.VisibleLines()
	if p.Cursor < p.Scroll {
		p.Scroll = p.Cursor
		p.Follow = false
	} else if p.Cursor >= p.Scroll+vis {
		p.Scroll = p.Cursor - vis + 1
		p.Follow = false
	}
	p.Scroll = max(min(p.Scroll, p.maxScroll()), 0)
}

// CursorAnchor returns a 0-based absolute line. ok is false when the cursor isn't
// on an anchor.
func (p *Pane) CursorAnchor() (absLine int64, frameCount int, ok bool) {
	if p.Cursor < 0 || p.Cursor >= len(p.Lines) {
		return 0, 0, false
	}
	line := p.Lines[p.Cursor]
	if line.FrameCount == 0 {
		return 0, 0, false
	}
	return int64(p.FirstLoadedLine + p.Cursor), line.FrameCount, true
}

func (p *Pane) ScrollDown(n int) {
	ms := p.maxScroll()
	p.Scroll = min(p.Scroll+n, ms)
	if p.Scroll >= ms {
		p.Follow = true
	}
}

func (p *Pane) HandleKeyScroll(key string) {
	switch key {
	case "up", "k":
		p.ScrollUp(1)
	case "down", "j":
		p.ScrollDown(1)
	case "pgup":
		p.ScrollUp(p.VisibleLines())
		p.Follow = false
	case "pgdown":
		p.ScrollDown(p.VisibleLines())
	case "g", "home":
		p.Scroll = 0
		p.HScroll = 0
		p.Follow = false
	case "G", "end":
		p.Scroll = p.maxScroll()
		p.Follow = true
	default:
		if p.Cfg.HScroll {
			p.handleHScrollKey(key)
		}
	}
}

func (p *Pane) handleHScrollKey(key string) {
	switch key {
	case "left":
		p.HScroll = max(p.HScroll-HScrollStep, 0)
	case "right":
		if maxH := p.MaxHScroll(); p.HScroll < maxH {
			p.HScroll = min(p.HScroll+HScrollStep, maxH)
		}
	case "shift+left":
		p.HScroll = 0
	case "shift+right":
		p.HScroll = min(p.HScroll+p.LogContentWidth()/2, p.MaxHScroll())
	}
}

// MaxHScroll is computed from the widest visible line.
func (p *Pane) MaxHScroll() int {
	visLines := p.VisibleLines()
	end := min(p.Scroll+visLines, len(p.Lines))
	maxWidth := 0
	for i := p.Scroll; i < end; i++ {
		expanded := strings.ReplaceAll(p.Lines[i].Text, "\t", "    ")
		w := len([]rune(expanded))
		if w > maxWidth {
			maxWidth = w
		}
	}
	content := p.LogContentWidth()
	if maxWidth <= content {
		return 0
	}
	return maxWidth - content + hScrollPadding
}

// PrependLines keeps the user's visual position. lines must be contiguous, lowest
// absolute line number first.
func (p *Pane) PrependLines(lines []Line, firstLine int) {
	if len(lines) == 0 {
		return
	}
	sanitized := make([]Line, len(lines))
	for i, l := range lines {
		l.Text = uikit.SanitizeControls(l.Text)
		sanitized[i] = l
	}
	p.Lines = append(sanitized, p.Lines...)
	p.FirstLoadedLine = max(firstLine, 0)
	p.Scroll += len(lines)
	p.shiftCursor(len(lines))
}

func (p *Pane) NeedsOlder() bool {
	return p.Scroll == 0 && p.FirstLoadedLine > p.FirstAvailable
}

// SetFirstAvailable only ever moves up, as rotation never brings lines back.
func (p *Pane) SetFirstAvailable(n int) {
	p.FirstAvailable = max(p.FirstAvailable, n)
}

// absoluteLineNumber is 1-based.
func (p *Pane) absoluteLineNumber(bufIdx int) int {
	return p.FirstLoadedLine + bufIdx + 1
}

func (p *Pane) lineNumWidth() int {
	total := max(p.TotalLines, p.FirstLoadedLine+len(p.Lines))
	return max(len(strconv.Itoa(total)), 3)
}

func (p *Pane) LogContentWidth() int {
	if !p.Cfg.LineNumbers {
		return max(p.Width-2, 10)
	}
	return max(p.Width-p.lineNumWidth()-1, 10)
}

func (p *Pane) SetTotalLines(total int) {
	p.TotalLines = max(p.TotalLines, total)
}
