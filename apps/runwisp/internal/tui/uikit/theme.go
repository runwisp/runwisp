// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package uikit holds the styles, colours, message types and helpers shared by
// every TUI view. It must not import a view package, which would be a cycle.
package uikit

import (
	"fmt"
	"image/color"
	"slices"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// Themes are the names SetTheme takes, the default first.
var Themes = []string{"runwisp-dark", "runwisp-light", "solarized-dark", "solarized-light", "high-contrast-dark", "high-contrast-light"}

// activeTheme indexes Themes. Only the TUI's update loop writes it once it runs.
var activeTheme int

// SetTheme picks the colours the TUI paints with.
func SetTheme(name string) error {
	i := slices.Index(Themes, name)
	if i < 0 {
		return fmt.Errorf("unknown theme %q (use %s)", name, strings.Join(Themes, ", "))
	}
	activeTheme = i
	cacheBgSGR()
	return nil
}

// themedColor looks its value up when painted, so the styles below, built at init,
// follow the theme too.
type themedColor []color.Color

func (c *themedColor) RGBA() (r, g, b, a uint32) { return (*c)[activeTheme].RGBA() }

func themed(hexes ...string) color.Color {
	c := make(themedColor, len(hexes))
	for i, hex := range hexes {
		c[i] = lipgloss.Color(hex)
	}
	return &c
}

// ThemeSample is a swatch of theme i in its own colours, whatever theme is active.
func ThemeSample(i int) string {
	at := func(c color.Color) color.Color { return (*c.(*themedColor))[i] }
	bg := at(ColorBg)
	return OnBg(bg, at(ColorText)).Render("  Text ") +
		OnBg(bg, at(ColorPrimary)).Render("● ") +
		OnBg(bg, at(ColorSuccess)).Render("✓ ") +
		OnBg(bg, at(ColorWarning)).Render("‖ ") +
		OnBg(bg, at(ColorError)).Render("✗  ")
}

// Every colour RunWisp paints in a terminal, TUI or CLI, is declared here, one
// column per theme in the order of Themes. A package that can't import uikit takes
// its colours as a parameter.
//
// The first two columns are the web UI's dark and light themes
// (packages/ui/src/lib/theme-tokens.css), whose tokens the comments name. Accents too
// faint for terminal text are shifted: RunWisp light's teal and amber take the web's
// hover step, and most Solarized ones on the light background are darker.
var (
	ColorPrimary      = themed("#2fd4dd", "#0e7c86", "#2aa198", "#1b7b74", "#4de8f4", "#00505b") // --rw-primary
	ColorPrimaryHover = themed("#5fe3ea", "#0a6068", "#4cbab2", "#14615b", "#9cf4fa", "#003d45") // --rw-primary-hover
	ColorPrimaryDim   = themed("#0e7c86", "#15a0a8", "#2aa198", "#2aa198", "#4de8f4", "#00505b") // logo gradient end, the chart's successful runs
	ColorCursorRow    = themed("#0e7c86", "#bce0e2", "#0f5a66", "#b9dcd2", "#00566b", "#a5e3ee") // the selected row of a run list, under ColorTextBright
	ColorSecondary    = themed("#15a0a8", "#0e7c86", "#268bd2", "#1f6fa8", "#8cc8ff", "#003f9e") // logo gradient start
	ColorBg           = themed("#0c1719", "#f3f6f6", "#002b36", "#fdf6e3", "#000000", "#ffffff") // --rw-surface
	ColorBgLight      = themed("#16292b", "#e0e7e7", "#073642", "#eee8d5", "#1c1c1c", "#ebebeb") // brand ink
	// ColorBgRaised is one step above ColorBg: the sidebar, a hovered row, the info
	// view's chart well.
	ColorBgRaised      = themed("#122226", "#ffffff", "#04313c", "#f6efdc", "#121212", "#f4f4f4") // --rw-surface-raised
	ColorSidebarActive = themed("#123438", "#dcf1f2", "#0b4550", "#dbe6d6", "#003846", "#cdeff5") // --rw-primary-soft over ColorBgRaised
	ColorSidebarHover  = themed("#132c30", "#eef8f8", "#083b46", "#e9ebd9", "#2a2a2a", "#dedede") // half of ColorSidebarActive's tint
	ColorText          = themed("#c3cfda", "#14262a", "#93a1a1", "#475b62", "#ffffff", "#000000") // --rw-con-text
	ColorTextMuted     = themed("#6c7d8c", "#5a6d70", "#72888f", "#657b83", "#d0d0d0", "#2b2b2b") // --rw-con-dim
	ColorTextBright    = themed("#e8eff4", "#14262a", "#eee8d5", "#073642", "#ffffff", "#000000") // --rw-on-surface
	ColorSuccess       = themed("#3fc26b", "#1e8a4a", "#859900", "#5f6e00", "#5cf28a", "#00541c") // --rw-success
	ColorError         = themed("#f15a4d", "#d6453d", "#e8605c", "#c22a27", "#ff9a94", "#9e0000") // --rw-danger
	ColorWarning       = themed("#e0a52e", "#a36414", "#b58900", "#8a6800", "#ffd23f", "#6b4500") // --rw-warning
	ColorRunning       = themed("#2fd4dd", "#0e7c86", "#2aa198", "#1b7b74", "#4de8f4", "#00505b") // --rw-info
	ColorPending       = themed("#be7ace", "#854494", "#8a8fd8", "#5a5fb0", "#e6b0ff", "#6a0f8c") // --rw-ansi-magenta
	ColorTextDim       = themed("#94a6b1", "#4a5c5f", "#839496", "#586e75", "#e6e6e6", "#1a1a1a") // between ColorText and ColorTextMuted

	ColorButtonRaised      = themed("#2a3a45", "#c8d2d2", "#1a4c59", "#d9d2bd", "#5c5c5c", "#949494") // --rw-outline-hover
	ColorButtonRaisedHover = themed("#3a4f5c", "#b4c0c0", "#2c6170", "#c5bea9", "#747474", "#808080") // one step on

	ColorErrorHover   = themed("#ff7568", "#b8352b", "#f07b77", "#a31f1c", "#ffc4c0", "#700000") // --rw-danger-hover
	ColorWarningHover = themed("#ecb845", "#82500f", "#cf9f13", "#6f5400", "#ffe489", "#4a3000") // --rw-warning-hover
	// ColorFindMatch is the web console's --rw-term-warn at 40% over its background.
	ColorFindMatch = themed("#624e23", "#ebd6a6", "#5a4a00", "#f3dd8e", "#6b5000", "#ffe14d")

	// Terminal shades, for the CLI only. It prints on the terminal's own background,
	// light or dark, whatever the theme, where the bright accents wash out on white.
	// These mid-tones reach 3:1 on both.
	ColorTermAccent  = lipgloss.Color("#15a0a8") // logo gradient start
	ColorTermMuted   = lipgloss.Color("#6c7d8c") // --rw-con-dim
	ColorTermSuccess = lipgloss.Color("#1e8a4a") // --rw-success (light)
	ColorTermWarning = lipgloss.Color("#c4781a") // --rw-warning (light)
	ColorTermDanger  = lipgloss.Color("#d6453d") // --rw-danger (light)
)

var (
	SidebarBrandStyle = OnBg(ColorBgRaised, ColorPrimary).Bold(true)
	SidebarMarkStyle  = OnBg(ColorBgRaised, ColorSecondary).Bold(true)

	SidebarVersionStyle = OnBg(ColorBgRaised, ColorTextMuted)

	SidebarFingerprintStyle = OnBg(ColorBgRaised, ColorTextMuted).Italic(true)

	// Sidebar item styles, one per visual state.

	// Dimmer than focused but brighter than the group headers, so the hierarchy
	// holds when focus moves to the main panel.
	SidebarItemNoneStyle = OnBg(ColorBgRaised, ColorTextDim)

	SidebarItemFocusedStyle = OnBg(ColorBgRaised, ColorText)

	SidebarItemSelectedStyle = OnBg(ColorSidebarActive, ColorTextBright).Bold(true)

	SidebarItemFocusedSelectedStyle = OnBg(ColorSidebarActive, ColorPrimary).Bold(true)

	SidebarItemFocusedCursorStyle = OnBg(ColorSidebarActive, ColorTextBright)

	SidebarItemFocusedCursorSelectedStyle = OnBg(ColorSidebarActive, ColorTextBright).Bold(true)

	SidebarItemHoveredStyle = OnBg(ColorSidebarHover, ColorTextBright)

	SidebarGroupHeaderStyle = OnBg(ColorBgRaised, ColorTextMuted).Bold(true)
)

var (
	TableHeaderStyle = OnBg(ColorBgLight, ColorTextMuted).Bold(true)

	TableFooterStyle = OnBg(ColorBgLight, ColorTextMuted)
)

func StatusColor(status string) color.Color {
	switch status {
	case string(model.PhaseRunning):
		return ColorRunning
	case string(model.ReasonSuccess):
		return ColorSuccess
	case string(model.PhasePending):
		return ColorPending
	case string(model.ReasonFailed), string(model.ReasonCrashed), string(model.ReasonTimeout),
		string(model.ReasonStartFailed), string(model.ReasonLogOverflow), string(model.ReasonUnhealthy),
		string(model.ReasonContainerDown), string(model.ReasonAgentFailed), string(model.ReasonOutOfMemory):
		return ColorError
	case string(model.ReasonStopped), string(model.ReasonMissed), string(model.ReasonNeedsInput):
		return ColorWarning
	default:
		return ColorTextMuted
	}
}

// StatusLabel shortens the long end reasons, so the run table's badge stays
// narrow. Colours still key off the raw status.
func StatusLabel(status string) string {
	switch status {
	case string(model.ReasonSuccess):
		return "succeeded"
	case string(model.ReasonLogOverflow):
		return "log full"
	case string(model.ReasonOutOfMemory):
		return "no memory"
	case string(model.ReasonStartFailed):
		return "start fail"
	case string(model.ReasonQueueFull):
		return "queue full"
	case string(model.ReasonDSTSkipped):
		return "dst skip"
	case string(model.ReasonDaemonStopped):
		return "shutdown"
	case string(model.ReasonAgentFailed):
		return "agent fail"
	case string(model.ReasonNeedsInput):
		return "needs input"
	default:
		return status
	}
}

// TaskMark is the one-cell status mark at the right edge of a sidebar row. The
// zero value means no mark.
type TaskMark struct {
	Glyph   string
	Color   color.Color
	Meaning string
}

// In precedence order, matching the web UI overview: a running task that last
// failed shows as running.
var (
	MarkWaiting = TaskMark{Glyph: "?", Color: ColorWarning, Meaning: "agent asks for your approval"}
	MarkRunning = TaskMark{Glyph: "●", Color: ColorRunning, Meaning: "task is running"}
	MarkFailed  = TaskMark{Glyph: "✗", Color: ColorError, Meaning: "last run failed"}
	MarkStopped = TaskMark{Glyph: "■", Color: ColorTextMuted, Meaning: "service is stopped"}
	MarkPaused  = TaskMark{Glyph: "‖", Color: ColorWarning, Meaning: "schedule is paused"}

	TaskMarks = []TaskMark{MarkWaiting, MarkRunning, MarkFailed, MarkStopped, MarkPaused}
)

func StatusStyle(status string) lipgloss.Style {
	return lipgloss.NewStyle().
		PaddingLeft(1).
		PaddingRight(1).
		Bold(true).
		Background(StatusColor(status)).
		Foreground(ColorBg)
}

var HelpBarStyle = lipgloss.NewStyle().
	Background(ColorBgLight).
	Foreground(ColorTextMuted).
	PaddingLeft(1).
	PaddingRight(1)

func buttonStyle(bg, fg color.Color) lipgloss.Style {
	return lipgloss.NewStyle().Background(bg).Foreground(fg).Bold(true).Padding(0, 1)
}

var (
	BtnRunNowStyle = buttonStyle(ColorPrimary, ColorBg)
	BtnStopStyle   = buttonStyle(ColorError, ColorBg)
	BtnRetryStyle  = buttonStyle(ColorWarning, ColorBg)
	BtnBackStyle   = buttonStyle(ColorButtonRaised, ColorTextMuted)

	BtnRunNowHoverStyle = buttonStyle(ColorPrimaryHover, ColorBg)
	BtnStopHoverStyle   = buttonStyle(ColorErrorHover, ColorBg)
	BtnRetryHoverStyle  = buttonStyle(ColorWarningHover, ColorBg)
	BtnBackHoverStyle   = buttonStyle(ColorButtonRaisedHover, ColorTextBright)
)

var (
	InfoLabelStyle           = OnBg(ColorBg, ColorTextMuted).Style().Width(16)
	InfoValueStyle           = OnBg(ColorBg, ColorText).Style()
	InfoCapsAvailableStyle   = OnBg(ColorBg, ColorSuccess).Bold(true).Style()
	InfoCapsUnavailableStyle = OnBg(ColorBg, ColorTextMuted).Style()
	InfoSectionStyle         = OnBg(ColorBg, ColorTextBright).Bold(true).Style().PaddingLeft(2)
	InfoStatValueStyle       = OnBg(ColorBg, ColorTextBright).Bold(true).Style()
	InfoStatLabelStyle       = OnBg(ColorBg, ColorTextMuted).Style()
	InfoDividerStyle         = OnBg(ColorBg, ColorButtonRaised).Style()
)
