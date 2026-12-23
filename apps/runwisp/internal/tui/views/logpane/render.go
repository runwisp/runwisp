// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package logpane

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

// RenderLines dims the log text when dimContent is set, e.g. while the header has
// focus.
func (p *Pane) RenderLines(b *strings.Builder, dimContent, loadingOlder bool) {
	w := p.Width
	visibleLines := p.VisibleLines()

	committed := len(p.Lines)
	overlay := p.overlayLines()
	total := committed + len(overlay)

	end := min(p.Scroll+visibleLines, total)
	start := max(p.Scroll, 0)

	logFg := uikit.ColorText
	if dimContent {
		logFg = uikit.ColorTextDim
	}

	stdoutStyle := uikit.OnBg(uikit.ColorBg, logFg)
	stderrStyle := uikit.OnBg(uikit.ColorBg, uikit.ColorError)
	systemStyle := uikit.OnBg(uikit.ColorBg, uikit.ColorTextMuted).Italic(true)

	padStyle := lipgloss.NewStyle().Background(uikit.ColorBg)

	if loadingOlder && p.Scroll == 0 {
		loadingStyle := uikit.OnBg(uikit.ColorBg, uikit.ColorTextMuted).
			Italic(true)
		uikit.WriteLine(b, loadingStyle.Render("  Loading older logs…"), w, uikit.ColorBg)
	}

	cEnd := min(end, committed)
	opts := lineRenderOpts{
		b: b, start: start, end: cEnd,
		padStyle: padStyle, stdoutStyle: stdoutStyle,
		stderrStyle: stderrStyle, systemStyle: systemStyle,
		// Per stream, so an embedded reset falls back to the pane's colours, not the
		// terminal default.
		stdoutBase: uikit.BaseSGR(logFg, uikit.ColorBg, false),
		stderrBase: uikit.BaseSGR(uikit.ColorError, uikit.ColorBg, false),
		systemBase: uikit.BaseSGR(uikit.ColorTextMuted, uikit.ColorBg, true),
	}
	if start < committed {
		if p.Cfg.LineNumbers {
			p.renderLinesWithNumbers(opts)
		} else {
			p.renderRows(opts, p.Lines[start:cEnd], padStyle.Render("  "), p.Cfg.HScroll && p.HScroll > 0)
		}
	}

	// The live overlay gets a blank gutter, so it reads as an in-place tail.
	if end > committed {
		gutter := padStyle.Render("  ")
		if p.Cfg.LineNumbers {
			gutter = padStyle.Width(p.lineNumWidth() + 1).Render("")
		}
		p.renderRows(opts, overlay[max(start-committed, 0):end-committed], gutter, false)
	}

	rendered := end - start + p.HeaderH
	for rendered < p.Height {
		uikit.WriteLine(b, "", w, uikit.ColorBg)
		rendered++
	}
}

type lineRenderOpts struct {
	b           *strings.Builder
	start, end  int
	padStyle    lipgloss.Style
	stdoutStyle uikit.Ink
	stderrStyle uikit.Ink
	systemStyle uikit.Ink
	stdoutBase  string
	stderrBase  string
	systemBase  string
}

func styleForStream(stream string, stdout, stderr, system uikit.Ink) uikit.Ink {
	switch stream {
	case "stderr":
		return stderr
	case "system":
		return system
	default:
		return stdout
	}
}

func (o lineRenderOpts) baseForStream(stream string) string {
	switch stream {
	case "stderr":
		return o.stderrBase
	case "system":
		return o.systemBase
	default:
		return o.stdoutBase
	}
}

