// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"strconv"

	tea "charm.land/bubbletea/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

// LogHistoryDialog shows the whole-region frames a settled progress bar passed
// through, oldest first, with the committed line last.
type LogHistoryDialog struct {
	line   int64     // absolute (0-based) anchor line number, for the title
	rows   []histRow // flattened, pre-rendered display rows
	scroll modalScroll
}

type histRow struct {
	text   string
	header bool
}

func NewLogHistoryDialog(line int64, frames [][]string, committed string) *LogHistoryDialog {
	var rows []histRow
	for i, frame := range frames {
		rows = append(rows, histRow{text: frameLabel(i+1, len(frames)), header: true})
		for _, r := range frame {
			rows = append(rows, histRow{text: uikit.SanitizeControls(r)})
		}
	}
	rows = append(rows, histRow{text: "committed", header: true})
	rows = append(rows, histRow{text: uikit.SanitizeControls(committed)})
	return &LogHistoryDialog{line: line, rows: rows, scroll: modalScroll{viewport: logHistoryVisibleRows, total: len(rows)}}
}

func frameLabel(n, total int) string {
	return "Frame " + strconv.Itoa(n) + " of " + strconv.Itoa(total)
}

const logHistoryVisibleRows = 16

func (d *LogHistoryDialog) Update(msg tea.Msg) (tea.Cmd, bool) {
	return nil, d.scroll.update(msg, "esc", "enter", "q")
}

func (d *LogHistoryDialog) View(screenWidth, screenHeight int) string {
	dialogWidth, innerWidth := modalDimensions(screenWidth, 88, 48)

	lines := modalHeader("Frame history — line "+strconv.Itoa(int(d.line)+1), innerWidth, uikit.ColorTextBright)

	body := make([]string, len(d.rows))
	for i, r := range d.rows {
		body[i] = histContentLine(r, innerWidth)
	}
	lines = append(lines, d.scroll.window(body, logHistoryVisibleRows)...)
	lines = append(lines, modalFooter(d.scroll.hint("esc close"), innerWidth)...)

	return renderModalBox(screenWidth, screenHeight, dialogWidth, uikit.ColorSecondary, lines).view
}

// histContentLine clips one row by display columns. SGR in committed text is kept
// so colour survives.
func histContentLine(r histRow, innerWidth int) string {
	if r.header {
		return modalSectionLine(r.text, innerWidth)
	}
	sliced, _ := uikit.SliceLineColumns(r.text, 0, innerWidth)
	// Restore the modal's colours after an embedded reset, or captured ANSI would
	// bleed.
	sliced = uikit.ReassertResets(sliced, uikit.BaseSGR(uikit.ColorText, uikit.ColorBgLight, false))
	return uikit.OnBg(uikit.ColorBgLight, uikit.ColorText).
		Style().Width(innerWidth).
		Render(sliced)
}
