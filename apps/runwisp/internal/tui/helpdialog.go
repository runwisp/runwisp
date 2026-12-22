// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/keys"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

// HelpDialog renders a centered modal listing all keyboard shortcuts, grouped
// by context. Opened with `?` from anywhere outside text-input overlays. The
// reference table is taller than most terminals, so the content area scrolls.
type HelpDialog struct {
	scroll   modalScroll
	readOnly bool // leave out actions a read-only session can't take
}

// Update reports whether the dialog should close.
func (d *HelpDialog) Update(msg tea.Msg) (tea.Cmd, bool) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		return nil, d.handleKey(msg.String())
	case tea.MouseMsg:
		return nil, d.handleMouse(msg)
	}
	return nil, false
}

// handleKey applies a keypress, returning true on a close key.
func (d *HelpDialog) handleKey(key string) bool {
	switch key {
	case "?", "esc", "enter", "q":
		return true
	}
	d.scroll.handleKey(key)
	return false
}

// handleMouse scrolls on the wheel and closes on any other press.
func (d *HelpDialog) handleMouse(msg tea.MouseMsg) bool {
	switch msg := msg.(type) {
	case tea.MouseWheelMsg:
		d.scroll.handleWheel(msg)
	case tea.MouseClickMsg:
		return true
	}
	return false
}

func (d *HelpDialog) View(screenWidth, screenHeight int) string {
	keyColWidth := helpKeyColWidth(d.readOnly)
	dialogWidth, innerWidth := modalDimensions(screenWidth, 72, 44)

	lines := []string{
		modalEmptyLine(innerWidth),
		modalSurfaceLine("Keyboard Shortcuts", innerWidth, uikit.ColorTextBright, true),
	}
	lines = append(lines, d.scroll.window(helpContentLines(d.readOnly, innerWidth, keyColWidth), modalBodyRows(screenHeight))...)
	lines = append(lines, modalFooter(d.scroll.hint("? / esc close"), innerWidth)...)

	box := renderModalBox(screenWidth, screenHeight, dialogWidth, uikit.ColorSecondary, lines)
	return box.view
}

// helpContentLines flattens every section into the scrollable body: a blank
// spacer and bold header per section, followed by its key→description rows.
func helpContentLines(readOnly bool, innerWidth, keyColWidth int) []string {
	var lines []string
	for _, section := range helpSections(readOnly) {
		lines = append(lines,
			modalEmptyLine(innerWidth),
			modalSectionLine(section.Title, innerWidth),
		)
		for _, b := range section.Bindings {
			lines = append(lines, helpEntryLines(b, keyColWidth, innerWidth)...)
		}
	}
	return lines
}

// helpSections is the key reference plus a legend for the sidebar's task
// status marks, built from the marks themselves so the two can't drift. A
// read-only session gets no write actions, and no section left empty by that.
func helpSections(readOnly bool) []keys.Section {
	sections := slices.Clone(keys.OverlaySections)
	if readOnly {
		sections = sections[:0:0]
		for _, section := range keys.OverlaySections {
			section.Bindings = slices.DeleteFunc(slices.Clone(section.Bindings), func(b keys.Binding) bool { return b.Writes })
			if len(section.Bindings) > 0 {
				sections = append(sections, section)
			}
		}
	}
	legend := keys.Section{Title: "Sidebar marks"}
	for _, mark := range uikit.TaskMarks {
		legend.Bindings = append(legend.Bindings, keys.Binding{Keys: mark.Glyph, Desc: mark.Meaning})
	}
	return append(sections, legend)
}

// helpKeyColWidth fits the widest key combo plus its 2-cell indent and a
// 2-cell gap, so no combo ever wraps.
func helpKeyColWidth(readOnly bool) int {
	w := 0
	for _, section := range helpSections(readOnly) {
		for _, b := range section.Bindings {
			w = max(w, uikit.VisibleWidth(b.Keys))
		}
	}
	return w + 4
}

// helpEntryLines renders one "keys → description" entry. The keys sit
// right-aligned against the description, so a short key isn't stranded far
// from what it does. A description too long for one row wraps under itself
// (hanging indent), and each wrapped row is its own line so the scroll math
// counts it.
func helpEntryLines(b keys.Binding, keyColWidth, innerWidth int) []string {
	keyCol := lipgloss.NewStyle().
		Background(uikit.ColorBgLight).
		Width(keyColWidth-2).
		Align(lipgloss.Right).
		Render(helpKeys(b.Keys)) +
		uikit.OnBg(uikit.ColorBgLight, uikit.ColorText).Render("  ")
	descWidth := max(innerWidth-keyColWidth, 1)
	desc := uikit.OnBg(uikit.ColorBgLight, uikit.ColorText).
		Style().Width(descWidth).
		Render(b.Desc)
	keyCol = lipgloss.NewStyle().Height(lipgloss.Height(desc)).Background(uikit.ColorBgLight).Render(keyCol)
	return strings.Split(lipgloss.JoinHorizontal(lipgloss.Top, keyCol, desc), "\n")
}

// helpKeys draws a key combo bright and bold, with its "/" and "·"
// separators dimmed so the keys themselves stand out.
func helpKeys(combo string) string {
	key := uikit.OnBg(uikit.ColorBgLight, uikit.ColorTextBright).Bold(true)
	sep := uikit.OnBg(uikit.ColorBgLight, uikit.ColorTextDim)
	space := uikit.OnBg(uikit.ColorBgLight, uikit.ColorText).Render(" ")
	parts := strings.Split(combo, " ")
	for i, p := range parts {
		if p == "/" || p == "·" {
			parts[i] = sep.Render(p)
		} else {
			parts[i] = key.Render(p)
		}
	}
	return strings.Join(parts, space)
}
