// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package info

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

// InfoView displays the daemon's identity, configuration, tasks and warnings.
type InfoView struct {
	info   uikit.StartupInfo
	loc    *time.Location // the daemon's timezone
	width  int
	height int
	scroll int

	taskUsage map[string]model.ResourceUsage

	contentHeight int
}

func NewInfoView(info uikit.StartupInfo) InfoView {
	return InfoView{info: info, loc: uikit.ResolveLocation(info.Timezone)}
}

// SetSize updates dimensions and resets scroll if needed.
func (v *InfoView) SetSize(w, h int) {
	v.width = w
	v.height = h
	v.scroll = min(v.scroll, v.maxScroll())
}

// SetTaskUsage replaces the live per-task CPU and memory shown in the task list.
func (v *InfoView) SetTaskUsage(usage map[string]model.ResourceUsage) {
	v.taskUsage = usage
}

// Update handles keyboard input for scrolling.
func (v *InfoView) Update(msg tea.KeyPressMsg) {
	switch msg.String() {
	case "up", "k":
		if v.scroll > 0 {
			v.scroll--
		}
	case "down", "j":
		if v.scroll < v.maxScroll() {
			v.scroll++
		}
	case "pgup":
		v.scroll -= v.height / 2
		v.scroll = max(v.scroll, 0)
	case "pgdown":
		v.scroll += v.height / 2
		v.scroll = min(v.scroll, v.maxScroll())
	case "home", "g":
		v.scroll = 0
	case "end", "G":
		v.scroll = v.maxScroll()
	}
}

// ScrollUp scrolls up by n lines (for mouse wheel).
func (v *InfoView) ScrollUp(n int) {
	v.scroll -= n
	v.scroll = max(v.scroll, 0)
}

// ScrollDown scrolls down by n lines (for mouse wheel).
func (v *InfoView) ScrollDown(n int) {
	v.scroll += n
	v.scroll = min(v.scroll, v.maxScroll())
}

func (v *InfoView) View() string {
	w := v.width

	var lines []string

	lines = append(lines, v.renderQuickInfoSection(w)...)
	lines = append(lines, v.renderConfigSection(w)...)
	lines = append(lines, v.renderTasksSection(w)...)

	if len(v.info.ScheduleWarnings) > 0 {
		lines = append(lines, v.renderWarningsSection(w)...)
	}

	lines = append(lines, uikit.PadLine("", w, uikit.ColorBg))
	v.contentHeight = len(lines)

	if v.scroll > 0 && v.scroll < len(lines) {
		lines = lines[v.scroll:]
	}
	if len(lines) > v.height {
		lines = lines[:v.height]
	}
	for len(lines) < v.height {
		lines = append(lines, uikit.PadLine("", w, uikit.ColorBg))
	}

	return strings.Join(lines, "\n")
}

func (v *InfoView) maxScroll() int {
	return max(v.contentHeight-v.height, 0)
}

func (v *InfoView) renderQuickInfoSection(w int) []string {
	var lines []string
	// The first section opens the page, so no divider above it.
	lines = append(lines, uikit.PadLine("", w, uikit.ColorBg))
	lines = append(lines, uikit.PadLine(uikit.InfoSectionStyle.Render("Daemon"), w, uikit.ColorBg))
	lines = append(lines, uikit.PadLine("", w, uikit.ColorBg))

	type kv struct{ label, value string }
	fields := []kv{
		{"Version", v.info.Version},
		{"Web UI", v.info.WebURL()},
	}
	if v.info.StationEnabled {
		fields = append(fields, kv{"Station", "Connected"})
	}

	for _, f := range fields {
		if f.value == "" {
			continue
		}
		label := uikit.InfoLabelStyle.Render(f.label)
		value := uikit.InfoValueStyle.Render(f.value)
		lines = append(lines, uikit.PadLine(bgIndent()+label+value, w, uikit.ColorBg))
	}

	// Capabilities describe what a Station peer may dispatch, not what local
	// TOML tasks can use, so they mean nothing without Station.
	if v.info.StationEnabled && len(v.info.Capabilities) > 0 {
		lines = append(lines, v.renderCapabilitiesLines(v.info.Capabilities, w)...)
	}

	return lines
}

