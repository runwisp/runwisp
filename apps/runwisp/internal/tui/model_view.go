// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"time"

	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/keys"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/execlist"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/home"
)

func (m Model) View() tea.View {
	var v tea.View
	v.AltScreen = true
	v.MouseMode = tea.MouseModeAllMotion
	// These show text to select natively, which mouse tracking would block.
	if m.settings.Values.TerminalMouse || m.dialogs.Has(dlgCopy) || m.dialogs.Has(dlgRunParams) || m.isExecFullscreen() {
		v.MouseMode = tea.MouseModeNone
	}

	if !m.ready {
		v.SetContent("Initializing...")
		return v
	}

	// Reuse the last frame during a coalesced burst.
	if m.coalesce && m.frame != nil && *m.frame != "" {
		v.SetContent(*m.frame)
		return v
	}

	body := m.renderBody()
	output := body + "\n" + m.renderHelpBar()
	if m.logSearch != nil {
		output = m.logSearch.View(m.width, m.height)
	}
	content := m.dialogs.RenderOverlays(output, m.width, m.height)
	// On top of any dialog, so feedback like "Copied" shows while a modal is open.
	if toast, ok := m.renderToast(); ok {
		x := m.width - lipgloss.Width(toast) - 1
		y := m.height - 1 - lipgloss.Height(toast)
		content = uikit.OverlayAt(content, toast, x, y)
	}
	if m.frame != nil {
		*m.frame = content
	}
	v.SetContent(content)
	return v
}

// renderHelpBar drops low-priority hints until the bar fits the terminal.
func (m Model) renderHelpBar() string {
	if m.logFind != nil && m.execView != nil {
		return m.logFind.View(m.width)
	}
	text := m.buildHelpText().fit(m.width - uikit.HelpBarStyle.GetHorizontalFrameSize())
	return uikit.PadLine(uikit.HelpBarStyle.Render(text), m.width, uikit.ColorBgLight)
}

// toastMaxWidth makes long errors wrap instead of covering the screen's bottom.
const toastMaxWidth = 60

func (m Model) renderToast() (string, bool) {
	msg, ok := m.dialogs.FlashActive()
	if !ok {
		return "", false
	}
	accent, icon := uikit.ColorSuccess, "✓ "
	if m.dialogs.FlashIsError() {
		accent, icon = uikit.ColorError, "✗ "
	}
	bg := lipgloss.NewStyle().Background(uikit.ColorBgLight)
	body := bg.Foreground(accent).Bold(true).Render(icon) + bg.Foreground(uikit.ColorTextBright).Render(msg)
	if m.dialogs.HasUndo() {
		body += "\n" + bg.Foreground(uikit.ColorTextMuted).Render("u undo")
	}
	inner := min(lipgloss.Width(body)+2, toastMaxWidth, m.width-3)
	if inner < 4 {
		return "", false
	}
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(accent).
		BorderBackground(uikit.ColorBgLight).
		Background(uikit.ColorBgLight).
		Padding(0, 1).
		Width(inner + 2).
		Render(body), true
}

func (m Model) renderBody() string {
	if m.isExecFullscreen() {
		return strings.TrimRight(m.execView.View(), "\n")
	}
	m.sidebar.SetTaskMarks(m.taskMarks())
	m.sidebar.SetNotifications(m.notifications.Badge())
	return joinColumns(m.sidebar.View(), m.renderMainContent())
}

// joinColumns needs no measuring: both sides already pad their lines.
func joinColumns(sidebar, right string) string {
	left := strings.Split(strings.TrimRight(sidebar, "\n"), "\n")
	for i, ln := range strings.Split(strings.TrimRight(right, "\n"), "\n") {
		if i == len(left) {
			left = append(left, uikit.FillBg(uikit.SidebarWidth, uikit.ColorBgRaised))
		}
		left[i] += ln
	}
	return strings.Join(left, "\n")
}

func (m Model) renderMainContent() string {
	if m.execView != nil {
		return m.execView.View()
	}
	mainW, _ := m.mainSize()
	panelW := m.pageWidth()
	var page string
	switch m.sidebar.ActivePage() {
	case uikit.PageHome:
		page = m.renderHomeContent(panelW)
	case uikit.PageRuns:
		page = m.renderRunsHeader(panelW) + m.execList.View()
	case uikit.PageNotifications:
		page = m.notifications.View()
	case uikit.PageInfo:
		page = m.infoView.View(&m.info)
	case uikit.PageSettings:
		page = m.settings.View(uikit.ResolveLocation(m.info.Timezone), m.panelFocus == uikit.PanelMain)
	case uikit.PageDebug:
		page = m.debugView.View()
	}
	return placePanel(page, m.contentLeft()-uikit.SidebarWidth, mainW)
}

