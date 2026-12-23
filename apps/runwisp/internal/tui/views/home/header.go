// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package home renders the sidebar and the headers of the Home and task pages.
package home

import (
	"cmp"
	"fmt"
	"image/color"
	"slices"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/keys"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

type Field int

const (
	FieldOpenWebUI Field = iota + 1
	FieldWebUI
	FieldPassword
)

// PasswordMaskWidth matches the length of datadir.GeneratePassword's output.
const PasswordMaskWidth = 22

const title = "Dashboard"

const RepoURL = "https://github.com/runwisp/runwisp"

const StarButtonY = 1

type Star int

const (
	StarBrowser Star = iota
	// StarViaGH: gh is authenticated and the repo isn't starred yet.
	StarViaGH
	StarStarred
	StarHidden
)

func starButtonLabel(star Star) string {
	if star == StarStarred {
		return "★ Starred"
	}
	return "★ Star"
}

// starButtonSpan returns the panel columns [from, to). ok is false when the button
// is hidden or doesn't fit beside the title.
func starButtonSpan(w int, star Star) (from, to int, ok bool) {
	to = w - 1
	from = to - lipgloss.Width(uikit.BtnBackStyle.Render(starButtonLabel(star)))
	return from, to, star != StarHidden && from >= 2+lipgloss.Width(title)+2
}

func StarButtonFits(w int, star Star) bool {
	_, _, ok := starButtonSpan(w, star)
	return ok
}

func StarButtonAt(x, w int, star Star) bool {
	from, to, ok := starButtonSpan(w, star)
	return ok && x >= from && x < to
}

func renderStarButton(star Star, highlighted bool) string {
	style := uikit.BtnBackStyle
	if highlighted {
		style = uikit.BtnBackHoverStyle
	}
	if star != StarStarred {
		return style.Render(starButtonLabel(star))
	}
	return style.PaddingRight(0).Foreground(uikit.ColorWarning).Render("★") +
		style.PaddingLeft(0).Render(" Starred")
}

const NoticesY = 2

func noticesIndent() string {
	return uikit.OnBg(uikit.ColorBgLight, uikit.ColorTextMuted).Render("  ")
}

func noticeSep() string {
	return uikit.OnBg(uikit.ColorBgLight, uikit.ColorTextMuted).Render("  \u00b7  ")
}

// notices also returns the index of the config-warnings chip, -1 without warnings.
func notices(info uikit.StartupInfo) (parts []string, warnIdx int) {
	muted := uikit.OnBg(uikit.ColorBgLight, uikit.ColorTextMuted)
	warn := uikit.OnBg(uikit.ColorBgLight, uikit.ColorWarning)
	if info.StationEnabled {
		parts = append(parts, muted.Render("Station connected"))
	}
	if info.ConfigStale {
		parts = append(parts, warn.Render("\u26a0 "+staleConfigLabel(info)+" changed \u2014 press R to reload"))
	}
	if n := HeldTaskCount(info.Tasks); n > 0 {
		// Warning colour: these are the operator's own jobs, which RunWisp deliberately
		// isn't firing.
		parts = append(parts, warn.Render(fmt.Sprintf("⏸ %d held by cron: `runwisp takeover`", n)))
	}
	if n := len(info.PausedTasks); n > 0 {
		// Warning colour: a forgotten pause silently stops a job.
		parts = append(parts, warn.Render("⏸ "+textutil.Count(n, "schedule", "schedules")+" paused"))
	}
	warnIdx = -1
	if n := len(info.ConfigWarnings); n > 0 {
		// Warning colour: these name jobs the daemon isn't running, and nothing else in
		// the TUI mentions them.
		warnIdx = len(parts)
		parts = append(parts, warn.Render("\u26a0 "+textutil.Count(n, "config warning", "config warnings")+": press w to view"))
	}
	return parts, warnIdx
}

func WarningsNoticeAt(info uikit.StartupInfo, x int) bool {
	parts, idx := notices(info)
	if idx < 0 {
		return false
	}
	from := lipgloss.Width(noticesIndent())
	for _, p := range parts[:idx] {
		from += lipgloss.Width(p) + lipgloss.Width(noticeSep())
	}
	return x >= from && x < from+lipgloss.Width(parts[idx])
}

func Fields(info uikit.StartupInfo, hasLaunchTicket bool) []Field {
	// The password only gates HTTP logins. Without a port (--no-http) there is nothing
	// to show.
	if info.Port <= 0 {
		return nil
	}
	var fields []Field
	if hasLaunchTicket {
		fields = append(fields, FieldOpenWebUI)
	}
	fields = append(fields, FieldWebUI)
	// With auth disabled the daemon still mints a password, but it gates nothing and
	// must not be shown as a credential.
	if !info.AuthDisabled && info.PasswordEphemeral && info.Password != "" {
		fields = append(fields, FieldPassword)
	}
	return fields
}

// RenderHeader also returns the 0-based line where the field rows begin, for mouse
// hit-testing. homeCursor and homeHover index the focusable fields, -1 for none.
func RenderHeader(info uikit.StartupInfo, hasLaunchTicket bool, w, homeCursor, homeHover int, star Star, starHighlighted bool) (string, int) {
	var b strings.Builder
	fields := Fields(info, hasLaunchTicket)
	lineCount := 0

	uikit.WriteLine(&b, "", w, uikit.ColorBgLight)
	lineCount++

	title := uikit.OnBg(uikit.ColorBgLight, uikit.ColorTextBright).
		Bold(true).
		Render("  " + title)
	muted := uikit.OnBg(uikit.ColorBgLight, uikit.ColorTextMuted)
	if from, _, ok := starButtonSpan(w, star); ok {
		title += muted.Render(strings.Repeat(" ", from-lipgloss.Width(title))) + renderStarButton(star, starHighlighted)
	}
	uikit.WriteLine(&b, title, w, uikit.ColorBgLight)
	lineCount++

	if parts, _ := notices(info); len(parts) > 0 {
		uikit.WriteLine(&b, noticesIndent()+strings.Join(parts, noticeSep()), w, uikit.ColorBgLight)
		lineCount++
	}

	uikit.WriteLine(&b, "", w, uikit.ColorBgLight)
	lineCount++

	// A static row, so the operator sees at a glance that auth is off.
	authOffRow := info.AuthDisabled && info.Port > 0
	if len(fields) == 0 && !authOffRow {
		return b.String(), lineCount
	}

	uikit.WriteLine(&b, "", w, uikit.ColorBg)
	lineCount++

	fieldsStartY := lineCount

	writeFieldRows(&b, fields, info, w, homeCursor, homeHover)

	if authOffRow {
		renderFieldRow(&b, "Password", "disabled (RUNWISP_AUTH=off)", uikit.ColorWarning, w, false, false)
	}

	uikit.WriteLine(&b, "", w, uikit.ColorBg)

	return b.String(), fieldsStartY
}

func writeFieldRows(b *strings.Builder, fields []Field, info uikit.StartupInfo, w, homeCursor, homeHover int) {
	for i, f := range fields {
		selected := i == homeCursor
		hovered := i == homeHover && !selected
		switch f {
		case FieldOpenWebUI:
			renderActionRow(b, "Open Web UI", uikit.ColorSecondary, w, selected, hovered)
		case FieldWebUI:
			renderFieldRow(b, "Web UI", info.WebURL(), uikit.ColorText, w, selected, hovered)
		case FieldPassword:
			masked := strings.Repeat("•", PasswordMaskWidth)
			if selected {
				masked += "  (press Enter to copy)"
			}
			renderFieldRow(b, "Password", masked, uikit.ColorWarning, w, selected, hovered)
		}
	}
}

func rowStyle(selected, hovered bool) (bg color.Color, indicator string) {
	bg = uikit.ColorBg
	if selected {
		bg = uikit.ColorBgLight
	} else if hovered {
		bg = uikit.ColorBgRaised
	}

	indicator = "  "
	if selected {
		indicator = "▸ "
	}
	return bg, indicator
}

func renderFieldRow(b *strings.Builder, label, value string, valueColor color.Color, w int, selected, hovered bool) {
	bg, indicator := rowStyle(selected, hovered)

	l := uikit.OnBg(bg, uikit.ColorTextMuted).
		Render(indicator + label)

	sep := lipgloss.NewStyle().
		Background(bg).
		Render("  ")

	v := uikit.OnBg(bg, valueColor).
		Bold(selected).
		Render(value)

	uikit.WriteLine(b, l+sep+v, w, bg)
}

func renderActionRow(b *strings.Builder, label string, labelColor color.Color, w int, selected, hovered bool) {
	bg, indicator := rowStyle(selected, hovered)

	l := uikit.OnBg(bg, labelColor).
		Bold(true).
		Render(indicator + "⮕  " + label)

	uikit.WriteLine(b, l, w, bg)
}

type TaskButton int

const (
	TaskButtonNone  TaskButton = iota
	TaskButtonRun              // Run Now (task), Restart or Start (service): key r
	TaskButtonStop             // Stop (running service): key s
	TaskButtonPause            // Pause or Resume (cron schedule): key p
)

// TaskHeader is the header of one task. The help bar lists the same buttons
// (Hints), so the two never disagree about what the keys do.
type TaskHeader struct {
	Name     string
	Task     *model.Task
	Paused   bool                 // an operator paused the cron schedule
	Stopped  bool                 // the service is down until started (TaskResponse.ServiceStopped)
	Usage    *model.ResourceUsage // live CPU and memory of running processes
	NextRun  *time.Time           // the scheduler's next fire, nil when none
	Loc      *time.Location
	Hovered  TaskButton
	ReadOnly bool
}

type headerButton struct {
	id    TaskButton
	label string
	key   keys.Binding
	style lipgloss.Style
	hover lipgloss.Style
}

// buttons: Stop needs a running service under manual_trigger control. Pause needs
// a pausable schedule that cron doesn't hold; a paused one can always resume.
func (h TaskHeader) buttons() []headerButton {
	if h.ReadOnly {
		return nil
	}
	t := h.Task
	if t != nil && t.Kind.IsService() {
		if h.Stopped {
			return []headerButton{{TaskButtonRun, "▶ Start (r)", keys.Start, uikit.BtnRunNowStyle, uikit.BtnRunNowHoverStyle}}
		}
		btns := []headerButton{{TaskButtonRun, "↻ Restart (r)", keys.Restart, uikit.BtnRunNowStyle, uikit.BtnRunNowHoverStyle}}
		if t.ManuallyControllable() {
			btns = append(btns, headerButton{TaskButtonStop, "■ Stop (s)", keys.Stop, uikit.BtnStopStyle, uikit.BtnStopHoverStyle})
		}
		return btns
	}
	btns := []headerButton{{TaskButtonRun, "▶ Run Now (r)", keys.RunNow, uikit.BtnRunNowStyle, uikit.BtnRunNowHoverStyle}}
	switch {
	case t == nil || !t.Pausable():
	case h.Paused:
		btns = append(btns, headerButton{TaskButtonPause, "▶ Resume (p)", keys.Resume, uikit.BtnRetryStyle, uikit.BtnRetryHoverStyle})
	case !t.Held():
		btns = append(btns, headerButton{TaskButtonPause, "⏸ Pause (p)", keys.Pause, uikit.BtnBackStyle, uikit.BtnBackHoverStyle})
	}
	return btns
}

func (h TaskHeader) Offers(b TaskButton) bool {
	return slices.ContainsFunc(h.buttons(), func(btn headerButton) bool { return btn.id == b })
}

func (h TaskHeader) Hints() []string {
	btns := h.buttons()
	hints := make([]string, len(btns))
	for i, btn := range btns {
		hints[i] = btn.key.Bar
	}
	return hints
}

// renderButtons also returns each button's panel-column span.
func (h TaskHeader) renderButtons(w int) (string, []buttonSpan) {
	btns := h.buttons()
	gap := lipgloss.NewStyle().Background(uikit.ColorBgLight).Render(" ")
	parts := make([]string, 0, 2*len(btns))
	widths := make([]int, len(btns))
	total := len(btns) - 1
	for i, btn := range btns {
		style := btn.style
		if h.Hovered == btn.id {
			style = btn.hover
		}
		rendered := style.Render(btn.label)
		widths[i] = lipgloss.Width(rendered)
		total += widths[i]
		if i > 0 {
			parts = append(parts, gap)
		}
		parts = append(parts, rendered)
	}
	spans := make([]buttonSpan, len(btns))
	x := w - 1 - total
	for i, btn := range btns {
		spans[i] = buttonSpan{btn.id, x, x + widths[i]}
		x += widths[i] + 1
	}
	return strings.Join(parts, ""), spans
}

type buttonSpan struct {
	id       TaskButton
	from, to int
}

func (h TaskHeader) ButtonAt(x, w int) TaskButton {
	_, spans := h.renderButtons(w)
	for _, s := range spans {
		if x >= s.from && x < s.to {
			return s.id
		}
	}
	return TaskButtonNone
}

// Render also returns the header-relative row holding the buttons.
func (h TaskHeader) Render(w int) (out string, btnY int) {
	var b strings.Builder
	task := h.Task

	uikit.WriteLine(&b, "", w, uikit.ColorBgLight)

	btns, _ := h.renderButtons(w)
	name := uikit.OnBg(uikit.ColorBgLight, uikit.ColorTextBright).
		Bold(true).
		Render(uikit.TruncateToWidth("  "+h.Name, max(w-lipgloss.Width(btns)-3, 4)))
	gap := max(w-lipgloss.Width(name)-lipgloss.Width(btns)-1, 2)
	titleLine := name + uikit.FillBg(gap, uikit.ColorBgLight) + btns
	uikit.WriteLine(&b, titleLine, w, uikit.ColorBgLight)

	schedule := "manual"
	if task != nil {
		schedule = uikit.ScheduleLabel(task)
	}
	held := task != nil && task.HeldBy != model.HeldByNothing
	schedInfo := "  Schedule: " + schedule
	if task != nil && task.Kind.IsService() {
		schedInfo = "  Service · " + uikit.InstancesLabel(task.Instances)
	}
	if !held && !h.Paused && task != nil && !task.Kind.IsService() {
		if nextRun := NextRunLabel(h.NextRun, h.Loc); nextRun != "" {
			schedInfo += "  ·  Next: " + nextRun
		}
	}
	if h.Stopped {
		schedInfo += "  ·  stopped"
	}
	if h.Usage != nil {
		schedInfo += "  ·  " + uikit.FormatUsage(*h.Usage)
	}
	schedText := uikit.OnBg(uikit.ColorBgLight, uikit.ColorTextMuted).
		Render(schedInfo)
	if held {
		// A next-run time would be a lie: the scheduler stood down for cron, so RunWisp
		// fires nothing at that tick.
		schedText += uikit.OnBg(uikit.ColorBgLight, uikit.ColorWarning).
			Render("  ·  ⏸ held — cron still owns this job")
	} else if h.Paused {
		schedText += uikit.OnBg(uikit.ColorBgLight, uikit.ColorWarning).
			Render("  ·  ⏸ paused")
	}
	uikit.WriteLine(&b, uikit.TruncateToWidth(schedText, w), w, uikit.ColorBgLight)

	uikit.WriteLine(&b, "", w, uikit.ColorBgLight)

	return b.String(), 1
}

// NextRunLabel reads "HH:MM:SS (in Xm)" in loc (nil means the process zone), or ""
// when nothing is scheduled. It takes the daemon's own next fire, as an `@every`
// interval counts from the last fire, not from now.
func NextRunLabel(next *time.Time, loc *time.Location) string {
	if next == nil {
		return ""
	}
	loc = cmp.Or(loc, time.Local)
	dur := max(time.Until(*next), 0)

	var relative string
	switch {
	case dur < time.Minute:
		relative = fmt.Sprintf("%ds", int(dur.Seconds()))
	case dur < time.Hour:
		relative = fmt.Sprintf("%dm", int(dur.Minutes()))
	case dur < 24*time.Hour:
		h := int(dur.Hours())
		m := int(dur.Minutes()) % 60
		if m > 0 {
			relative = fmt.Sprintf("%dh %dm", h, m)
		} else {
			relative = fmt.Sprintf("%dh", h)
		}
	default:
		d := int(dur.Hours()) / 24
		h := int(dur.Hours()) % 24
		if h > 0 {
			relative = fmt.Sprintf("%dd %dh", d, h)
		} else {
			relative = fmt.Sprintf("%dd", d)
		}
	}

	return next.In(loc).Format("15:04:05") + " (in " + relative + ")"
}

// HeldTaskCount counts the tasks a live cron daemon still owns. It is derived from
// the task list, so it can't disagree with the per-task badge.
func HeldTaskCount(tasks []model.Task) int {
	n := 0
	for _, t := range tasks {
		if t.HeldBy != model.HeldByNothing {
			n++
		}
	}
	return n
}

// staleConfigLabel names what changed on disk. An app-supplied config has no
// runwisp.toml; only its included and env files are watched.
func staleConfigLabel(info uikit.StartupInfo) string {
	switch {
	case len(info.CronChanged) > 1:
		return "crontabs"
	case len(info.CronChanged) == 1:
		return "crontab"
	}
	if info.AppConfig {
		return "config files"
	}
	return "runwisp.toml"
}
