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

// trailingEscapes matches a run of ANSI escape sequences anchored at the end of
// a string (CSI, OSC, and other Fe sequences). ansi.Cut keeps zero-width
// sequences that sit past the visible cut point; SliceLineColumns drops
// everything past the cut, so on a clip we strip that dangling trailing style.
// It only ever removes zero-width bytes, so the visible slice is unchanged.
var trailingEscapes = regexp.MustCompile(`(?:\x1b\[[0-9;:?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-Z\\-_])+$`)

// VisibleWidth returns the display width of s in terminal cells, treating ANSI
// escape sequences as zero-width. Results are identical to ansi.StringWidth, but
// it fast-paths what nearly every row is made of (ASCII, SGR colour codes and
// the one-cell symbols in isOneCell) instead of running the grapheme-cluster
// walk unconditionally, which dominates the TUI render loop. Any other rune or
// a non-CSI escape (OSC, hyperlinks) defers to the accurate path.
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

// isOneCell reports whether the non-ASCII rune r always takes exactly one cell
// and never joins its neighbours into a cluster: accented Latin, and the
// punctuation, arrows, box drawing, blocks and marks the TUI draws with. It
// may say false for a narrow rune, which only costs speed.
func isOneCell(r rune) bool {
	switch {
	case r < 0x300:
		return r >= 0xa1 && r != 0xad // soft hyphen
	case r < 0x2500:
		return r >= 0x2010 && r <= 0x2027 || r >= 0x2190 && r <= 0x21ff
	}
	return r <= 0x25fc || r == '✓' || r == '✗' || r == '★'
}

// skipCSI advances past the CSI escape sequence starting at s[i] (which must
// be ESC), returning the index just past its final byte. ok is false when
// s[i] doesn't start a CSI sequence, in which case the caller falls back to
// the accurate ansi.StringWidth path.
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

// SanitizeControls strips terminal control sequences from captured process
// output so a malicious log line can't drive the operator's terminal. It keeps
// SGR colour sequences (\x1b[ … m) and tabs so coloured output still renders,
// and drops everything else: OSC strings (window-title changes, OSC-8
// hyperlinks, OSC-52 clipboard writes), DCS/PM/APC/SOS strings, non-SGR CSI
// (cursor moves, screen erase), and stray C0/DEL control bytes. This mirrors the
// web UI, where ansi-to-html renders only SGR and HTML-escapes everything else.
//
// Applied once at ingestion (before a line is stored), so every downstream
// render path — pane, live overlay, frame-history modal — is safe and pays no
// per-frame cost.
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

// isStrayControl reports whether r is a control byte SanitizeControls would act
// on: ESC, or any C0/DEL except tab. Used only as a fast-path skip test.
func isStrayControl(r rune) bool {
	return r == 0x1b || r == 0x7f || (r < 0x20 && r != '\t')
}

// copyOrDropEscape handles the escape sequence starting at s[i] (which is ESC):
// it copies a bare SGR CSI sequence through to b and drops every other escape
// form. Returns the index just past the consumed sequence.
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

// skipStringSequence returns the index just past a control-string terminator
// (BEL or ST = ESC '\'), scanning from j. Runs to end if unterminated.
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

// FillBg returns n spaces painted with bg, byte-for-byte identical to
// lipgloss.NewStyle().Background(bg).Render(spaces) but without re-deriving the
// SGR sequence and re-walking the string for width on every call — the single
// biggest cost in the scroll render path.
func FillBg(n int, bg color.Color) string {
	if n <= 0 {
		return ""
	}
	return bgSGR(bg) + strings.Repeat(" ", n) + "\x1b[m"
}

// Opening SGR sequences for the backgrounds nearly every padded row uses,
// derived once at init instead of on every call in the render path.
var (
	sgrBg       = ansi.NewStyle().BackgroundColor(ColorBg).String()
	sgrBgLight  = ansi.NewStyle().BackgroundColor(ColorBgLight).String()
	sgrBgRaised = ansi.NewStyle().BackgroundColor(ColorBgRaised).String()
)

// bgSGR returns the opening SGR sequence that paints bg as the background.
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

// TruncateToWidth truncates s to at most w visible columns, appending an
// ellipsis ("…") when it had to cut. ANSI escape sequences and wide runes are
// measured by display width, so a styled value that already fits is returned
// unchanged. Returns "" for w <= 0.
func TruncateToWidth(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if VisibleWidth(s) <= w {
		return s
	}
	return ansi.Truncate(s, w, "…")
}

// BaseSGR returns the opening SGR sequence for a foreground/background pair
// (optionally italic) — the pane's own colour state, used to re-assert it after
// an embedded reset (see ReassertResets).
func BaseSGR(fg, bg color.Color, italic bool) string {
	s := ansi.NewStyle().BackgroundColor(bg).ForegroundColor(fg)
	if italic {
		s = s.Italic(true)
	}
	return s.String()
}

// ReassertResets rewrites embedded SGR resets so a mid-line reset re-inherits
// base (the pane's own colours) instead of falling back to the terminal
// default. Captured process output routinely contains a mid-line "\x1b[0m",
// which otherwise clears the pane background/foreground for the rest of the row.
//
// ponytail: only bare \x1b[0m / \x1b[m are handled; combined resets like
// \x1b[0;32m aren't split — split those too if a job emits them.
func ReassertResets(text, base string) string {
	if base == "" || !strings.Contains(text, "\x1b[") {
		return text
	}
	text = strings.ReplaceAll(text, "\x1b[0m", "\x1b[0m"+base)
	return strings.ReplaceAll(text, "\x1b[m", "\x1b[m"+base)
}

// SliceLineColumns returns a substring of s starting at column offset `start`
// spanning at most `cols` visible columns. Tabs are expanded to 4 spaces.
// The second return value reports whether content extends beyond the visible window.
//
// The function is ANSI-aware: escape sequences are treated as zero-width and
// any colour-setting sequences that appear before the visible window are
// included in the result so that the visible slice renders with the correct
// inherited colour state.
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

// OverlayAt draws box on top of base with its top-left corner at column x,
// row y, keeping the base content visible to the left and right of the box.
// Box lines that fall outside base are dropped; x and y are clamped to 0.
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
