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

// focusBg returns the header background for a focused or hovered field:
// highlighted when either is true, the default header background otherwise.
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

func (v *ExecView) renderBackButton() string {
	style := uikit.BtnBackStyle
	if v.HoveredHeader == HeaderFocusBack || v.HeaderFocus == HeaderFocusBack {
		style = uikit.BtnBackHoverStyle
	}
	return style.Render("← Back")
}

func (v *ExecView) renderActionButton() string {
	actionHovered := v.HoveredHeader == HeaderFocusAction || v.HeaderFocus == HeaderFocusAction
	btn := func(base, hover lipgloss.Style, label string) string {
		if actionHovered {
			return hover.Render(label)
		}
		return base.Render(label)
	}

	switch v.Action() {
	case ActionStop, ActionStopService:
		return btn(uikit.BtnStopStyle, uikit.BtnStopHoverStyle, "■ Stop (s)")
	case ActionRetry:
		return btn(uikit.BtnRetryStyle, uikit.BtnRetryHoverStyle, "↻ Retry (r)")
	case ActionRestartService:
		return btn(uikit.BtnRetryStyle, uikit.BtnRetryHoverStyle, "↻ Restart (r)")
	default:
		return ""
	}
}

func (v *ExecView) renderDeleteButton() string {
	// Quiet at rest so the destructive button isn't the loudest thing in the
	// header; it turns red once focused or hovered.
	if v.HoveredHeader == HeaderFocusDelete || v.HeaderFocus == HeaderFocusDelete {
		return uikit.BtnStopStyle.Render("Delete (D)")
	}
	return uikit.BtnBackStyle.Render("Delete (D)")
}

// renderViewButton switches to what doesn't show now.
func (v *ExecView) renderViewButton() string {
	style := uikit.BtnBackStyle
	if v.HoveredHeader == HeaderFocusView || v.HeaderFocus == HeaderFocusView {
		style = uikit.BtnBackHoverStyle
	}
	if v.ShowsChat() {
		return style.Render("Log (c)")
	}
	return style.Render("Chat (c)")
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
		b.WriteString(uikit.PadLine(line, w, uikit.ColorBgLight))
		b.WriteString("\n")
	}

	if v.ShowsChat() {
		b.WriteString(v.Chat.View())
		return b.String()
	}
	v.Pane.RenderLines(&b, v.HeaderFocus != HeaderFocusNone, v.LoadingOlder)

	return b.String()
}

// renderTitleRow draws header row 1: Back, task label, run ID and status.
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

	taskLabel := model.InstanceLabel(v.Run.TaskName, v.Run.InstanceIndex, v.InstanceCount)
	headerLeft := bgLight.Render("  ") +
		backBtn +
		bgLight.Render("  ") +
		bgLight.Bold(true).Foreground(uikit.ColorTextBright).Render(taskLabel) +
		bgLight.Render("  ")
	idX0 := uikit.SidebarWidth + lipgloss.Width(headerLeft)
	headerLeft = headerLeft + idTag
	idX1 := uikit.SidebarWidth + lipgloss.Width(headerLeft)
	v.headerLayout.add(HeaderFocusID, idX0, idX1, 1)
	headerRight := statusBadge + bgLight.Render("  ")
	// A non-zero exit code is the first thing to read on a failed run.
	if v.Run.Status == model.PhaseEnded && v.Run.ExitCode > 0 {
		headerRight = bgLight.Foreground(uikit.ColorError).Render("exit "+strconv.Itoa(v.Run.ExitCode)+"  ") + headerRight
	} else if v.Run.NeverStarted() {
		headerRight = bgLight.Foreground(uikit.ColorError).Render("didn't start  ") + headerRight
	}
	// Resource use sits beside the status, shortened and then dropped as the
	// row narrows.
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

// usageTexts is the run's resource use, longest form first so a narrow header
// can fall back to a shorter one: live CPU and memory while the run is
// running, its CPU time and peak memory once it has ended. Nil when nothing
// was measured.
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

// renderMetaRow draws header row 2's meta fields (without the buttons) and
// registers their hit boxes.
func (v *ExecView) renderMetaRow(w int) string {
	bgLight := lipgloss.NewStyle().Background(uikit.ColorBgLight)
	dur := uikit.FormatDuration(*v.Run)
	startedAt := uikit.FormatTimestamp(v.Run.CreatedAt, v.Loc)
	metaSep := bgLight.Foreground(uikit.ColorTextMuted).Render("  ·  ")

	metaPrefix := bgLight.Render("  ")
	currentX := uikit.SidebarWidth + lipgloss.Width(metaPrefix)

	startedField := v.renderMetaField("Started", startedAt, HeaderFocusStarted)
	startedX0 := currentX
	startedX1 := startedX0 + lipgloss.Width(startedField)
	v.headerLayout.add(HeaderFocusStarted, startedX0, startedX1, 2)
	currentX = startedX1 + lipgloss.Width(metaSep)

	durField := v.renderMetaField("Duration", dur, HeaderFocusDuration)
	durationX0 := currentX
	durationX1 := durationX0 + lipgloss.Width(durField)
	v.headerLayout.add(HeaderFocusDuration, durationX0, durationX1, 2)
	currentX = durationX1 + lipgloss.Width(metaSep)

	metaLine := metaPrefix +
		startedField +
		metaSep +
		durField
	// Optional trailing meta is appended only while it fits: an 80-col
	// terminal leaves the header ~52 cols, and a line wider than that is
	// clipped by the terminal (hiding the buttons and misplacing hit boxes).
	fits := func(extra string) bool {
		return lipgloss.Width(metaLine)+lipgloss.Width(extra) <= w
	}

	// Resolved run params surface as a bounded "Params N" chip (full key=value
	// list lives in the on-demand modal). Shown only when the run carries params,
	// so the header stays a fixed height and never overflows the line width.
	v.paramsHidden = false
	if v.hasParams() {
		paramsField := v.renderMetaField("Params", strconv.Itoa(len(v.Run.Params)), HeaderFocusParams)
		if fits(metaSep + paramsField) {
			paramsX0 := currentX
			v.headerLayout.add(HeaderFocusParams, paramsX0, paramsX0+lipgloss.Width(paramsField), 2)
			metaLine += metaSep + paramsField
		} else {
			// Keep keyboard focus off a chip that isn't drawn; `i` still shows params.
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

// placeButtons appends the buttons to the meta row, or returns them as row 3
// when they don't fit, registering their hit boxes. It returns the final row 2
// and row 3.
func (v *ExecView) placeButtons(metaLine string, w int) (string, string) {
	// Buttons sit right-aligned on the meta row when they fit beside it,
	// otherwise on the (otherwise blank) line below, so the header height
	// never changes and nothing is clipped at narrow widths.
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
