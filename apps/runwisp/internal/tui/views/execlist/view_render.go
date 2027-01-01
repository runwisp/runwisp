// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package execlist

import (
	"image/color"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

func focusBg(focused, hovered bool) color.Color {
	if focused || hovered {
		return uikit.ColorSidebarActive
	}
	return uikit.ColorBgLight
}

func (v *ExecView) renderMetaField(label, value string, focus HeaderFocusItem) string {
	focused := v.HeaderFocus == focus
	hovered := v.HoveredHeader == focus && focus != HeaderFocusNone
	bg := focusBg(focused, hovered)
	labelStyle := uikit.OnBg(bg, uikit.ColorTextMuted)
	valueStyle := uikit.OnBg(bg, uikit.ColorTextBright)
	if focused {
		valueStyle = valueStyle.Bold(true)
	}
	return labelStyle.Render(label+" ") + valueStyle.Render(value)
}

func (v *ExecView) renderButton(item HeaderFocusItem, base, hover lipgloss.Style, label string) string {
	if v.HoveredHeader == item || v.HeaderFocus == item {
		return hover.Render(label)
	}
	return base.Render(label)
}

func (v *ExecView) renderBackButton() string {
	return v.renderButton(HeaderFocusBack, uikit.BtnBackStyle, uikit.BtnBackHoverStyle, "← Back")
}

func (v *ExecView) renderActionButton() string {
	switch v.Action() {
	case ActionStop, ActionStopService:
		return v.renderButton(HeaderFocusAction, uikit.BtnStopStyle, uikit.BtnStopHoverStyle, "■ Stop (s)")
	case ActionRetry:
		return v.renderButton(HeaderFocusAction, uikit.BtnRetryStyle, uikit.BtnRetryHoverStyle, "↻ Retry (r)")
	case ActionRestartService:
		return v.renderButton(HeaderFocusAction, uikit.BtnRetryStyle, uikit.BtnRetryHoverStyle, "↻ Restart (r)")
	default:
		return ""
	}
}

func (v *ExecView) renderDeleteButton() string {
	// Quiet at rest, so the destructive button isn't the loudest thing in the header.
	return v.renderButton(HeaderFocusDelete, uikit.BtnBackStyle, uikit.BtnStopStyle, "Delete (D)")
}

func (v *ExecView) renderViewButton() string {
	label := "Chat (c)"
	if v.ShowsChat() {
		label = "Log (c)"
	}
	return v.renderButton(HeaderFocusView, uikit.BtnBackStyle, uikit.BtnBackHoverStyle, label)
}

func (v *ExecView) View() string {
	var b strings.Builder

	if v.fullscreen {
		v.headerLayout.reset()
		if v.ShowsChat() {
			return v.Chat.View()
		}
		v.Pane.RenderLines(&b, false, v.LoadingOlder)
		return b.String()
	}

	w := v.Pane.Width
	v.headerLayout.reset()
	metaLine, btnLine := v.placeButtons(v.renderMetaRow(w), w)
	for _, line := range []string{"", v.renderTitleRow(w), metaLine, btnLine} {
		uikit.WriteLine(&b, line, w, uikit.ColorBgLight)
	}

	if v.ShowsChat() {
		b.WriteString(v.Chat.View())
		return b.String()
	}
	v.Pane.RenderLines(&b, v.HeaderFocus != HeaderFocusNone, v.LoadingOlder)

	return b.String()
}

func (v *ExecView) renderTitleRow(w int) string {
	statusStr := v.Run.DisplayStatus()
	statusBadge := uikit.StatusStyle(statusStr).Render(uikit.StatusLabel(statusStr))
	bgLight := lipgloss.NewStyle().Background(uikit.ColorBgLight)
	backBtn := v.renderBackButton()

	backBtnX0 := uikit.SidebarWidth + 2
	v.headerLayout.add(HeaderFocusBack, backBtnX0, backBtnX0+lipgloss.Width(backBtn), 1)

	idFocused := v.HeaderFocus == HeaderFocusID
	idHovered := v.HoveredHeader == HeaderFocusID
	idBg := focusBg(idFocused, idHovered)
	idStyle := uikit.OnBg(idBg, uikit.ColorTextMuted)
	if idFocused {
		idStyle = idStyle.Bold(true)
	}
	idTag := idStyle.Render(uikit.ShortRunID(v.Run.ID))

	headerRight := statusBadge + bgLight.Render("  ")
	if v.Run.Status == model.PhaseEnded && v.Run.ExitCode() > 0 {
		headerRight = bgLight.Foreground(uikit.ColorError).Render("exit "+strconv.Itoa(v.Run.ExitCode())+"  ") + headerRight
	} else if v.Run.NeverStarted() {
		headerRight = bgLight.Foreground(uikit.ColorError).Render("didn't start  ") + headerRight
	}

	// A long name gives way, never the run's outcome. 7 is the gaps around the
	// back button, the name and the ID.
	taskLabel := uikit.TruncateToWidth(
		model.InstanceLabel(v.Run.TaskName, v.Run.InstanceIndex, v.InstanceCount),
		max(w-lipgloss.Width(backBtn)-lipgloss.Width(idTag)-lipgloss.Width(headerRight)-7, 4),
	)
	headerLeft := bgLight.Render("  ") +
		backBtn +
		bgLight.Render("  ") +
		bgLight.Bold(true).Foreground(uikit.ColorTextBright).Render(taskLabel) +
		bgLight.Render("  ")
	idX0 := uikit.SidebarWidth + lipgloss.Width(headerLeft)
	headerLeft = headerLeft + idTag
	idX1 := uikit.SidebarWidth + lipgloss.Width(headerLeft)
	v.headerLayout.add(HeaderFocusID, idX0, idX1, 1)
	for _, usage := range v.usageTexts() {
		withUsage := bgLight.Foreground(uikit.ColorTextMuted).Render(usage+"  ") + headerRight
		if lipgloss.Width(headerLeft)+lipgloss.Width(withUsage)+1 <= w {
			headerRight = withUsage
			break
		}
	}
	headerGap := max(w-lipgloss.Width(headerLeft)-lipgloss.Width(headerRight), 1)
	return headerLeft + bgLight.Render(strings.Repeat(" ", headerGap)) + headerRight
}

// usageTexts is the run's resource use, longest form first so a narrow header can
// fall back: live use while running, CPU time and peak memory once ended. Nil when
// nothing was measured.
func (v *ExecView) usageTexts() []string {
	if v.Run.Status == model.PhaseRunning {
		if v.Usage == nil {
			return nil
		}
		return []string{uikit.FormatUsage(*v.Usage), "RAM " + config.FormatByteSize(v.Usage.MemoryBytes)}
	}
	var cpu, mem string
	if v.Run.CPUTimeMs != nil {
		cpu = "CPU " + uikit.FormatCPUTime(*v.Run.CPUTimeMs)
	}
	if v.Run.PeakMemoryBytes != nil {
		mem = "RAM " + config.FormatByteSize(*v.Run.PeakMemoryBytes)
	}
	switch {
	case cpu != "" && mem != "":
		return []string{cpu + " · " + mem, mem}
	case cpu != "":
		return []string{cpu}
	case mem != "":
		return []string{mem}
	}
	return nil
}

func (v *ExecView) renderMetaRow(w int) string {
	bgLight := lipgloss.NewStyle().Background(uikit.ColorBgLight)
	dur := uikit.FormatDuration(*v.Run)
	startedAt := uikit.FormatTimestamp(v.Run.CreatedAt, v.Loc)
	metaSep := bgLight.Foreground(uikit.ColorTextMuted).Render("  ·  ")

	metaLine := bgLight.Render("  ")
	addField := func(item HeaderFocusItem, field string) {
		x := uikit.SidebarWidth + lipgloss.Width(metaLine)
		v.headerLayout.add(item, x, x+lipgloss.Width(field), 2)
		metaLine += field
	}
	addField(HeaderFocusStarted, v.renderMetaField("Started", startedAt, HeaderFocusStarted))
	metaLine += metaSep
	addField(HeaderFocusDuration, v.renderMetaField("Duration", dur, HeaderFocusDuration))
	// A line wider than the header would be clipped by the terminal, hiding the
	// buttons and misplacing hit boxes.
	fits := func(extra string) bool {
		return lipgloss.Width(metaLine)+lipgloss.Width(extra) <= w
	}

	// A bounded chip keeps the header at a fixed height; the modal lists the values.
	v.paramsHidden = false
	if v.hasParams() {
		paramsField := v.renderMetaField("Params", strconv.Itoa(len(v.Run.Params)), HeaderFocusParams)
		if fits(metaSep + paramsField) {
			metaLine += metaSep
			addField(HeaderFocusParams, paramsField)
		} else {
			v.paramsHidden = true
			if v.HeaderFocus == HeaderFocusParams {
				v.HeaderFocus = HeaderFocusDuration
			}
		}
	}

	if trigger := metaSep + bgLight.Foreground(uikit.ColorTextMuted).Render(string(v.Run.TriggeredBy)); fits(trigger) {
		metaLine += trigger
	}
	following := v.Pane.Follow
	if v.ShowsChat() {
		following = v.Chat.Following()
	}
	if following && (v.Run.Status == model.PhaseRunning || v.Run.Status == model.PhasePending) {
		if follow := uikit.OnBg(uikit.ColorBgLight, uikit.ColorSecondary).Bold(true).Render("  ● FOLLOW"); fits(follow) {
			metaLine += follow
		}
	}

	return metaLine
}

// placeButtons returns the final rows 2 and 3 and registers the hit boxes.
func (v *ExecView) placeButtons(metaLine string, w int) (string, string) {
	// On the meta row when they fit, else on the otherwise blank line below, so the
	// header height never changes.
	bgLight := lipgloss.NewStyle().Background(uikit.ColorBgLight)
	items := v.buttons()
	if len(items) == 0 {
		return metaLine, ""
	}
	drawn := make([]string, len(items))
	for i, item := range items {
		switch item {
		case HeaderFocusView:
			drawn[i] = v.renderViewButton()
		case HeaderFocusAction:
			drawn[i] = v.renderActionButton()
		case HeaderFocusDelete:
			drawn[i] = v.renderDeleteButton()
		}
	}
	btns := strings.Join(drawn, bgLight.Render(" "))
	btnsW := lipgloss.Width(btns)
	onMetaRow := lipgloss.Width(metaLine)+2+btnsW+1 <= w
	base, btnY := metaLine, 2
	if !onMetaRow {
		base, btnY = "", 3
	}
	gap := max(w-lipgloss.Width(base)-btnsW-1, 0)
	x := uikit.SidebarWidth + lipgloss.Width(base) + gap
	for i, item := range items {
		v.headerLayout.add(item, x, x+lipgloss.Width(drawn[i]), btnY)
		x += lipgloss.Width(drawn[i]) + 1
	}
	line := base + bgLight.Render(strings.Repeat(" ", gap)) + btns
	if onMetaRow {
		return line, ""
	}
	return metaLine, line
}
