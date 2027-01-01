// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package logsearch

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

func (m *Model) View(width, height int) string {
	w := max(width-8, 40)

	titleStyle := uikit.OnBg(uikit.ColorBg, uikit.ColorPrimary).Bold(true)
	mutedStyle := uikit.OnBg(uikit.ColorBg, uikit.ColorTextMuted)
	errStyle := uikit.OnBg(uikit.ColorBg, uikit.ColorError)

	var b strings.Builder
	b.WriteString(titleStyle.Render(fmt.Sprintf("Search logs for %s", m.taskName)))
	b.WriteString("\n\n")
	b.WriteString(m.input.View())
	b.WriteString("\n")
	flags := []string{}
	if m.regex {
		flags = append(flags, "regex")
	} else {
		flags = append(flags, "substring")
	}
	if m.caseSensitive {
		flags = append(flags, "case-sensitive")
	}
	b.WriteString(mutedStyle.Render(fmt.Sprintf("(%s) — tab: regex · alt+c: case · enter: search · esc: close", strings.Join(flags, ", "))))
	b.WriteString("\n\n")

	switch {
	case m.loading:
		b.WriteString(mutedStyle.Render("Searching…"))
	case m.errMsg != "":
		b.WriteString(errStyle.Render(m.errMsg))
	case len(m.hits) == 0 && m.input.Value() != "" && m.searchOptions() == m.lastSearched:
		b.WriteString(mutedStyle.Render("No matches."))
	default:
		m.renderHits(&b, w)
	}

	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(uikit.ColorPrimary).
		BorderBackground(uikit.ColorBg).
		Background(uikit.ColorBg).
		Padding(1, 2).
		Width(w)
	rendered := box.Render(b.String())
	return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, rendered,
		lipgloss.WithWhitespaceStyle(lipgloss.NewStyle().Background(uikit.ColorBg)))
}

func (m *Model) renderHits(b *strings.Builder, width int) {
	hitStyle := uikit.OnBg(uikit.ColorBg, uikit.ColorText)
	selStyle := uikit.OnBg(uikit.ColorPrimary, uikit.ColorBg)
	mutedStyle := uikit.OnBg(uikit.ColorBg, uikit.ColorTextMuted)

	total := len(m.hits)
	start, end := hitWindow(m.cursor, total)
	for i := start; i < end; i++ {
		h := m.hits[i]
		runShort := h.RunID
		if len(runShort) > 6 {
			runShort = runShort[len(runShort)-6:]
		}
		line := fmt.Sprintf("%s  L%-6d  %s", runShort, h.N+1, uikit.SanitizeControls(h.Text))
		line = uikit.TruncateToWidth(line, width-6)
		prefix := "  "
		style := hitStyle
		if i == m.cursor {
			prefix = "▶ "
			style = selStyle
		}
		b.WriteString(prefix + style.Render(line))
		b.WriteString("\n")
	}
	if total > maxVisibleHits {
		b.WriteString(mutedStyle.Render(fmt.Sprintf("hits %d–%d of %d", start+1, end, total)))
	}
}

// hitWindow returns the [start, end) hits to render, at most maxVisibleHits and
// always including the cursor.
func hitWindow(cursor, total int) (start, end int) {
	if total <= maxVisibleHits {
		return 0, total
	}
	start = 0
	if cursor >= maxVisibleHits {
		start = cursor - maxVisibleHits + 1
	}
	if start > total-maxVisibleHits {
		start = total - maxVisibleHits
	}
	return start, start + maxVisibleHits
}
