// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package uikit holds the styles, colours, message types and helpers shared by
// every TUI view. It must not import a view package, which would be a cycle.
package uikit

import (
	"image/color"

	"charm.land/lipgloss/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// The web UI's dark theme (packages/ui/src/lib/theme-tokens.css, `:root.dark`)
// ported to the terminal. Every colour RunWisp paints in a terminal, TUI or CLI,
// is declared here. A package that can't import uikit takes its colours as a
// parameter.
var (
	ColorPrimary      = lipgloss.Color("#2fd4dd") // --rw-primary
	ColorPrimaryHover = lipgloss.Color("#5fe3ea") // --rw-primary-hover
	ColorPrimaryDim   = lipgloss.Color("#0e7c86") // logo gradient end
	ColorSecondary    = lipgloss.Color("#15a0a8") // logo gradient start
	ColorBg           = lipgloss.Color("#0c1719") // --rw-surface
	ColorBgLight      = lipgloss.Color("#16292b") // brand ink
	// ColorBgRaised is one step above ColorBg: the sidebar, a hovered row, the info
	// view's chart well.
	ColorBgRaised      = lipgloss.Color("#122226") // --rw-surface-raised
	ColorSidebarActive = lipgloss.Color("#123438") // --rw-primary-soft over ColorBgRaised
	ColorSidebarHover  = lipgloss.Color("#132c30") // half of ColorSidebarActive's tint
	ColorText          = lipgloss.Color("#c3cfda") // --rw-con-text
	ColorTextMuted     = lipgloss.Color("#6c7d8c") // --rw-con-dim
	ColorTextBright    = lipgloss.Color("#e8eff4") // --rw-on-surface
	ColorSuccess       = lipgloss.Color("#3fc26b") // --rw-success
	ColorError         = lipgloss.Color("#f15a4d") // --rw-danger
	ColorWarning       = lipgloss.Color("#e0a52e") // --rw-warning
	ColorRunning       = lipgloss.Color("#2fd4dd") // --rw-info
	ColorPending       = lipgloss.Color("#be7ace") // --rw-ansi-magenta
	ColorTextDim       = lipgloss.Color("#94a6b1") // --rw-on-surface-muted

	ColorButtonRaised      = lipgloss.Color("#2a3a45") // --rw-outline-hover
	ColorButtonRaisedHover = lipgloss.Color("#3a4f5c") // one step lighter

	ColorErrorHover   = lipgloss.Color("#ff7568") // --rw-danger-hover
	ColorWarningHover = lipgloss.Color("#ecb845") // --rw-warning-hover
	// ColorFindMatch is the web console's --rw-term-warn at 40% over its background.
	ColorFindMatch = lipgloss.Color("#624e23")

	// Terminal shades, for the CLI only. It prints on the terminal's own background,
	// light or dark, where the bright accents wash out on white. These mid-tones
	// reach 3:1 on both.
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
		string(model.ReasonContainerDown), string(model.ReasonAgentFailed):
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
