// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package uikit

import (
	"image/color"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

// trailingEscapes matches ANSI escape sequences at the end of a string. ansi.Cut
// keeps zero-width sequences past the cut, so SliceLineColumns strips them.
var trailingEscapes = regexp.MustCompile(`(?:\x1b\[[0-9;:?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-Z\\-_])+$`)

// VisibleWidth equals ansi.StringWidth, with a fast path for ASCII, SGR codes and
// the symbols in isOneCell, because the grapheme walk dominates the render loop.
func VisibleWidth(s string) int {
	w, i, n := 0, 0, len(s)
	for i < n {
		c := s[i]
		switch {
		case c >= utf8.RuneSelf:
			r, size := utf8.DecodeRuneInString(s[i:])
			if !isOneCell(r) {
				return ansi.StringWidth(s)
			}
			w++
			i += size
		case c == 0x1b:
			next, ok := skipCSI(s, i)
			if !ok {
				return ansi.StringWidth(s)
			}
			i = next
		case c >= 0x20 && c != 0x7f:
			w++
			i++
		default:
			i++ // other C0 control byte — zero width
		}
	}
	return w
}

// isOneCell reports whether the non-ASCII rune r always takes one cell and never
// joins its neighbours. It may say false for a narrow rune, which only costs
// speed.
func isOneCell(r rune) bool {
	switch {
	case r < 0x300:
		return r >= 0xa1 && r != 0xad // soft hyphen
	case r < 0x2500:
		return r >= 0x2010 && r <= 0x2027 || r >= 0x2190 && r <= 0x21ff
	}
	return r <= 0x25fc || r == '✓' || r == '✗' || r == '★'
}

// skipCSI returns the index just past the CSI sequence at s[i], which must be ESC.
// ok is false when there is none.
func skipCSI(s string, i int) (int, bool) {
	n := len(s)
	if i+1 >= n || s[i+1] != '[' {
		return 0, false
	}
	i += 2
	for i < n && (s[i] < 0x40 || s[i] > 0x7e) {
		i++
	}
	if i < n {
		i++ // step past the CSI final byte
	}
	return i, true
}

// SanitizeControls strips terminal control sequences from captured output, so a
// malicious log line can't drive the operator's terminal (titles, clipboard
// writes, cursor moves). Only SGR colours and tabs survive. Applied once at
// ingestion, before a line is stored, so every render path is safe.
func SanitizeControls(s string) string {
	if strings.IndexFunc(s, isStrayControl) < 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i, n := 0, len(s); i < n; {
		c := s[i]
		switch {
		case c == 0x1b:
			i = copyOrDropEscape(&b, s, i)
		case c != '\t' && (c < 0x20 || c == 0x7f):
			i++ // stray C0 / DEL — drop (tab is preserved below)
		default:
			b.WriteByte(c) // printable ASCII, tab, or a UTF-8 continuation byte
			i++
		}
	}
	return b.String()
}

// isStrayControl: ESC, or any C0/DEL except tab.
func isStrayControl(r rune) bool {
	return r == 0x1b || r == 0x7f || (r < 0x20 && r != '\t')
}

// copyOrDropEscape copies an SGR sequence at s[i] to b and drops any other. It
// returns the index just past the sequence.
func copyOrDropEscape(b *strings.Builder, s string, i int) int {
	n := len(s)
	if i+1 >= n {
		return n // lone trailing ESC — drop
	}
	switch s[i+1] {
	case '[': // CSI — keep only SGR (final byte 'm')
		j := i + 2
		for j < n && s[j] >= 0x20 && s[j] <= 0x3f { // parameter/intermediate bytes
			j++
		}
		if j >= n || s[j] < 0x40 || s[j] > 0x7e {
			return n // malformed / unterminated — drop to end
		}
		if s[j] == 'm' {
			b.WriteString(s[i : j+1])
		}
		return j + 1
	case ']', 'P', 'X', '^', '_': // OSC / DCS / SOS / PM / APC string — drop whole
		return skipStringSequence(s, i+2)
	default: // two-byte Fe escape (or lone ESC + byte) — drop
		return i + 2
	}
}

// skipStringSequence returns the index past the terminator (BEL or ST), or the
// end of s when unterminated.
func skipStringSequence(s string, j int) int {
	n := len(s)
	for j < n {
		if s[j] == 0x07 { // BEL
			return j + 1
		}
		if s[j] == 0x1b && j+1 < n && s[j+1] == '\\' { // ST
			return j + 2
		}
		j++
	}
	return n
}

// FillBg returns n spaces painted with bg, the same bytes as lipgloss without its
// per-call cost in the scroll render path.
func FillBg(n int, bg color.Color) string {
	if n <= 0 {
		return ""
	}
	return bgSGR(bg) + strings.Repeat(" ", n) + "\x1b[m"
}

// Derived once per theme, for the backgrounds nearly every padded row uses.
var sgrBg, sgrBgLight, sgrBgRaised string

func init() { cacheBgSGR() }

func cacheBgSGR() {
	sgrBg = ansi.NewStyle().BackgroundColor(ColorBg).String()
	sgrBgLight = ansi.NewStyle().BackgroundColor(ColorBgLight).String()
	sgrBgRaised = ansi.NewStyle().BackgroundColor(ColorBgRaised).String()
}

func bgSGR(bg color.Color) string {
	switch bg {
	case ColorBg:
		return sgrBg
	case ColorBgLight:
		return sgrBgLight
	case ColorBgRaised:
		return sgrBgRaised
	}
	return ansi.NewStyle().BackgroundColor(bg).String()
}

// TruncateToWidth cuts s to w visible columns, with an ellipsis when it had to
// cut. It is ANSI-aware.
func TruncateToWidth(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if VisibleWidth(s) <= w {
		return s
	}
	return ansi.Truncate(s, w, "…")
}

// BaseSGR returns the pane's own colour state, to re-assert after an embedded
// reset.
func BaseSGR(fg, bg color.Color, italic bool) string {
	s := ansi.NewStyle().BackgroundColor(bg).ForegroundColor(fg)
	if italic {
		s = s.Italic(true)
	}
	return s.String()
}

// ReassertResets makes a reset inside captured output fall back to base, the
// pane's own colours, instead of the terminal default.
// ponytail: only bare \x1b[0m / \x1b[m are handled; combined resets like
// \x1b[0;32m aren't split — split those too if a job emits them.
func ReassertResets(text, base string) string {
	if base == "" || !strings.Contains(text, "\x1b[") {
		return text
	}
	text = strings.ReplaceAll(text, "\x1b[0m", "\x1b[0m"+base)
	return strings.ReplaceAll(text, "\x1b[m", "\x1b[m"+base)
}

// SliceLineColumns returns at most cols visible columns of s from column start,
// and whether content extends beyond. Tabs expand to 4 spaces. Colour sequences
// before the window are kept, so the slice inherits the right colours.
func SliceLineColumns(s string, start, cols int) (string, bool) {
	if cols <= 0 {
		return "", false
	}
	s = strings.ReplaceAll(s, "\t", "    ")
	clipped := VisibleWidth(s) > start+cols
	if start <= 0 && !clipped {
		return s, false
	}
	out := ansi.Cut(s, start, start+cols)
	if clipped {
		out = trailingEscapes.ReplaceAllString(out, "")
	}
	return out, clipped
}

// OverlayAt draws box on top of base at column x, row y, clamped to 0. Box lines
// outside base are dropped.
func OverlayAt(base, box string, x, y int) string {
	x, y = max(x, 0), max(y, 0)
	lines := strings.Split(base, "\n")
	for i, boxLine := range strings.Split(box, "\n") {
		row := y + i
		if row >= len(lines) {
			break
		}
		line := lines[row]
		lineW := VisibleWidth(line)
		left := ansi.Cut(line, 0, x)
		if gap := x - lineW; gap > 0 {
			left += strings.Repeat(" ", gap)
		}
		right := ansi.Cut(line, x+VisibleWidth(boxLine), lineW)
		lines[row] = left + "\x1b[0m" + boxLine + "\x1b[0m" + right
	}
	return strings.Join(lines, "\n")
}
