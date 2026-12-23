// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"regexp"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/dashboard"
)

// dashboardModel is a 120×40 model on the dashboard with a failing task
// (backup) and a running run (01R, also in the run window so it opens
// without a fetch), the main panel focused.
func dashboardModel(t *testing.T) Model {
	t.Helper()
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	m := newTestModel([]model.Task{{Name: "backup", Cron: "0 3 * * *"}, {Name: "worker", Kind: model.KindService}})
	m.handleWindowSize(tea.WindowSizeMsg{Width: 120, Height: 40})
	started := time.Now().Add(-time.Minute)
	m.lastRuns["backup"] = model.Run{ID: "01F", TaskName: "backup", Status: model.PhaseEnded, IsFailure: true, StartedAt: &started}
	running := model.Run{ID: "01R", TaskName: "worker", Status: model.PhaseRunning, StartedAt: &started, CreatedAt: started}
	m.execWindow.ApplyFetch([]uikit.ExecListItem{{Run: running}}, 0, 1)
	got, _ := m.Update(uikit.DashboardRunsMsg{Running: []model.Run{running}, Total: 1})
	m = got.(Model)
	m.View()
	m.focusMainPanel()
	require.True(t, m.dashboardFocused())
	return m
}

func current(t *testing.T, m Model) dashboard.Target {
	t.Helper()
	tg, ok := m.dashboard.Current()
	require.True(t, ok, "a dashboard row has focus")
	return tg
}

func TestDashboard_EnterOnAttentionRowOpensTheTask(t *testing.T) {
	m := dashboardModel(t)
	require.Equal(t, "backup", current(t, m).Task, "the failing task leads the page")
	assert.Equal(t, "backup", m.focusedTaskName(), "task keys act on the focused row")

	got, _ := m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	gm := got.(Model)
	assert.Equal(t, "backup", gm.sidebar.ActiveTask())
	assert.False(t, gm.onDashboard())
}

// ← from the leftmost panel hands focus to the sidebar.
func TestDashboard_LeftAtTheEdgeFocusesTheSidebar(t *testing.T) {
	m := dashboardModel(t)
	got, _ := m.handleKey(keyMsgSpecial(tea.KeyRight))
	m = got.(Model)
	got, _ = m.handleKey(keyMsgSpecial(tea.KeyLeft))
	m = got.(Model)
	require.Equal(t, uikit.PanelMain, m.panelFocus, "← first goes back a panel")
	assert.Equal(t, "backup", current(t, m).Task)
	got, _ = m.handleKey(keyMsgSpecial(tea.KeyLeft))
	assert.Equal(t, uikit.PanelSidebar, got.(Model).panelFocus)
}

func TestDashboard_EnterOnRunningRowOpensTheRun(t *testing.T) {
	m := dashboardModel(t)
	got, _ := m.handleKey(keyMsgSpecial(tea.KeyRight))
	m = got.(Model)
	require.Equal(t, "01R", current(t, m).RunID, "→ moves to Running now beside Needs attention")

	got, _ = m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	gm := got.(Model)
	require.NotNil(t, gm.execView)
	assert.Equal(t, "01R", gm.execView.RunID())
}

// "+N more" opens the rest of a panel's list as the dashboard's task list, on
// the matching tab and in the panel's order.
func TestDashboard_MoreOpensTheTaskList(t *testing.T) {
	m := dashboardModel(t)
	cmd := m.activateDashboardTarget(dashboard.Target{Kind: dashboard.TargetMore, Filter: dashboard.FilterRunning, Sort: dashboard.SortLastActivity})
	assert.Nil(t, cmd)
	assert.True(t, m.dashboardFocused(), "the list is on the dashboard itself")
	tg := current(t, m)
	assert.Equal(t, dashboard.TargetTab, tg.Kind)
	assert.Equal(t, dashboard.FilterRunning, tg.Filter)
	assert.Contains(t, ansi.Strip(m.View().Content), "o last activity")
}

// When no task is failing but the bell holds unread notifications, Needs
// attention links there.
func TestDashboard_UnreadNotificationsLinkOpensNotifications(t *testing.T) {
	m := dashboardModel(t)
	delete(m.lastRuns, "backup")
	m.notifications.SetUnread(3)
	assert.Contains(t, ansi.Strip(m.View().Content), "3 unread notifications →")

	cmd := m.activateDashboardTarget(dashboard.Target{Kind: dashboard.TargetNotifications})
	assert.NotNil(t, cmd)
	assert.Equal(t, uikit.PageNotifications, m.sidebar.ActivePage())
	assert.True(t, m.notificationsFocused())
}

// The loaded unread notifications list in Needs attention; one without a run
// opens the Notifications page.
func TestDashboard_UnreadNotificationsListInNeedsAttention(t *testing.T) {
	m := dashboardModel(t)
	delete(m.lastRuns, "backup")
	m.notifications.LoadHistorical([]server.NotificationDTO{{ID: "01N", Title: "Disk almost full", Severity: "warn", LastOccurredAt: time.Now()}})
	m.notifications.SetUnread(1)
	assert.Contains(t, ansi.Strip(m.View().Content), "● Disk almost full")

	m.activateDashboardTarget(dashboard.Target{Kind: dashboard.TargetNote})
	assert.Equal(t, uikit.PageNotifications, m.sidebar.ActivePage())
}

