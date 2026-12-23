// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"golang.org/x/term"
)

// Terminal rendering helpers. They live here because internal/textutil stays
// dependency-free and these need x/ansi.

const maxRenderWidth = 100

// Below minRenderWidth, wrapping makes more shredded lines than it saves, so text
// is left alone.
const minRenderWidth = 40

// terminalWidth is how many cells wide w is, or 0 ("don't wrap") when w is not a
// terminal, so a line survives being piped into grep. $COLUMNS overrides it. It
// asks w and not os.Stdout, as these summaries go to stderr.
func terminalWidth(w io.Writer) int {
	if cols, ok := columnsFromEnv(); ok {
		return clampRenderWidth(cols)
	}
	fder, ok := w.(interface{ Fd() uintptr })
	if !ok {
		return 0
	}
	// An error here means "not a terminal".
	cols, _, err := term.GetSize(int(fder.Fd()))
	if err != nil {
		return 0
	}
	return clampRenderWidth(cols)
}

// columnsFromEnv ignores a $COLUMNS that isn't a positive integer.
func columnsFromEnv() (int, bool) {
	raw := strings.TrimSpace(os.Getenv("COLUMNS"))
	if raw == "" {
		return 0, false
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func clampRenderWidth(cols int) int {
	switch {
	case cols < minRenderWidth:
		return 0
	case cols > maxRenderWidth:
		return maxRenderWidth
	default:
		return cols
	}
}

// wrapAfter wraps text to width cells. The first line starts at column firstCol,
// the rest are indented to hanging, and the lines carry their own indentation.
// Width 0 means don't wrap. text must be plain, or a line break can land inside
// an escape sequence.
func wrapAfter(text string, width, firstCol, hanging int) []string {
	// Tabs would break the column arithmetic, and `run` scripts contain them.
	text = strings.ReplaceAll(text, "\t", "    ")

	if width <= 0 {
		return indentEach(strings.Split(text, "\n"), firstCol, hanging)
	}

	// The deepest indent decides the room left, so a continuation can't overflow.
	limit := max(width-max(firstCol, hanging), 1)
	return indentEach(wrapToLimit(text, limit), firstCol, hanging)
}

// wrapToLimit breaks at whitespace only, hard-breaking a token that can't fit.
// ansi.Wrap and ansi.Wordwrap also break at hyphens, which would make a wrapped
// shell command read as a different one.
func wrapToLimit(text string, limit int) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		out = append(out, wrapLineToLimit(line, limit)...)
	}
	return out
}

// wrapLineToLimit returns a line that already fits untouched, spacing and all.
func wrapLineToLimit(line string, limit int) []string {
	if ansi.StringWidth(line) <= limit {
		return []string{line}
	}
	var out []string
	var cur strings.Builder
	flush := func() {
		out = append(out, cur.String())
		cur.Reset()
	}
	for _, word := range strings.Fields(line) {
		width := ansi.StringWidth(word)
		if cur.Len() > 0 {
			if ansi.StringWidth(cur.String())+1+width <= limit {
				cur.WriteString(" ")
				cur.WriteString(word)
				continue
			}
			flush()
		}
		if width <= limit {
			cur.WriteString(word)
			continue
		}
		// Break an overlong token by cell and keep its remainder for the next words.
		parts := strings.Split(ansi.Hardwrap(word, limit, true), "\n")
		out = append(out, parts[:len(parts)-1]...)
		cur.WriteString(parts[len(parts)-1])
	}
	if cur.Len() > 0 {
		flush()
	}
	return out
}

// indentEach leaves empty lines empty, without trailing whitespace.
func indentEach(lines []string, firstCol, hanging int) []string {
	out := make([]string, 0, len(lines))
	for i, line := range lines {
		if line == "" {
			out = append(out, "")
			continue
		}
		pad := hanging
		if i == 0 {
			pad = firstCol
		}
		out = append(out, strings.Repeat(" ", pad)+line)
	}
	return out
}

// padTo right-pads s to width display cells, so a wide character doesn't shift
// the next column. A longer string is returned unchanged.
func padTo(s string, width int) string {
	if gap := width - ansi.StringWidth(s); gap > 0 {
		return s + strings.Repeat(" ", gap)
	}
	return s
}

// isTerminal ignores $COLUMNS, which a shell may export into a pipe too.
func isTerminal(w io.Writer) bool {
	f, ok := w.(interface{ Fd() uintptr })
	return ok && term.IsTerminal(int(f.Fd()))
}
