// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package uikit

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// TestVisibleWidth_MatchesAnsi asserts the fast path returns exactly what the
// grapheme-accurate reference does across plain, styled, wide and mixed input.
func TestVisibleWidth_MatchesAnsi(t *testing.T) {
	cases := []string{
		"",
		"backup-postgres",
		"1.2s",
		"\x1b[38;2;1;2;3mcolored\x1b[m",
		lipgloss.NewStyle().Background(ColorPrimaryDim).Foreground(ColorTextBright).Render("  running  "),
		"tab\tafter",
		"✓\ufe0f ok · ✗",    // variation selector after a fast rune
		"e\u0301 │ café",    // combining accent
		"bad \xe2\x94 utf8", // cut-off rune
		"日本語 │",
		"ellipsis…",    // wide-ish rune fallback
		"│ scrollbar",  // box-drawing → fallback
		"emoji 🚀 tail", // multibyte → fallback
		"\x1b[1;38;5;42mx\x1b[0my",
		strings.Repeat("a", 40),
	}
	for _, s := range cases {
		if got, want := VisibleWidth(s), ansi.StringWidth(s); got != want {
			t.Errorf("VisibleWidth(%q) = %d, want %d", s, got, want)
		}
	}
}

// TestIsOneCell_MatchesAnsi checks every rune the fast path claims, alone and
// joined to itself, so a wide or combining rune can't slip into its ranges.
func TestIsOneCell_MatchesAnsi(t *testing.T) {
	for r := rune(0x80); r <= 0x2fff; r++ {
		if !isOneCell(r) {
			continue
		}
		if got := ansi.StringWidth(string(r)); got != 1 {
			t.Errorf("isOneCell(%U) but it is %d cells wide", r, got)
		}
		if got := ansi.StringWidth(string([]rune{r, r, 'a'})); got != 3 {
			t.Errorf("isOneCell(%U) but it joins its neighbours: %d cells for 3", r, got)
		}
	}
}

// TestFillBg_MatchesLipgloss asserts the cached-SGR fill is byte-identical to the
// lipgloss render it replaces, so the change is purely a speedup.
func TestFillBg_MatchesLipgloss(t *testing.T) {
	for _, n := range []int{0, 1, 5, 20} {
		got := FillBg(n, ColorBg)
		want := ""
		if n > 0 {
			want = lipgloss.NewStyle().Background(ColorBg).Render(strings.Repeat(" ", n))
		}
		if got != want {
			t.Errorf("FillBg(%d) = %q, want %q", n, got, want)
		}
	}
}

// TestInk_MatchesLipgloss asserts an ink writes the bytes of the lipgloss style
// it stands for.
func TestInk_MatchesLipgloss(t *testing.T) {
	inks := []Ink{
		OnBg(ColorBg, ColorText),
		OnBg(ColorBgLight, ColorPrimary).Bold(true),
		OnBg(ColorBg, ColorTextMuted).Italic(true),
		OnBg(ColorBg, ColorText).Foreground(ColorError).Bold(true).Italic(true),
		OnBg(ColorBg, nil),
	}
	for _, k := range inks {
		for _, s := range []string{"", " ", "ok · ✓", "a\tb", "two\nlines wide", "\x1b[31mred\x1b[0m"} {
			if got, want := k.Render(s), k.Style().Render(s); got != want {
				t.Errorf("Render(%q) = %q, want %q", s, got, want)
			}
		}
	}
}