func TestDashboard_UpFromTheFirstRowReachesTheHeader(t *testing.T) {
	m := dashboardModel(t)
	got, _ := m.handleKey(keyMsgSpecial(tea.KeyUp))
	gm := got.(Model)
	assert.False(t, gm.dashboardFocused(), "↑ leaves the dashboard for the header strip")
	assert.True(t, gm.homeCursor >= 0 || gm.starFocused)
}

func TestDashboard_ClickFocusesThenOpens(t *testing.T) {
	m := dashboardModel(t)
	content := strings.Split(ansi.Strip(m.View().Content), "\n")
	y := -1
	for i, l := range content {
		if strings.Contains(l, "worker") && strings.Contains(l, "●") {
			y = i
			break
		}
	}
	require.GreaterOrEqual(t, y, 0, "the running row renders")
	x := strings.Index(content[y], "worker")
	x = ansi.StringWidth(content[y][:x])

	click := tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft}
	got, _ := m.handleMouse(click)
	m = got.(Model)
	require.Equal(t, "01R", current(t, m).RunID)
	assert.Nil(t, m.execView, "the first click only focuses")

	m.mouse.lastClickTime = time.Time{} // not a double-click
	got, _ = m.handleMouse(click)
	gm := got.(Model)
	require.NotNil(t, gm.execView, "a click on the focused row opens it")
}

// A filter tab is a control, not a row to open: one click applies it.
func TestDashboard_OneClickAppliesAFilterTab(t *testing.T) {
	m := dashboardModel(t)
	content := strings.Split(ansi.Strip(m.View().Content), "\n")
	y, x := -1, -1
	for i, l := range content {
		if j := strings.Index(l, "Running "); j >= 0 && strings.Contains(l, "All ") {
			y, x = i, ansi.StringWidth(l[:j])
			break
		}
	}
	require.GreaterOrEqual(t, y, 0, "the filter tabs render")
	before := regexp.MustCompile(`(\d+) of (\d+) ─`).FindStringSubmatch(ansi.Strip(m.View().Content))
	require.NotNil(t, before)
	require.Equal(t, before[1], before[2], "All shows every task")

	got, _ := m.handleMouse(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
	gm := got.(Model)
	after := regexp.MustCompile(`(\d+) of (\d+) ─`).FindStringSubmatch(ansi.Strip(gm.View().Content))
	require.NotNil(t, after)
	assert.NotEqual(t, after[1], after[2], "one click on Running filters the list")
}

func TestDashboard_RunEventsUpdateThePanels(t *testing.T) {
	m := dashboardModel(t)
	started := time.Now()
	run := model.Run{ID: "01N", TaskName: "backup", Status: model.PhaseRunning, StartedAt: &started, CreatedAt: started}
	m.observeDashboardRun("run.created", run)
	assert.Regexp(t, `Running now ─+ 2`, ansi.Strip(m.View().Content))

	run.Status = model.PhaseEnded
	m.observeDashboardRun("run.completed", run)
	out := ansi.Strip(m.View().Content)
	assert.Regexp(t, `Running now ─+ 1`, out)
	assert.Contains(t, out, "2 all time")
}

func TestDashboard_ActivityRefetchIsDebounced(t *testing.T) {
	m := dashboardModel(t)
	first := m.scheduleActivityRefetch()
	second := m.scheduleActivityRefetch()
	require.NotNil(t, first)
	require.NotNil(t, second)

	// update, not Update: Update adds the frame coalescer's own tick.
	got, cmd := m.update(uikit.ActivityRefetchMsg{Gen: m.activityGen - 1})
	assert.Nil(t, cmd, "a superseded tick fetches nothing")
	got, cmd = got.(Model).update(uikit.ActivityRefetchMsg{Gen: m.activityGen})
	assert.NotNil(t, cmd, "the last tick of a burst fetches")
	assert.False(t, got.(Model).lastActivityFetch.IsZero())
}

// Deleting a hundred runs must not fetch every task's state a hundred times.
func TestDashboard_DeletedRunsRefetchTaskStateOnce(t *testing.T) {
	m := dashboardModel(t)
	for _, id := range []string{"a", "b"} {
		m.handleRunDeleted(apiclient.RunStreamEvent{Data: []byte(`{"runId":"` + id + `","taskName":"t"}`)})
	}
	assert.True(t, m.runsDeleted)
	_, batch := m.update(uikit.ActivityRefetchMsg{Gen: m.activityGen - 1})
	assert.Nil(t, batch)
	got, cmd := m.update(uikit.ActivityRefetchMsg{Gen: m.activityGen})
	require.NotNil(t, cmd)
	assert.Len(t, cmd(), 2, "the chart and the task state")
	assert.False(t, got.(Model).runsDeleted)
}

func TestDashboard_HelpBar(t *testing.T) {
	m := dashboardModel(t)
	bar := m.buildHelpText().String()
	for _, want := range []string{"enter open", "tab panels", "f filter", "/ search", "r run now"} {
		assert.Contains(t, bar, want)
	}

	ro := newReadOnlyModel(m.info.Tasks)
	ro.handleWindowSize(tea.WindowSizeMsg{Width: 120, Height: 40})
	ro.lastRuns = m.lastRuns
	ro.View()
	ro.focusMainPanel()
	assert.NotContains(t, ro.buildHelpText().String(), "r run now", "read-only sessions offer no task actions")
}
