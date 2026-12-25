// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package settings renders the TUI's Settings page: how the TUI looks and behaves
// for the person using it. Tasks and the daemon are configured in runwisp.toml.
package settings

import (
	"cmp"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

// Values are the saved choices. The zero value is every default.
type Values struct {
	Theme string `toml:"theme"`
	// LocalTime shows times in this computer's zone instead of the daemon's.
	LocalTime bool `toml:"local_time"`
	// TerminalMouse leaves the mouse to the terminal, which can then select text.
	TerminalMouse bool `toml:"terminal_mouse"`
	Beep          bool `toml:"beep"`
}

type option struct {
	label  string
	detail string // already styled for a theme's sample, else plain
	on     bool
	pick   func(*Values)
}

type group struct {
	title   string
	options []option
}

func groups(v Values, daemonZone *time.Location, now time.Time) []group {
	theme := group{title: "Theme"}
	for i, name := range uikit.Themes {
		label := strings.ReplaceAll(name, "-", " ")
		theme.options = append(theme.options, option{
			label:  strings.Replace(strings.ToUpper(label[:1])+label[1:], "Runwisp", "RunWisp", 1),
			detail: uikit.ThemeSample(i),
			on:     name == cmp.Or(v.Theme, uikit.Themes[0]),
			pick:   func(v *Values) { v.Theme = name },
		})
	}
	const clock = "15:04 MST"
	return []group{
		theme,
		{"Time zone", []option{
			{"Daemon", "now " + now.In(daemonZone).Format(clock), !v.LocalTime, func(v *Values) { v.LocalTime = false }},
			{"This computer", "now " + now.Local().Format(clock), v.LocalTime, func(v *Values) { v.LocalTime = true }},
		}},
		{"Mouse", []option{
			{"RunWisp", "click, scroll and hover", !v.TerminalMouse, func(v *Values) { v.TerminalMouse = false }},
			{"Terminal", "select and copy text as usual", v.TerminalMouse, func(v *Values) { v.TerminalMouse = true }},
		}},
		{"New failure in Notifications", []option{
			{"Stay quiet", "", !v.Beep, func(v *Values) { v.Beep = false }},
			{"Beep", "with your terminal's bell", v.Beep, func(v *Values) { v.Beep = true }},
		}},
	}
}

// View is the Settings page. Every choice is on screen as a radio list.
type View struct {
	Values Values

	width, height  int
	cursor, scroll int
	hovered        int // option index, -1 for none
	// rows is each option's line in the scrolled content, from the last render.
	rows []int
}

func New(v Values) *View { return &View{Values: v, hovered: -1} }

func (v *View) SetSize(w, h int) { v.width, v.height = w, h }

// Update reports whether a choice changed.
func (v *View) Update(msg tea.KeyPressMsg) bool {
	switch msg.String() {
	case "up", "k":
		v.move(-1)
	case "down", "j":
		v.move(1)
	case "home", "g", "pgup":
		v.move(-len(v.rows))
	case "end", "G", "pgdown":
		v.move(len(v.rows))
	case "enter", "space":
		return v.pick(v.cursor)
	}
	return false
}

func (v *View) move(n int) {
	if len(v.rows) == 0 {
		return
	}
	v.cursor = min(max(v.cursor+n, 0), len(v.rows)-1)
	row, h := v.rows[v.cursor], v.bodyHeight()
	switch {
	case v.cursor == 0:
		v.scroll = 0 // with the first heading
	case row < v.scroll:
		v.scroll = row
	case row >= v.scroll+h:
		v.scroll = row - h + 1
	}
}

func (v *View) ScrollBy(n int) { v.scroll += n } // View clamps it

func (v *View) SetHover(y int) { v.hovered = v.optionAt(y) }

// Click picks the option on page line y, and reports whether a choice changed.
func (v *View) Click(y int) bool {
	i := v.optionAt(y)
	if i < 0 {
		return false
	}
	v.cursor = i
	return v.pick(i)
}

func (v *View) optionAt(y int) int {
	if y < uikit.TitleBandHeight || y >= v.height {
		return -1
	}
	return slices.Index(v.rows, y-uikit.TitleBandHeight+v.scroll)
}

func (v *View) pick(i int) bool {
	before := v.Values
	for _, g := range groups(v.Values, time.UTC, time.Time{}) {
		if i < len(g.options) {
			g.options[i].pick(&v.Values)
			break
		}
		i -= len(g.options)
	}
	return v.Values != before
}

func (v *View) bodyHeight() int { return max(v.height-uikit.TitleBandHeight, 1) }

func (v *View) View(daemonZone *time.Location, focused bool) string {
	blank := uikit.PadLine("", v.width, uikit.ColorBg)
	var lines []string
	v.rows = v.rows[:0]
	for _, g := range groups(v.Values, daemonZone, time.Now()) {
		lines = append(lines, blank, uikit.PadLine(uikit.InfoSectionStyle.Render(g.title), v.width, uikit.ColorBg))
		for _, o := range g.options {
			i := len(v.rows)
			v.rows = append(v.rows, len(lines))
			lines = append(lines, renderOption(o, v.width, focused && i == v.cursor, i == v.hovered))
		}
	}
	h := v.bodyHeight()
	v.scroll = min(max(v.scroll, 0), max(len(lines)-h, 0))
	lines = lines[v.scroll:min(v.scroll+h, len(lines))]
	for len(lines) < h {
		lines = append(lines, blank)
	}
	return uikit.TitleBand(v.width, "Settings", "for you, on this computer") + "\n" + strings.Join(lines, "\n")
}

const labelWidth = 24

func renderOption(o option, width int, cursor, hovered bool) string {
	bg, fg, detail := uikit.ColorBg, uikit.ColorText, uikit.ColorTextMuted
	switch {
	case cursor:
		bg, fg, detail = uikit.ColorCursorRow, uikit.ColorTextBright, uikit.ColorTextBright
	case hovered:
		bg = uikit.ColorBgRaised
	}
	mark, markColor := "○ ", detail
	if o.on {
		mark = "● "
		if !cursor {
			markColor = uikit.ColorPrimary
		}
	}
	line := uikit.OnBg(bg, markColor).Render("    "+mark) +
		uikit.PadLine(uikit.OnBg(bg, fg).Bold(o.on).Render(o.label), labelWidth, bg) +
		uikit.OnBg(bg, detail).Render(o.detail)
	return uikit.PadLine(ansi.Truncate(line, width, ""), width, bg)
}
