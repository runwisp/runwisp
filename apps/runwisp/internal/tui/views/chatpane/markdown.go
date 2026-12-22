// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package chatpane

import (
	"image/color"
	"regexp"
	"strings"

	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"
	"github.com/charmbracelet/x/ansi"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

var (
	mdHeading = regexp.MustCompile(`^#{1,6}\s+(.*?)\s*#*$`)
	mdItem    = regexp.MustCompile(`^(\s*)([-*+]|\d+[.)])\s+(.*)$`)
	mdRule    = regexp.MustCompile(`^\s*([-*_])(\s*[-*_]){2,}\s*$`)
	mdDivider = regexp.MustCompile(`^\s*\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)*\|?\s*$`)
	// mdInline finds code spans first, so nothing inside one is styled.
	mdInline = regexp.MustCompile("`([^`]+)`" + `|\*\*(.+?)\*\*|\[([^\]]+)\]\(([^)\s]+)\)|\*([^*\s](?:[^*]*[^*\s])?)\*`)
)

// markdown renders what an agent says as lines of at most w cells: headings,
// lists, code, tables, bold, italic and links. Anything else stays as written.
func markdown(text string, w int) []string {
	body := uikit.OnBg(uikit.ColorBg, uikit.ColorText)
	var out []string
	lines := plainLines(text)
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~"):
			fence := trimmed[:3]
			end := until(lines, i+1, func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), fence) })
			out = append(out, codeLines(lines[i+1:end], w, uikit.ColorBgLight, uikit.ColorText)...)
			i = end
		case strings.Contains(line, "|") && i+1 < len(lines) && strings.Contains(lines[i+1], "|") && mdDivider.MatchString(lines[i+1]):
			end := until(lines, i+2, func(l string) bool { return !strings.Contains(l, "|") })
			out = append(out, tableLines(line, lines[i+2:end], w)...)
			i = end - 1
		case mdRule.MatchString(line):
			out = append(out, uikit.OnBg(uikit.ColorBg, uikit.ColorButtonRaised).Render(strings.Repeat("─", w)))
		case mdHeading.MatchString(line):
			heading := mdHeading.FindStringSubmatch(line)[1]
			out = append(out, wrap(inline(heading, uikit.OnBg(uikit.ColorBg, uikit.ColorTextBright).Bold(true)), w)...)
		case mdItem.MatchString(line):
			out = append(out, listItem(mdItem.FindStringSubmatch(line), body, w)...)
		case strings.HasPrefix(trimmed, ">"):
			quote := strings.TrimSpace(strings.TrimPrefix(trimmed, ">"))
			for _, l := range wrap(inline(quote, uikit.OnBg(uikit.ColorBg, uikit.ColorTextDim)), w-2) {
				out = append(out, uikit.OnBg(uikit.ColorBg, uikit.ColorTextMuted).Render("│ ")+l)
			}
		default:
			out = append(out, wrap(inline(line, body), w)...)
		}
	}
	return out
}

// until is the index of the first line from start on that stop holds for, or
// the number of lines.
func until(lines []string, start int, stop func(string) bool) int {
	for i := start; i < len(lines); i++ {
		if stop(lines[i]) {
			return i
		}
	}
	return len(lines)
}

// listItem draws an mdItem match: its indent, its mark and its text.
func listItem(item []string, body uikit.Ink, w int) []string {
	mark := item[2]
	if len(mark) == 1 {
		mark = "•"
	}
	indent := strings.Repeat(" ", min(len(item[1]), w/3))
	return hang(uikit.OnBg(uikit.ColorBg, uikit.ColorTextMuted).Render(indent+mark+" "), inline(item[3], body), w)
}

// inline styles the spans of one line of Markdown over base.
func inline(text string, base uikit.Ink) string {
	var b strings.Builder
	write := func(style uikit.Ink, s string) {
		if s != "" {
			b.WriteString(style.Render(s))
		}
	}
	at := 0
	for _, m := range mdInline.FindAllStringSubmatchIndex(text, -1) {
		write(base, text[at:m[0]])
		at = m[1]
		group := func(n int) string { return text[m[2*n]:m[2*n+1]] }
		switch {
		case m[2] >= 0:
			write(base.Foreground(uikit.ColorPrimary), group(1))
		case m[4] >= 0:
			b.WriteString(inline(group(2), base.Foreground(uikit.ColorTextBright).Bold(true)))
		case m[6] >= 0:
			write(base.Foreground(uikit.ColorTextBright), group(3))
			if url := group(4); url != group(3) {
				write(base.Foreground(uikit.ColorTextMuted), " ("+url+")")
			}
		default:
			write(base.Italic(true), group(5))
		}
	}
	write(base, text[at:])
	return b.String()
}

// tableLines draws a table as wide as it needs, or as wide as fits.
func tableLines(head string, rows []string, w int) []string {
	cells := func(line string) []string {
		line = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(line), "|"), "|")
		out := strings.Split(line, "|")
		for i := range out {
			out[i] = strings.TrimSpace(out[i])
		}
		return out
	}
	body := uikit.OnBg(uikit.ColorBg, uikit.ColorText)
	bold := uikit.OnBg(uikit.ColorBg, uikit.ColorTextBright).Bold(true)
	headers := cells(head)
	for i := range headers {
		headers[i] = inline(headers[i], bold)
	}
	t := table.New().Headers(headers...).
		Border(lipgloss.NormalBorder()).
		BorderStyle(uikit.OnBg(uikit.ColorBg, uikit.ColorButtonRaised).Style()).
		StyleFunc(func(int, int) lipgloss.Style { return body.Style().Padding(0, 1) })
	for _, r := range rows {
		row := cells(r)
		for i := range row {
			row[i] = inline(row[i], body)
		}
		t.Row(row...)
	}
	if lipgloss.Width(t.Render()) > w {
		t.Width(w)
	}
	return strings.Split(t.Render(), "\n")
}

// codeLines draws text as it is on a surface of its own, breaking a line only
// where the pane ends.
func codeLines(lines []string, w int, bg, fg color.Color) []string {
	style := uikit.OnBg(bg, fg)
	var out []string
	for _, line := range lines {
		for part := range strings.SplitSeq(ansi.Hardwrap(line, max(w-2, 1), true), "\n") {
			out = append(out, uikit.PadLine(style.Render(" "+part), w, bg))
		}
	}
	return out
}

// hang renders text behind lead, its further lines indented as far.
func hang(lead, text string, w int) []string {
	leadW := lipgloss.Width(lead)
	lines := wrap(text, w-leadW)
	for i := range lines {
		if i == 0 {
			lines[i] = lead + lines[i]
		} else {
			lines[i] = uikit.FillBg(leadW, uikit.ColorBg) + lines[i]
		}
	}
	return lines
}

// wrap breaks styled text into lines of at most w cells.
func wrap(text string, w int) []string {
	return strings.Split(lipgloss.Wrap(text, max(w, 1), ""), "\n")
}

// plainLines splits text an agent or a tool wrote, without anything in it that
// could drive the operator's terminal.
func plainLines(text string) []string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	for i, line := range lines {
		lines[i] = strings.ReplaceAll(ansi.Strip(uikit.SanitizeControls(line)), "\t", "    ")
	}
	return lines
}
