// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

// CopyDialog shows selectable text for manual copying when the clipboard is
// unavailable (SSH without xclip, containers).
type CopyDialog struct {
	title string
	value string
}

func NewCopyDialog(title, value string) *CopyDialog {
	return &CopyDialog{title: title, value: value}
}

func (d *CopyDialog) Update(msg tea.Msg) (tea.Cmd, bool) {
	return nil, isTextModalDismiss(msg)
}

func (d *CopyDialog) View(screenWidth, screenHeight int) string {
	valueLen := len([]rune(d.value))
	dialogWidth, innerWidth := modalDimensions(screenWidth, valueLen+8, 44)

	valueBg := uikit.ColorBgRaised
	valueStr := uikit.OnBg(valueBg, uikit.ColorTextBright).
		Bold(true).
		Style().Padding(0, 1).
		Width(innerWidth).
		Align(lipgloss.Center).
		Render(d.value)

	lines := append(modalHeader(d.title, innerWidth, uikit.ColorTextBright), valueStr)
	lines = append(lines, modalFooter("select text above · esc/enter close", innerWidth)...)
	return renderModalBox(screenWidth, screenHeight, dialogWidth, uikit.ColorSecondary, lines).view
}
