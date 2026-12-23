// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package info renders the TUI's Info page about the daemon and its config.
package info

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

type InfoView struct {
	width  int
	height int
	scroll int

	contentHeight int
}

func (v *InfoView) SetSize(w, h int) {
	v.width = w
	v.height = h
	v.scroll = min(v.scroll, v.maxScroll())
}

func (v *InfoView) Update(msg tea.KeyPressMsg) {
	switch msg.String() {
	case "up", "k":
		v.ScrollBy(-1)
	case "down", "j":
		v.ScrollBy(1)
	case "pgup":
		v.ScrollBy(-v.height / 2)
	case "pgdown":
		v.ScrollBy(v.height / 2)
	case "home", "g":
		v.scroll = 0
	case "end", "G":
		v.scroll = v.maxScroll()
	}
}

func (v *InfoView) ScrollBy(n int) {
	v.scroll += n
	if n < 0 {
		v.scroll = max(v.scroll, 0)
	} else {
		v.scroll = min(v.scroll, v.maxScroll())
	}
}

// View renders info, which must be the live one: a reload changes it.
func (v *InfoView) View(info *uikit.StartupInfo) string {
	w := v.width

	lines := renderQuickInfoSection(info, w)
	lines = append(lines, sectionDivider(w)...)
	lines = append(lines, renderConfigSection(info, w)...)
	lines = append(lines, sectionDivider(w)...)
	lines = append(lines, renderTasksSection(info, w)...)

	if len(info.ScheduleWarnings) > 0 {
		lines = append(lines, sectionDivider(w)...)
		lines = append(lines, renderWarningsSection(info, w)...)
	}

	lines = append(lines, uikit.PadLine("", w, uikit.ColorBg))
	v.contentHeight = len(lines)
	v.scroll = min(v.scroll, v.maxScroll())
	lines = lines[v.scroll:]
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

func renderQuickInfoSection(info *uikit.StartupInfo, w int) []string {
	fields := []field{
		{"Version", info.Version},
		{"Web UI", info.WebURL()},
	}
	if info.StationEnabled {
		fields = append(fields, field{"Station", "Connected"})
	}
	lines := append(sectionHead("Daemon", w), fieldLines(fields, w)...)

	// Capabilities describe what a Station peer may dispatch, so they mean nothing
	// without Station.
	if info.StationEnabled && len(info.Capabilities) > 0 {
		lines = append(lines, renderCapabilitiesLines(info.Capabilities, w)...)
	}

	return lines
}

func renderCapabilitiesLines(caps []model.CapInfo, w int) []string {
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
	if lipgloss.Width(capLine) <= w-2 {
		return []string{uikit.PadLine(capLine, w, uikit.ColorBg)}
	}
	lines := make([]string, 0, len(capStrs))
	for _, c := range capStrs {
		lines = append(lines, uikit.PadLine(bgIndent()+label+c, w, uikit.ColorBg))
		label = uikit.InfoLabelStyle.Render("") // only the first row carries it
	}
	return lines
}

func renderConfigSection(info *uikit.StartupInfo, w int) []string {
	return append(sectionHead("Configuration", w), fieldLines([]field{
		{"Config", info.ConfigPath},
		{"Data Dir", info.DataDir},
		{"Database", info.DBPath},
		{"Log Dir", info.LogDir},
		{"Name", info.Name},
		{"Fingerprint", info.Fingerprint},
	}, w)...)
}

func renderTasksSection(info *uikit.StartupInfo, w int) []string {
	lines := sectionHead(fmt.Sprintf("Tasks (%d)", len(info.Tasks)), w)

	nameW := 0
	for _, task := range info.Tasks {
		nameW = max(nameW, lipgloss.Width(task.Name))
	}
	for _, task := range info.Tasks {
		sched := uikit.ScheduleLabel(&task)
		name := uikit.OnBg(uikit.ColorBg, uikit.ColorTextBright).Bold(true).Style().Width(nameW).Render(task.Name)
		schedStyle := uikit.OnBg(uikit.ColorBg, uikit.ColorTextMuted).Render(sched)
		line := bgIndent() + name + bgIndent() + schedStyle
		if u, ok := info.TaskUsage[task.Name]; ok {
			line += bgIndent() + uikit.OnBg(uikit.ColorBg, uikit.ColorRunning).Render(uikit.FormatUsage(u))
		}
		lines = append(lines, uikit.PadLine(line, w, uikit.ColorBg))
	}

	return lines
}

func renderWarningsSection(info *uikit.StartupInfo, w int) []string {
	lines := sectionHead("Warnings", w)

	for _, warn := range info.ScheduleWarnings {
		warnStyle := uikit.OnBg(uikit.ColorBg, uikit.ColorWarning).Render("⚠ " + warn)
		lines = append(lines, uikit.PadLine(bgIndent()+warnStyle, w, uikit.ColorBg))
	}

	return lines
}

func sectionHead(title string, w int) []string {
	return []string{
		uikit.PadLine("", w, uikit.ColorBg),
		uikit.PadLine(uikit.InfoSectionStyle.Render(title), w, uikit.ColorBg),
		uikit.PadLine("", w, uikit.ColorBg),
	}
}

func sectionDivider(w int) []string {
	divider := uikit.InfoDividerStyle.Render("  " + strings.Repeat("─", w-4))
	return []string{uikit.PadLine("", w, uikit.ColorBg), uikit.PadLine(divider, w, uikit.ColorBg)}
}

type field struct{ label, value string }

func fieldLines(fields []field, w int) []string {
	var lines []string
	for _, f := range fields {
		if f.value == "" {
			continue
		}
		row := bgIndent() + uikit.InfoLabelStyle.Render(f.label) + uikit.InfoValueStyle.Render(f.value)
		lines = append(lines, uikit.PadLine(row, w, uikit.ColorBg))
	}
	return lines
}

func bgIndent() string {
	return lipgloss.NewStyle().Background(uikit.ColorBg).Render("  ")
}