func (m Model) renderHomeContent(panelW int) string {
	if m.sidebar.ActiveTask() != "" {
		h := m.taskHeader(m.sidebar.ActiveTask())
		if m.mouse.hoverY == m.layout.taskBtnY {
			h.Hovered = h.ButtonAt(m.mouse.hoverX-m.contentLeft(), panelW)
		}
		header, _ := h.Render(panelW)
		return header + m.execList.View()
	}
	starHovered := m.mouse.hoverY+m.dashboard.Scroll() == home.StarButtonY && home.StarButtonAt(m.mouse.hoverX-m.contentLeft(), panelW, m.star)
	header, _ := home.RenderHeader(m.info, m.hasLaunchTicket(), panelW, m.homeCursor, m.mouse.homeHover, m.star, starHovered || m.starFocused)
	_, mainH := m.mainSize()
	m.dashboard.SetFocused(m.dashboardFocused())
	return m.dashboard.View(m.dashboardData(), header, panelW, mainH, time.Now())
}

// placePanel indents each line by left cells and fills both margins with the app
// background.
func placePanel(block string, left, width int) string {
	margin := uikit.FillBg(left, uikit.ColorBg)
	lines := strings.Split(strings.TrimRight(block, "\n"), "\n")
	for i, ln := range lines {
		lines[i] = uikit.PadLine(margin+ln, width, uikit.ColorBg)
	}
	return strings.Join(lines, "\n")
}

func (m Model) buildHelpText() helpBar {
	if m.sidebar.Filtering() || m.chatWriting() {
		// `?` types there, so it can't open help.
		return m.buildContextHelpText()
	}
	return m.buildContextHelpText().add(prioHelp, keys.Help.Bar)
}

func (m Model) buildContextHelpText() helpBar {
	if m.sidebar.Filtering() {
		return helpBar{}.add(prioAction, "type to filter").add(prioNav, "↑↓ move", "enter select", "esc cancel")
	}
	if m.notificationsFocused() {
		bar := helpBar{}.add(prioNav, keys.Move.Bar).add(prioAction, keys.NotifOpen.Bar)
		if !m.readOnly {
			bar = bar.add(prioAction, keys.NotifRead.Bar, keys.NotifReadAll.Bar)
		}
		return bar.add(prioNav, keys.ToSidebar.Bar).
			add(prioQuit, keys.Quit.Bar)
	}
	if m.runListFocused() && m.execList.SelectionActive() {
		return m.buildSelectionHelpText()
	}
	if m.execView != nil {
		return m.buildExecViewHelpText()
	}
	if m.panelFocus == uikit.PanelSidebar {
		return m.buildSidebarHelpText()
	}
	return m.buildMainHelpText()
}

func (m Model) buildExecViewHelpText() helpBar {
	var bar helpBar
	if m.chatFocused() {
		actions, nav := m.execView.Chat.Hints()
		bar = bar.add(prioAction, actions...).add(prioNav, nav...)
		if m.chatWriting() {
			return bar // every other key types
		}
		if m.execView.Fullscreen() {
			return bar.add(prioNav, keys.ExitFull.Bar).add(prioQuit, keys.Quit.Bar)
		}
		bar = bar.add(prioNav, keys.ChatLog.Bar, keys.BackToList.Bar)
		return m.appendExecViewActionHints(bar).add(prioQuit, keys.Quit.Bar)
	}
	if m.execView.Fullscreen() {
		bar = bar.add(prioNav, keys.ExitFull.Bar, keys.Scroll.Bar)
		if m.execView.MaxHScroll() > 0 {
			bar = bar.add(prioNav, keys.Pan.Bar)
		}
		return bar.add(prioNav, keys.LogJump.Bar, "select text with mouse").add(prioQuit, keys.Quit.Bar)
	}
	// One hint for the whole header, since focus walks a grid.
	const headerMove = "←↑↓→ move"
	switch m.execView.HeaderFocus {
	case execlist.HeaderFocusBack:
		bar = bar.add(prioAction, "enter back").add(prioNav, headerMove)
	case execlist.HeaderFocusAction, execlist.HeaderFocusDelete, execlist.HeaderFocusView:
		bar = bar.add(prioAction, "enter activate").add(prioNav, headerMove)
	case execlist.HeaderFocusID, execlist.HeaderFocusStarted, execlist.HeaderFocusDuration:
		bar = bar.add(prioAction, "enter copy").add(prioNav, headerMove)
	case execlist.HeaderFocusParams:
		bar = bar.add(prioAction, "enter show params").add(prioNav, headerMove)
	default:
		bar = bar.add(prioNav, keys.BackToList.Bar, keys.Scroll.Bar)
		if m.execView.MaxHScroll() > 0 {
			bar = bar.add(prioNav, keys.Pan.Bar)
		}
		bar = bar.add(prioNav, keys.LogJump.Bar, keys.Fullscreen.Bar)
		if m.execView.Chat != nil {
			bar = bar.add(prioAction, keys.LogChat.Bar)
		}
	}
	return m.appendExecViewActionHints(bar).add(prioQuit, keys.Quit.Bar)
}

