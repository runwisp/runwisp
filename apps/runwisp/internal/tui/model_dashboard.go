// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"strconv"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/dashboard"
)

const (
	// activityDebounce lets a burst of run events cost one activity fetch;
	// activityRefresh rolls the chart's window over idle hours. Both as the
	// web overview.
	activityDebounce = 2 * time.Second
	activityRefresh  = 5 * time.Minute
)

// onDashboard reports whether the main panel shows the dashboard: the Home
// page with no task selected and no run open.
func (m *Model) onDashboard() bool {
	return m.execView == nil && m.sidebar.ActivePage() == uikit.PageHome && m.sidebar.ActiveTask() == ""
}

// listPage reports whether the main panel shows a run list: the Runs page or
// a task's page.
func (m *Model) listPage() bool {
	return m.sidebar.ActivePage() == uikit.PageRuns || m.sidebar.ActiveTask() != ""
}

// dashboardFocused reports whether the dashboard's rows take keys: it shows,
// the main panel is focused, and focus isn't up in the header strip.
func (m *Model) dashboardFocused() bool {
	return m.onDashboard() && m.panelFocus == uikit.PanelMain &&
		m.homeCursor < 0 && !m.starFocused
}

// notificationsFocused reports whether the Notifications page takes keys.
func (m *Model) notificationsFocused() bool {
	return m.execView == nil && m.panelFocus == uikit.PanelMain &&
		m.sidebar.ActivePage() == uikit.PageNotifications
}

// dashboardData is the task state the dashboard reads on each render.
func (m *Model) dashboardData() dashboard.Data {
	unread, _ := m.notifications.Badge()
	return dashboard.Data{
		Tasks:            m.info.Tasks,
		LastRuns:         m.lastRuns,
		LastEnded:        m.lastEnded,
		NextRuns:         m.nextRuns,
		Paused:           m.info.PausedTasks,
		Stopped:          m.info.StoppedServices,
		SchedulingActive: m.info.SchedulingActive,
		StationEnabled:   m.info.StationEnabled,
		Loc:              m.loc,
		Unread:           unread,
		Notes:            m.notifications.UnreadItems(),
	}
}

// selectPage switches the sidebar to page (or task's page) and focuses the
// main panel, as picking it in the sidebar and pressing → would.
func (m *Model) selectPage(page uikit.Page, task string) tea.Cmd {
	prevPage, prevTask := m.sidebar.ActivePage(), m.sidebar.ActiveTask()
	if !m.sidebar.Select(page, task) {
		return nil
	}
	cmd := m.applySidebarSelectionChange(prevPage, prevTask)
	m.focusMainPanel()
	return cmd
}

// activateDashboardTarget opens what a dashboard row points at.
func (m *Model) activateDashboardTarget(t dashboard.Target) tea.Cmd {
	switch t.Kind {
	case dashboard.TargetTask:
		return m.selectPage(uikit.PageHome, t.Task)
	case dashboard.TargetRun:
		return m.openRunByID(t.RunID)
	case dashboard.TargetMore:
		m.dashboard.ShowTasks(t.Filter, t.Sort, t.Shown)
	case dashboard.TargetTab:
		m.dashboard.SetFilter(t.Filter)
	case dashboard.TargetNotifications:
		return m.selectPage(uikit.PageNotifications, "")
	case dashboard.TargetNote:
		// As on the Notifications page: the run it is about, when it has one.
		if t.RunID != "" {
			return m.openRunByID(t.RunID)
		}
		return m.selectPage(uikit.PageNotifications, "")
	}
	return nil
}

// dashboardTask is the task of the focused dashboard row, "" when none.
func (m *Model) dashboardTask() string {
	if !m.dashboardFocused() {
		return ""
	}
	t, _ := m.dashboard.Current()
	return t.Task
}

// handleDashboardKey routes the keys the dashboard owns while it's focused:
// the task search takes every key while open; enter opens the focused row;
// tab steps between panels; f/o/t//  drive the task list. ↑/↓ are handled with
// the header strip (handleKeyUpHome/handleKeyDownHome), and task actions
// (r, p, i, s) go through the usual handlers, which find the focused row's
// task via dashboardTask.
func (m Model) handleDashboardKey(msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	d := m.dashboard
	if d.Searching() {
		if msg.String() == keyCtrlC {
			return m, m.requestQuit(), true
		}
		d.HandleSearchKey(msg)
		return m, nil, true
	}
	switch msg.String() {
	case "enter":
		if t, ok := d.Current(); ok {
			return m, m.activateDashboardTarget(t), true
		}
	case "tab":
		d.NextPanel(1)
	case "shift+tab":
		d.NextPanel(-1)
	case "pgup":
		d.Page(-1)
	case "pgdown":
		d.Page(1)
	case "home", "g":
		d.FocusFirst()
	case "end", "G":
		d.FocusLast()
	case "f":
		d.CycleFilter()
	case "o":
		d.CycleSort()
	case "t":
		d.CycleGroup()
	case "/":
		d.StartSearch()
	default:
		return m, nil, false
	}
	return m, nil, true
}

// handleDashboardMsg applies the dashboard's fetch results and debounce ticks.
func (m *Model) handleDashboardMsg(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case uikit.DashboardRunsMsg:
		if msg.Err == nil {
			m.dashboard.SetRuns(msg.Running, msg.Total)
		}
	case uikit.RunActivityMsg:
		// On error keep the last chart; the next run event or refresh retries.
		if msg.Err == nil {
			m.dashboard.SetActivity(msg.Activity)
		}
	case uikit.ActivityRefetchMsg:
		if msg.Gen == m.activityGen {
			m.lastActivityFetch = time.Now()
			return m.streams.FetchRunActivity()
		}
	}
	return nil
}

// scheduleActivityRefetch asks for the activity chart once run events have
// been quiet for activityDebounce.
func (m *Model) scheduleActivityRefetch() tea.Cmd {
	m.activityGen++
	gen := m.activityGen
	return tea.Tick(activityDebounce, func(time.Time) tea.Msg { return uikit.ActivityRefetchMsg{Gen: gen} })
}

// observeDashboardRun applies a live run event to the dashboard.
func (m *Model) observeDashboardRun(evtType string, run model.Run) tea.Cmd {
	m.dashboard.ObserveRun(run, evtType == "run.created")
	return m.scheduleActivityRefetch()
}

// renderRunsHeader is the Runs page's title band.
func (m Model) renderRunsHeader(w int) string {
	return uikit.TitleBand(w, "Runs", strconv.Itoa(m.execList.TotalCount())+" total") + "\n"
}