func (p *Pane) renderLinesWithNumbers(o lineRenderOpts) {
	lnw := p.lineNumWidth()

	logContentWidth := p.LogContentWidth()

	hasLeftIndicator := p.HScroll > 0
	textAreaWidth := logContentWidth
	if hasLeftIndicator {
		textAreaWidth--
	}

	lineNumStyle := uikit.OnBg(uikit.ColorBg, uikit.ColorTextMuted)

	highlightBg := uikit.OnBg(uikit.ColorWarning, uikit.ColorBg).Bold(true)

	// Anchor lines get a ↻ marker, reversed under the cursor.
	anchorGutterStyle := uikit.OnBg(uikit.ColorBg, uikit.ColorSecondary)

	cursorGutterStyle := uikit.OnBg(uikit.ColorSecondary, uikit.ColorBg).Bold(true)

	matchGutterStyle := uikit.OnBg(uikit.ColorBg, uikit.ColorPrimary).Bold(true)

	for i := o.start; i < o.end; i++ {
		absLineNum := p.absoluteLineNumber(i)
		isHL := p.HighlightLine != 0 && int64(absLineNum) == p.HighlightLine

		row := p.Lines[i]
		isAnchor := row.FrameCount > 0
		isCursor := p.Cursor == i

		text, isMatch := p.markFindMatches(row.Text, isHL)

		marker := " "
		switch {
		case isAnchor:
			marker = "↻"
		case isMatch:
			marker = "•"
		}
		gutterStyle := lineNumStyle
		switch {
		case isHL:
			gutterStyle = highlightBg
		case isCursor && isAnchor:
			gutterStyle = cursorGutterStyle
		case isAnchor:
			gutterStyle = anchorGutterStyle
		case isMatch:
			gutterStyle = matchGutterStyle
		}
		lineNum := gutterStyle.Render(fmt.Sprintf("%*d%s", lnw, absLineNum, marker))
		sliced, clippedRight := uikit.SliceLineColumns(text, p.HScroll, textAreaWidth)
		sliced = trimTrailingCellIfClipped(sliced, clippedRight)

		textStyle := styleForStream(row.Stream, o.stdoutStyle, o.stderrStyle, o.systemStyle)
		base := o.baseForStream(row.Stream)
		padBg := uikit.ColorBg
		if isHL {
			textStyle = uikit.OnBg(uikit.ColorWarning, uikit.ColorBg).Bold(true)
			padBg = uikit.ColorWarning
			base = "" // search-highlight rows carry no user ANSI
		}
		lineContent := composeLineContent(sliced, base, hasLeftIndicator, clippedRight, textStyle)
		lineContent = uikit.PadLine(lineContent, logContentWidth, padBg)

		o.b.WriteString(lineNum + lineContent)
		o.b.WriteString("\n")
	}
}

// findMatchStyle closes with a full reset, which composeLineContent turns back
// into the row's own style.
var findMatchStyle = lipgloss.NewStyle().
	Background(uikit.ColorFindMatch).
	Foreground(uikit.ColorTextBright)

// markFindMatches also reports whether text matched. The current match's row is
// already amber, so its matches are reversed instead. A matching row is drawn from
// ANSI-stripped text, so its own colours drop out while the find is active.
// ponytail: keeping them would mean mapping offsets back through the escapes.
func (p *Pane) markFindMatches(text string, current bool) (string, bool) {
	if p.FindRanges == nil {
		return text, false
	}
	spans := p.FindRanges(text)
	if len(spans) == 0 {
		return text, false
	}
	plain := ansi.Strip(text)
	var b strings.Builder
	last := 0
	for _, sp := range spans {
		b.WriteString(plain[last:sp[0]])
		if current {
			b.WriteString("\x1b[7m" + plain[sp[0]:sp[1]] + "\x1b[27m")
		} else {
			b.WriteString(findMatchStyle.Render(plain[sp[0]:sp[1]]))
		}
		last = sp[1]
	}
	b.WriteString(plain[last:])
	return b.String(), true
}

// trimTrailingCellIfClipped frees a cell for the "▸" indicator. It trims by width,
// as dropping a zero-width trailing rune would free nothing.
func trimTrailingCellIfClipped(sliced string, clippedRight bool) string {
	if !clippedRight {
		return sliced
	}
	return ansi.Truncate(sliced, max(uikit.VisibleWidth(sliced)-1, 0), "")
}

func (p *Pane) renderRows(o lineRenderOpts, rows []Line, gutter string, leftIndicator bool) {
	logContentWidth := p.LogContentWidth()
	textAreaWidth := logContentWidth
	if leftIndicator {
		textAreaWidth--
	}
	for _, row := range rows {
		sliced, clippedRight := p.sliceRowText(row.Text, textAreaWidth)
		textStyle := styleForStream(row.Stream, o.stdoutStyle, o.stderrStyle, o.systemStyle)
		lineContent := composeLineContent(sliced, o.baseForStream(row.Stream), leftIndicator, clippedRight, textStyle)
		o.b.WriteString(gutter)
		uikit.WriteLine(o.b, lineContent, logContentWidth, uikit.ColorBg)
	}
}

func (p *Pane) sliceRowText(text string, textAreaWidth int) (sliced string, clippedRight bool) {
	if !p.Cfg.HScroll {
		return text, false
	}
	sliced, clippedRight = uikit.SliceLineColumns(text, p.HScroll, textAreaWidth)
	return trimTrailingCellIfClipped(sliced, clippedRight), clippedRight
}

var scrollIndicatorStyle = uikit.OnBg(uikit.ColorBg, uikit.ColorTextMuted)

// composeLineContent re-asserts base, the text style's opening SGR, after any
// reset in sliced, so captured output can't bleed the pane's colours.
func composeLineContent(sliced, base string, hasLeftIndicator, clippedRight bool, textStyle uikit.Ink) string {
	sliced = uikit.ReassertResets(sliced, base)
	var lineContent string
	if hasLeftIndicator {
		lineContent = scrollIndicatorStyle.Render("◂") + textStyle.Render(sliced)
	} else {
		lineContent = textStyle.Render(sliced)
	}
	if clippedRight {
		lineContent += scrollIndicatorStyle.Render("▸")
	}
	return lineContent
}