// renderCapabilitiesLines lists which task types (shell, container, compose,
// http, ...) a Station peer may dispatch, labelled like the rows above it.
func (v *InfoView) renderCapabilitiesLines(caps []model.CapInfo, w int) []string {
	var lines []string
	label := uikit.InfoLabelStyle.Render("Dispatch")
	var capStrs []string
	for _, capInfo := range caps {
		if capInfo.Available {
			capStrs = append(capStrs, uikit.InfoCapsAvailableStyle.Render("✓ "+capInfo.Name))
		} else {
			capStrs = append(capStrs, uikit.InfoCapsUnavailableStyle.Render("✗ "+capInfo.Name))
		}
	}
	capLine := bgIndent() + label + strings.Join(capStrs, bgIndent())
	if lipgloss.Width(capLine) > w-2 {
		blank := uikit.InfoLabelStyle.Render("")
		for i, c := range capStrs {
			if i == 0 {
				lines = append(lines, uikit.PadLine(bgIndent()+label+c, w, uikit.ColorBg))
				continue
			}
			lines = append(lines, uikit.PadLine(bgIndent()+blank+c, w, uikit.ColorBg))
		}
	} else {
		lines = append(lines, uikit.PadLine(capLine, w, uikit.ColorBg))
	}
	return lines
}

func (v *InfoView) renderConfigSection(w int) []string {
	var lines []string
	lines = append(lines, v.sectionDivider(w)...)
	lines = append(lines, uikit.PadLine(uikit.InfoSectionStyle.Render("Configuration"), w, uikit.ColorBg))
	lines = append(lines, uikit.PadLine("", w, uikit.ColorBg))

	type kv struct{ label, value string }
	fields := []kv{
		{"Config", v.info.ConfigPath},
		{"Data Dir", v.info.DataDir},
		{"Database", v.info.DBPath},
		{"Log Dir", v.info.LogDir},
		{"Name", v.info.Name},
		{"Fingerprint", v.info.Fingerprint},
	}

	for _, f := range fields {
		if f.value == "" {
			continue
		}
		label := uikit.InfoLabelStyle.Render(f.label)
		value := uikit.InfoValueStyle.Render(f.value)
		lines = append(lines, uikit.PadLine(bgIndent()+label+value, w, uikit.ColorBg))
	}

	return lines
}

func (v *InfoView) renderTasksSection(w int) []string {
	var lines []string
	lines = append(lines, v.sectionDivider(w)...)
	lines = append(lines, uikit.PadLine(uikit.InfoSectionStyle.Render(fmt.Sprintf("Tasks (%d)", len(v.info.Tasks))), w, uikit.ColorBg))
	lines = append(lines, uikit.PadLine("", w, uikit.ColorBg))

	nameW := 0
	for _, task := range v.info.Tasks {
		nameW = max(nameW, lipgloss.Width(task.Name))
	}
	for _, task := range v.info.Tasks {
		sched := uikit.ScheduleLabel(&task)
		name := uikit.OnBg(uikit.ColorBg, uikit.ColorTextBright).Bold(true).Style().Width(nameW).Render(task.Name)
		schedStyle := uikit.OnBg(uikit.ColorBg, uikit.ColorTextMuted).Render(sched)
		line := bgIndent() + name + bgIndent() + schedStyle
		if u, ok := v.taskUsage[task.Name]; ok {
			line += bgIndent() + uikit.OnBg(uikit.ColorBg, uikit.ColorRunning).Render(uikit.FormatUsage(u))
		}
		lines = append(lines, uikit.PadLine(line, w, uikit.ColorBg))
	}

	return lines
}

func (v *InfoView) renderWarningsSection(w int) []string {
	var lines []string
	lines = append(lines, v.sectionDivider(w)...)
	lines = append(lines, uikit.PadLine(uikit.InfoSectionStyle.Render("Warnings"), w, uikit.ColorBg))
	lines = append(lines, uikit.PadLine("", w, uikit.ColorBg))

	for _, warn := range v.info.ScheduleWarnings {
		warnStyle := uikit.OnBg(uikit.ColorBg, uikit.ColorWarning).Render("⚠ " + warn)
		lines = append(lines, uikit.PadLine(bgIndent()+warnStyle, w, uikit.ColorBg))
	}

	return lines
}

func (v *InfoView) sectionDivider(w int) []string {
	divider := uikit.InfoDividerStyle.Render("  " + strings.Repeat("─", w-4))
	return []string{
		uikit.PadLine("", w, uikit.ColorBg),
		uikit.PadLine(divider, w, uikit.ColorBg),
		uikit.PadLine("", w, uikit.ColorBg),
	}
}

// bgIndent is the two-column left indent on the page background.
func bgIndent() string {
	return lipgloss.NewStyle().Background(uikit.ColorBg).Render("  ")
}
