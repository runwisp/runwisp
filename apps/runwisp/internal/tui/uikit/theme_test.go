// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package uikit

import (
	"errors"
	"image/color"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNoColorsOutsidePalette keeps theme.go the single source of truth for
// every colour RunWisp paints: a lipgloss.Color literal anywhere else in the
// daemon's Go source fails it. Reference a palette entry instead, or add one.
func TestNoColorsOutsidePalette(t *testing.T) {
	root, err := filepath.Abs("../../..") // apps/runwisp
	require.NoError(t, err)
	colorLit := regexp.MustCompile(`\.Color\("`)
	var offenders []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") ||
			strings.HasSuffix(path, "_test.go") || strings.HasSuffix(path, "/internal/tui/uikit/theme.go") {
			return err
		}
		src, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil // a parallel package's temp dir vanished mid-walk
		}
		if err != nil {
			return err
		}
		if colorLit.Match(src) {
			offenders = append(offenders, strings.TrimPrefix(path, root+"/"))
		}
		return nil
	})
	require.NoError(t, err)
	assert.Empty(t, offenders, "declare colours in internal/tui/uikit/theme.go only")
}

// contrast is the WCAG ratio of two colours.
func contrast(a, b color.Color) float64 {
	lum := func(c color.Color) float64 {
		linear := func(v uint32) float64 {
			s := float64(v) / 0xffff
			if s <= 0.04045 {
				return s / 12.92
			}
			return math.Pow((s+0.055)/1.055, 2.4)
		}
		r, g, b, _ := c.RGBA()
		return 0.2126*linear(r) + 0.7152*linear(g) + 0.0722*linear(b)
	}
	la, lb := lum(a), lum(b)
	return (max(la, lb) + 0.05) / (min(la, lb) + 0.05)
}

func TestThemes_AreReadable(t *testing.T) {
	t.Cleanup(func() { require.NoError(t, SetTheme(Themes[0])) })
	accents := map[string]color.Color{
		"primary": ColorPrimary, "secondary": ColorSecondary, "success": ColorSuccess, "error": ColorError,
		"warning": ColorWarning, "running": ColorRunning, "pending": ColorPending, "muted": ColorTextMuted,
		"dim": ColorTextDim, "text": ColorText, "bright": ColorTextBright,
	}
	surfaces := map[string]color.Color{"bg": ColorBg, "light": ColorBgLight, "raised": ColorBgRaised}
	marked := map[string]color.Color{
		"active": ColorSidebarActive, "hover": ColorSidebarHover, "cursor": ColorCursorRow, "find": ColorFindMatch,
		"button": ColorButtonRaised, "button hover": ColorButtonRaisedHover,
	}
	for _, theme := range Themes {
		require.NoError(t, SetTheme(theme))
		// WCAG AAA for high contrast, 3:1 elsewhere: the default theme's own floor.
		accentMin, markedMin := 3.0, 4.0
		if strings.HasPrefix(theme, "high-contrast") {
			accentMin, markedMin = 7, 4.5
		}
		for name, c := range accents {
			for on, bg := range surfaces {
				assert.GreaterOrEqual(t, contrast(c, bg), accentMin, "%s: %s on %s", theme, name, on)
			}
		}
		for on, bg := range marked {
			assert.GreaterOrEqual(t, contrast(ColorTextBright, bg), markedMin, "%s: bright on %s", theme, on)
		}
	}
}

func TestSetTheme_RepaintsStylesBuiltAtInit(t *testing.T) {
	t.Cleanup(func() { require.NoError(t, SetTheme(Themes[0])) })
	ink, pad := SidebarBrandStyle.Render("x"), FillBg(1, ColorBg)
	require.NoError(t, SetTheme("solarized-light"))
	assert.NotEqual(t, ink, SidebarBrandStyle.Render("x"))
	assert.NotEqual(t, pad, FillBg(1, ColorBg), "the cached background follows too")

	assert.ErrorContains(t, SetTheme("solarised"), "solarized-dark")
}
