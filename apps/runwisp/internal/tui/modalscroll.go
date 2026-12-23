// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"image/color"
	"slices"

	tea "charm.land/bubbletea/v2"
)

// modalScroll is the scroll state of a modal whose body can outgrow the screen.
// The title and footer stay fixed.
type modalScroll struct {
	offset int

	// viewport (in body rows) and total are cached by window so key handling can
	// clamp scrolling.
	viewport int
	total    int
}

// Accent bar, blank and title above; blank, hint and blank below.
const modalChromeRows = 6

// modalBodyRows leaves a row of margin above and below the box.
func modalBodyRows(screenHeight int) int {
	return screenHeight - modalChromeRows - 2
}

// update scrolls, and reports whether to close: on a closeKeys key or a click.
func (s *modalScroll) update(msg tea.Msg, closeKeys ...string) bool {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		if slices.Contains(closeKeys, msg.String()) {
			return true
		}
		s.handleKey(msg.String())
	case tea.MouseWheelMsg:
		s.handleWheel(msg)
	case tea.MouseClickMsg:
		return true
	}
	return false
}

func (s *modalScroll) handleKey(key string) {
	switch key {
	case "up", "k":
		s.scrollBy(-1)
	case "down", "j":
		s.scrollBy(1)
	case "pgup":
		s.scrollBy(-s.viewport)
	case "pgdown":
		s.scrollBy(s.viewport)
	case "g", "home":
		s.offset = 0
	case "G", "end":
		s.offset = s.maxScroll()
	}
}

func (s *modalScroll) handleWheel(msg tea.MouseWheelMsg) {
	switch msg.Button {
	case tea.MouseWheelUp:
		s.scrollBy(-1)
	case tea.MouseWheelDown:
		s.scrollBy(1)
	}
}

func (s *modalScroll) scrollBy(delta int) {
	s.offset = min(max(s.offset+delta, 0), s.maxScroll())
}

func (s *modalScroll) maxScroll() int {
	return max(s.total-s.viewport, 0)
}

// window returns the visible body lines, at least 3, clamping the offset to the
// body's current length.
func (s *modalScroll) window(body []string, rows int) []string {
	s.viewport = min(max(rows, 3), len(body))
	s.total = len(body)
	s.offset = min(s.offset, s.maxScroll())
	return body[s.offset : s.offset+s.viewport]
}

// card is the modal's lines. The body brings its own leading blank row.
func (s *modalScroll) card(title string, fg color.Color, body []string, closeHint string, innerWidth, screenHeight int) []string {
	lines := []string{modalEmptyLine(innerWidth), modalSurfaceLine(title, innerWidth, fg, true)}
	lines = append(lines, s.window(body, modalBodyRows(screenHeight))...)
	return append(lines, modalFooter(s.hint(closeHint), innerWidth)...)
}

// hint adds the scroll keys only when there is anything to scroll.
func (s *modalScroll) hint(closeHint string) string {
	if s.maxScroll() == 0 {
		return closeHint
	}
	return "↑/↓ scroll · " + closeHint
}