func (m Model) appendExecViewActionHints(bar helpBar) helpBar {
	if m.execView.Run == nil {
		return bar
	}
	bar = bar.add(prioAction, keys.TaskInfo.Bar)
	switch m.execView.Action() {
	case execlist.ActionStop:
		bar = bar.add(prioAction, keys.Stop.Bar)
	case execlist.ActionStopService:
		bar = bar.add(prioAction, "s stop service")
	case execlist.ActionRetry:
		bar = bar.add(prioAction, "r retry")
	case execlist.ActionRestartService:
		bar = bar.add(prioAction, keys.Restart.Bar)
	}
	if m.hasLaunchTicket() {
		bar = bar.add(prioAction, "d download")
	}
	if m.execView.CanDelete() {
		bar = bar.add(prioAction, "D delete")
	}
	return bar
}

func (m Model) buildSidebarHelpText() helpBar {
	bar := helpBar{}.add(prioNav, keys.Move.Bar, "enter select")
	if name := m.sidebar.CursorTaskName(); name != "" {
		bar = bar.add(prioAction, m.taskHeader(name).Hints()...).add(prioAction, keys.TaskInfo.Bar)
	}
	return bar.add(prioNav, keys.FilterTasks.Bar, "→ main panel").add(prioQuit, keys.Quit.Bar)
}

func (m Model) buildMainHelpText() helpBar {
	if m.starFocused {
		return helpBar{}.add(prioNav, keys.Move.Bar).add(prioAction, "enter star on GitHub").
			add(prioNav, keys.ToSidebar.Bar).add(prioQuit, keys.Quit.Bar)
	}
	if m.homeCursor >= 0 {
		enter := "enter copy"
		fields := home.Fields(m.info, m.hasLaunchTicket())
		if m.homeCursor < len(fields) && fields[m.homeCursor] == home.FieldOpenWebUI {
			enter = keys.Open.Bar
		}
		return helpBar{}.add(prioNav, keys.Move.Bar).add(prioAction, enter).
			add(prioNav, keys.ToSidebar.Bar).add(prioQuit, keys.Quit.Bar)
	}
	if m.dashboardFocused() {
		return m.buildDashboardHelpText()
	}
	if m.sidebar.ActivePage() == uikit.PageInfo {
		return helpBar{}.add(prioNav, keys.Scroll.Bar, keys.BackSidebar.Bar).add(prioQuit, keys.Quit.Bar)
	}
	if m.sidebar.ActivePage() == uikit.PageSettings {
		return helpBar{}.add(prioNav, keys.Move.Bar).add(prioAction, "enter choose").
			add(prioNav, keys.ToSidebar.Bar).add(prioQuit, keys.Quit.Bar)
	}
	if m.sidebar.ActivePage() == uikit.PageDebug {
		return helpBar{}.add(prioNav, keys.Scroll.Bar, keys.LogJump.Bar, keys.BackSidebar.Bar).add(prioQuit, keys.Quit.Bar)
	}
	bar := helpBar{}.add(prioNav, keys.Move.Bar, keys.Open.Bar)
	if name := m.sidebar.ActiveTask(); name != "" {
		bar = bar.add(prioAction, m.taskHeader(name).Hints()...).
			add(prioNav, keys.Filter.Bar, keys.Sort.Bar).
			add(prioAction, keys.TaskInfo.Bar).
			add(prioNav, keys.ToSidebar.Bar)
	} else {
		bar = bar.add(prioNav, keys.Filter.Bar, keys.Sort.Bar)
		if !m.readOnly {
			bar = bar.add(prioNav, keys.Select.Bar)
		}
		bar = bar.add(prioNav, keys.ToSidebar.Bar)
	}
	return bar.add(prioQuit, keys.Quit.Bar)
}

func (m Model) buildDashboardHelpText() helpBar {
	if m.dashboard.Searching() {
		return helpBar{}.add(prioAction, "type to search").add(prioNav, "enter keep", "esc clear")
	}
	bar := helpBar{}.add(prioNav, keys.Move.Bar, keys.Open.Bar, keys.Panels.Bar)
	if name := m.dashboardTask(); name != "" {
		bar = bar.add(prioAction, m.taskHeader(name).Hints()...).add(prioAction, keys.TaskInfo.Bar)
	}
	bar = bar.add(prioNav, keys.TaskFilter.Bar, keys.TaskSort.Bar, keys.TaskSearch.Bar)
	if m.dashboard.Grouped() {
		bar = bar.add(prioNav, keys.TaskGroup.Bar)
	}
	return bar.add(prioNav, keys.ToSidebar.Bar).add(prioQuit, keys.Quit.Bar)
}

func (m Model) buildSelectionHelpText() helpBar {
	count := fmt.Sprintf("%d selected", m.execList.SelectionCount())
	return helpBar{}.add(prioAction, count, keys.BulkDelete.Bar, keys.BulkCancel.Bar, keys.BulkRerun.Bar).
		add(prioNav, keys.SelectAll.Bar, keys.ClearSelect.Bar)
}
