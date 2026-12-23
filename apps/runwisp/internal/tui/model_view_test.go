// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/keys"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/execlist"
)

func TestView_NotReadyShowsInitializing(t *testing.T) {
	m := newTestModel(nil)
	// Default ready is false until handleWindowSize fires.
	if got := m.View().Content; got != "Initializing..." {
		t.Fatalf("not-ready View() = %q", got)
	}
}

func TestView_ReadyRendersBodyAndHelpBar(t *testing.T) {
	m := newTestModel(nil)
	m.handleWindowSize(tea.WindowSizeMsg{Width: 120, Height: 30})
	got := m.View().Content
	if got == "" {
		t.Fatal("expected non-empty View output")
	}
	// Help bar text comes from buildHelpText — sidebar focus default includes
	// the navigation hint.
	if !strings.Contains(got, "navigate") {
		t.Fatalf("expected help-bar hint in View output, got: %q", got)
	}
}

func TestRenderHelpBar_NoFlashReturnsHelp(t *testing.T) {
	m := newTestModel(nil)
	m.handleWindowSize(tea.WindowSizeMsg{Width: 120, Height: 30})
	got := m.renderHelpBar()
	if !strings.Contains(got, "navigate") {
		t.Fatalf("expected base help text, got: %q", got)
	}
}

func TestRenderHelpBar_OmitsFlash(t *testing.T) {
	m := newTestModel(nil)
	m.handleWindowSize(tea.WindowSizeMsg{Width: 120, Height: 30})
	m.dialogs.Flash("Saved", 5*time.Second)
	if got := m.renderHelpBar(); strings.Contains(got, "Saved") {
		t.Fatalf("flash must render as a toast, not in the help bar: %q", got)
	}
}

// TestView_ShowsToastAboveHelpBar verifies the flash floats as a toast in the
// bottom-right corner while the help bar stays intact on the last line.
func TestView_ShowsToastAboveHelpBar(t *testing.T) {
	m := newTestModel(nil)
	m.handleWindowSize(tea.WindowSizeMsg{Width: 120, Height: 30})
	m.dialogs.FlashUndo("Deleted run", func() tea.Msg { return nil }, 5*time.Second)
	lines := strings.Split(ansi.Strip(m.View().Content), "\n")
	if len(lines) != 30 {
		t.Fatalf("expected 30 lines, got %d", len(lines))
	}
	if !strings.Contains(lines[29], "navigate") {
		t.Fatalf("help bar must stay on the last line, got %q", lines[29])
	}
	above := strings.Join(lines[24:29], "\n")
	if !strings.Contains(above, "✓ Deleted run") || !strings.Contains(above, "u undo") {
		t.Fatalf("expected toast with undo hint above the help bar, got:\n%s", above)
	}
	for i, ln := range lines[:29] {
		if w := ansi.StringWidth(ln); w > 120 {
			t.Fatalf("line %d overflows terminal: width %d", i, w)
		}
	}
}

func TestRenderToast_ErrorUsesCross(t *testing.T) {
	m := newTestModel(nil)
	m.handleWindowSize(tea.WindowSizeMsg{Width: 120, Height: 30})
	m.dialogs.FlashError("Stop failed: boom", 5*time.Second)
	toast, ok := m.renderToast()
	if !ok || !strings.Contains(ansi.Strip(toast), "✗ Stop failed: boom") {
		t.Fatalf("expected error toast, got %q (ok=%v)", toast, ok)
	}
}

func TestRenderBody_DefaultSidebarPlusMain(t *testing.T) {
	m := newTestModel(nil)
	m.handleWindowSize(tea.WindowSizeMsg{Width: 120, Height: 30})
	// Default: no execView → renderBody joins sidebar and main horizontally.
	body := m.renderBody()
	if body == "" {
		t.Fatal("expected non-empty body")
	}
}

func TestRenderBody_FullscreenExecViewTrimsTrailingNewline(t *testing.T) {
	m := newTestModel(nil)
	m.handleWindowSize(tea.WindowSizeMsg{Width: 120, Height: 30})
	run := &model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseRunning}
	ev := execlist.NewExecView(run)
	ev.ToggleFullscreen()
	m.execView = &ev
	body := m.renderBody()
	if strings.HasSuffix(body, "\n") {
		t.Fatal("renderBody must trim trailing newline in fullscreen path")
	}
}

// Dialogs and logs whose text the operator selects natively turn mouse
// tracking off for as long as any of them shows.
func TestView_MouseModeFollowsSelectableText(t *testing.T) {
	m := newTestModel(nil)
	assertMouse := func(want tea.MouseMode, when string) {
		t.Helper()
		if got := m.View().MouseMode; got != want {
			t.Fatalf("%s: MouseMode = %v, want %v", when, got, want)
		}
	}
	assertMouse(tea.MouseModeAllMotion, "nothing open")

	m.dialogs.Show(dlgHelp, &HelpDialog{})
	assertMouse(tea.MouseModeAllMotion, "help open")
	m.dialogs.Dismiss(dlgHelp)

	m.dialogs.Show(dlgRunParams, NewRunParamsDialog("t1", map[string]string{"k": "v"}))
	assertMouse(tea.MouseModeNone, "run params open")
	m.dialogs.Dismiss(dlgRunParams)
	assertMouse(tea.MouseModeAllMotion, "run params closed")

	m.execView = new(execlist.NewExecView(&model.Run{ID: "r1", TaskName: "t1"}))
	assertMouse(tea.MouseModeAllMotion, "log open")
	m.execView.ToggleFullscreen()
	assertMouse(tea.MouseModeNone, "log fullscreen")
	m.dialogs.Show(dlgCopy, NewCopyDialog("Test", "val"))
	m.closeExecView()
	assertMouse(tea.MouseModeNone, "copy dialog open after the log closed")
	m.dialogs.Dismiss(dlgCopy)
	assertMouse(tea.MouseModeAllMotion, "copy dialog closed")
}

func TestRenderMainContent_PageInfoUsesInfoView(t *testing.T) {
	m := newTestModel([]model.Task{{Name: "t1"}})
	m.handleWindowSize(tea.WindowSizeMsg{Width: 120, Height: 30})
	// Sidebar items: [Dashboard(0), Runs(1), Notifications(2), t1(3), Info(4)] — pick Info.
	selectSidebarItem(&m, 4)

	main := m.renderMainContent()
	if main == "" {
		t.Fatal("expected non-empty Info page content")
	}
}

func TestRenderMainContent_PageDebugUsesDebugView(t *testing.T) {
	m := newTestModel([]model.Task{{Name: "t1"}})
	m.handleWindowSize(tea.WindowSizeMsg{Width: 120, Height: 30})
	openDebug(&m)
	m.debugView.AppendLine("hello debug")
	main := m.renderMainContent()
	if !strings.Contains(main, "hello debug") {
		t.Fatalf("debug view content not surfaced, got: %q", main)
	}
}

func TestBuildHelpText_NotificationsPageHint(t *testing.T) {
	m := newTestModel(nil)
	m.notifications.Upsert(testNotif("n1"))
	openNotifications(&m)
	got := m.buildHelpText().String()
	if !strings.Contains(got, "mark read") {
		t.Fatalf("notifications hint missing: %q", got)
	}
}

func TestBuildHelpText_ExecViewHintIncludesQuit(t *testing.T) {
	m := newTestModel(nil)
	m.execView = new(execlist.NewExecView(&model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseRunning}))
	got := m.buildHelpText().String()
	if !strings.Contains(got, "q/^C quit") {
		t.Fatalf("expected quit hint in exec-view help, got: %q", got)
	}
}

func TestBuildSidebarHelpText_ServiceShowsRestart(t *testing.T) {
	m := newTestModel([]model.Task{{Name: "svc", Kind: model.KindService}})
	// Place the cursor on the service entry (item 3, below Dashboard, Runs and
	// Notifications) without pressing Enter so CursorTaskName returns it.
	for range 3 {
		m.sidebar.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	}
	got := m.buildSidebarHelpText().String()
	if !strings.Contains(got, "restart") {
		t.Fatalf("expected restart hint for service, got: %q", got)
	}
}

func TestBuildSidebarHelpText_NoCursorTaskOmitsActionHint(t *testing.T) {
	m := newTestModel(nil)
	got := m.buildSidebarHelpText().String()
	if strings.Contains(got, " r ") {
		t.Fatalf("expected no action hint when cursor isn't on a task, got: %q", got)
	}
}

// ─── renderHomeContent ───────────────────────────────────────────────────────

// TestRenderHomeContent_NoActiveTaskRendersHomeHeader covers the no-active-task
// branch which calls home.RenderHeader and includes the exec list view.
func TestRenderHomeContent_NoActiveTaskRendersHomeHeader(t *testing.T) {
	m := newTestModel(nil)
	m.handleWindowSize(tea.WindowSizeMsg{Width: 120, Height: 30})
	got := m.renderHomeContent(80)
	if got == "" {
		t.Fatal("expected non-empty home content with no active task")
	}
}

// TestRenderHomeContent_ActiveTaskRendersTaskHeader covers the active-task
// branch which calls home.RenderTaskHeader.
func TestRenderHomeContent_ActiveTaskRendersTaskHeader(t *testing.T) {
	tasks := []model.Task{{Name: "backup"}}
	m := newTestModel(tasks)
	m.handleWindowSize(tea.WindowSizeMsg{Width: 120, Height: 30})
	selectSidebarItem(&m, 3)
	got := m.renderHomeContent(80)
	if got == "" {
		t.Fatal("expected non-empty content for active task")
	}
}

// TestRenderHomeContent_HeaderScrollsWithDashboard: the header strip (title,
// Web UI link, URL, password) is part of the dashboard's scrolled content.
func TestRenderHomeContent_HeaderScrollsWithDashboard(t *testing.T) {
	m := newTestModel(nil)
	m.handleWindowSize(tea.WindowSizeMsg{Width: 120, Height: 20})
	top := strings.Split(m.renderHomeContent(80), "\n")
	m.dashboard.ScrollBy(3)
	scrolled := strings.Split(m.renderHomeContent(80), "\n")
	if scrolled[0] != top[3] {
		t.Fatalf("scrolling 3 lines should move the header up 3:\n%q\nvs\n%q", scrolled[0], top[3])
	}
	// Focusing a header field brings the strip back into view.
	m.focusHomeField(0)
	if m.dashboard.Scroll() != 0 {
		t.Fatalf("focusing a header field should scroll to the top, scroll = %d", m.dashboard.Scroll())
	}
}

// ─── renderMainContent ───────────────────────────────────────────────────────

// TestRenderMainContent_WithExecViewRoutesToExecView verifies the execView
// branch of renderMainContent.
func TestRenderMainContent_WithExecViewRoutesToExecView(t *testing.T) {
	m := newTestModel(nil)
	m.handleWindowSize(tea.WindowSizeMsg{Width: 120, Height: 30})
	// ID must be >= 8 chars; the renderer slices Run.ID[-8:].
	run := &model.Run{ID: "run-12345678", TaskName: "t1", Status: model.PhaseRunning}
	ev := execlist.NewExecView(run)
	ev.SetSize(80, 20)
	m.execView = &ev
	got := m.renderMainContent()
	if got == "" {
		t.Fatal("expected non-empty exec view render")
	}
}

// TestRenderMainContent_NotificationsPage: notifications have their own page,
// badged in the sidebar. (The dashboard lists only the unread ones, in Needs
// attention.)
func TestRenderMainContent_NotificationsPage(t *testing.T) {
	m := newTestModel(nil)
	m.handleWindowSize(tea.WindowSizeMsg{Width: 120, Height: 30})
	n := testNotif("n1")
	n.Title = "backup failed"
	m.notifications.Upsert(n)
	m.notifications.SetUnread(1)
	if got := ansi.Strip(m.renderBody()); !strings.Contains(got, "Notifications (1)") {
		t.Fatalf("expected the sidebar badge, got %q", got)
	}
	openNotifications(&m)
	got := ansi.Strip(m.renderMainContent())
	if !strings.Contains(got, "backup failed") {
		t.Fatalf("expected the notification on its page, got %q", got)
	}
	if lines := strings.Count(got, "\n") + 1; lines != m.height-1 {
		t.Fatalf("the page should fill the main area (%d lines), got %d", m.height-1, lines)
	}
}

// ─── buildHelpText branches ───────────────────────────────────────────────────

// TestBuildHelpText_SidebarFocusedRoutes covers the sidebar-focused branch.
func TestBuildHelpText_SidebarFocusedRoutes(t *testing.T) {
	m := newTestModel(nil)
	// default: PanelSidebar, no execView, no expanded notifications.
	got := m.buildHelpText().String()
	if !strings.Contains(got, "sidebar") && !strings.Contains(got, "navigate") {
		t.Fatalf("expected sidebar help text, got: %q", got)
	}
}

// TestBuildHelpText_FilterHidesHelpHint: while the sidebar filter is open, `?`
// types into the query, so the bar must not advertise it as help.
func TestBuildHelpText_FilterHidesHelpHint(t *testing.T) {
	m := newTestModel([]model.Task{{Name: "a"}})
	m.sidebar.StartFilter()
	got := m.buildHelpText().String()
	if strings.Contains(got, keys.Help.Bar) || !strings.Contains(got, "type to filter") {
		t.Fatalf("filter help bar: got %q", got)
	}
}

// TestBuildHelpText_MainPanelRoutes covers the main-help-text branch.
func TestBuildHelpText_MainPanelRoutes(t *testing.T) {
	m := newTestModel(nil)
	m.focusMainPanel()
	got := m.buildHelpText().String()
	if got == "" {
		t.Fatal("expected non-empty main help text")
	}
}

// ─── buildExecViewHelpText ────────────────────────────────────────────────────

// TestBuildExecViewHelpText_FullscreenIncludesScroll covers the fullscreen
// branch of the exec-view help text builder.
func TestBuildExecViewHelpText_FullscreenIncludesScroll(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseRunning}
	ev := execlist.NewExecView(run)
	ev.ToggleFullscreen()
	m.execView = &ev
	got := m.buildExecViewHelpText().String()
	if !strings.Contains(got, "exit fullscreen") {
		t.Fatalf("expected exit-fullscreen hint, got: %q", got)
	}
}

// TestBuildExecViewHelpText_HeaderFocus pins each header stop's enter hint and
// that no hint repeats: "↓ details" next to "i details" used to read as two
// keys for one thing, and per-direction arrow hints pointed the wrong way.
func TestBuildExecViewHelpText_HeaderFocus(t *testing.T) {
	cases := map[execlist.HeaderFocusItem]string{
		execlist.HeaderFocusBack:     "enter back",
		execlist.HeaderFocusID:       "enter copy",
		execlist.HeaderFocusStarted:  "enter copy",
		execlist.HeaderFocusDuration: "enter copy",
		execlist.HeaderFocusParams:   "enter show params",
		execlist.HeaderFocusAction:   "enter activate",
		execlist.HeaderFocusDelete:   "enter activate",
	}
	for focus, want := range cases {
		m := newTestModel(nil)
		run := &model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseRunning}
		ev := execlist.NewExecView(run)
		ev.HeaderFocus = focus
		m.execView = &ev
		bar := m.buildExecViewHelpText()
		if got := bar.String(); !strings.Contains(got, want) || !strings.Contains(got, "←↑↓→ move") {
			t.Fatalf("focus %v: want %q and the move hint, got %q", focus, want, got)
		}
		seen := map[string]bool{}
		for _, seg := range bar {
			word := seg.text[strings.IndexByte(seg.text, ' ')+1:]
			if seen[word] {
				t.Fatalf("focus %v: %q appears twice in %q", focus, word, bar.String())
			}
			seen[word] = true
		}
	}
}

// TestBuildExecViewHelpText_HeaderFocusNone covers the default scroll branch.
func TestBuildExecViewHelpText_HeaderFocusNone(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseRunning}
	ev := execlist.NewExecView(run)
	ev.HeaderFocus = execlist.HeaderFocusNone
	m.execView = &ev
	got := m.buildExecViewHelpText().String()
	if !strings.Contains(got, "fullscreen") {
		t.Fatalf("expected fullscreen hint for default scroll branch, got: %q", got)
	}
}

// ─── appendExecViewActionHints ────────────────────────────────────────────────

// execViewHints returns the action hints appendExecViewActionHints adds for a
// model showing ev.
func execViewHints(m Model, ev execlist.ExecView) string {
	m.execView = &ev
	return m.appendExecViewActionHints(nil).String()
}

// TestAppendExecViewActionHints_AllActionsAndExtras covers the four Action
// branches plus the launch-ticket and CanDelete extras.
func TestAppendExecViewActionHints_AllActionsAndExtras(t *testing.T) {
	failed, success := model.ReasonFailed, model.ReasonSuccess
	service := func(r *model.Run) execlist.ExecView {
		ev := execlist.NewExecView(r)
		ev.TaskIsService = true
		return ev
	}
	stoppedService := service(&model.Run{ID: "r1", TaskName: "t1"})
	stoppedService.SetServiceStopped(true)
	withTicket := newTestModel(nil)
	withTicket.launchTicketFunc = func() (string, error) { return "tkt", nil }

	cases := []struct {
		name string
		m    Model
		ev   execlist.ExecView
		want string
	}{
		{"ActionStop", newTestModel(nil), execlist.NewExecView(&model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseRunning}), "stop"},
		{"ActionStopService", newTestModel(nil), service(&model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseRunning}), "stop service"},
		{"ActionRetry", newTestModel(nil), execlist.NewExecView(&model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseEnded, EndReason: &failed}), "retry"},
		{"ActionRestartService", newTestModel(nil), stoppedService, "restart"},
		{"With launch ticket adds download hint", withTicket, execlist.NewExecView(&model.Run{ID: "r1", TaskName: "t1"}), "download"},
		{"With deletable run adds D hint", newTestModel(nil), execlist.NewExecView(&model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseEnded, EndReason: &success}), "delete"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := execViewHints(c.m, c.ev); !strings.Contains(got, c.want) {
				t.Fatalf("expected %q hint, got: %q", c.want, got)
			}
		})
	}

	t.Run("Nil Run returns parts unchanged", func(t *testing.T) {
		m := newTestModel(nil)
		m.execView = new(execlist.NewExecView(nil))
		parts := m.appendExecViewActionHints(helpBar{{"original", prioNav}})
		if len(parts) != 1 || parts[0].text != "original" {
			t.Fatalf("expected unchanged parts, got: %v", parts)
		}
	})
}

// ─── buildMainHelpText additional branches ────────────────────────────────────

// TestBuildMainHelpText_PageDebug covers the PageDebug branch.
func TestBuildMainHelpText_PageDebug(t *testing.T) {
	m := newTestModel(nil)
	openDebug(&m)
	m.focusMainPanel()
	got := m.buildMainHelpText().String()
	if !strings.Contains(got, "scroll") {
		t.Fatalf("expected scroll hint on PageDebug, got: %q", got)
	}
}

// TestBuildMainHelpText_HomeCursorOnOpenWebUI covers the FieldOpenWebUI branch
// of buildMainHelpText with homeCursor>=0.
func TestBuildMainHelpText_HomeCursorOnOpenWebUI(t *testing.T) {
	m := newTestModel(nil)
	m.info.Port = 8181
	m.launchTicketFunc = func() (string, error) { return "tkt", nil }
	m.focusHomeField(0) // FieldOpenWebUI is index 0 when launch ticket present
	got := m.buildMainHelpText().String()
	if !strings.Contains(got, "open") {
		t.Fatalf("expected open hint for FieldOpenWebUI cursor, got: %q", got)
	}
}

// List and table pages sit centered at MaxContentWidth; the dashboard, a grid
// of panels, fills the whole main pane.
func TestRenderMainContent_PagesCentered(t *testing.T) {
	m := newTestModel([]model.Task{{Name: "backup"}})
	m.handleWindowSize(tea.WindowSizeMsg{Width: 200, Height: 30})
	mainW, _ := m.mainSize()
	if !m.onDashboard() {
		t.Fatal("a fresh model opens on the dashboard")
	}
	if got := m.contentLeft(); got != uikit.SidebarWidth {
		t.Fatalf("dashboard contentLeft = %d, want the sidebar's edge %d", got, uikit.SidebarWidth)
	}
	for i, ln := range strings.Split(ansi.Strip(m.renderMainContent()), "\n") {
		if w := ansi.StringWidth(ln); w != mainW {
			t.Fatalf("dashboard line %d is %d wide, want %d", i, w, mainW)
		}
	}

	margin := (mainW - uikit.MaxContentWidth) / 2
	pages := []struct {
		page uikit.Page
		task string
	}{
		{uikit.PageHome, "backup"}, {uikit.PageRuns, ""},
		{uikit.PageNotifications, ""}, {uikit.PageInfo, ""}, {uikit.PageDebug, ""},
	}
	for _, p := range pages {
		m.selectPage(p.page, p.task)
		if got := m.contentLeft(); got != uikit.SidebarWidth+margin {
			t.Fatalf("%s %q: contentLeft = %d, want %d", p.page, p.task, got, uikit.SidebarWidth+margin)
		}
		for i, ln := range strings.Split(ansi.Strip(m.renderMainContent()), "\n") {
			if w := ansi.StringWidth(ln); w != mainW {
				t.Fatalf("%s %q line %d is %d wide, want %d", p.page, p.task, i, w, mainW)
			}
			if strings.TrimSpace(ln[:margin]) != "" {
				t.Fatalf("%s %q line %d has content in the left margin: %q", p.page, p.task, i, ln)
			}
		}
	}
	// Past dashboardMaxWidth the dashboard stops growing and centers.
	m.selectPage(uikit.PageHome, "")
	m.handleWindowSize(tea.WindowSizeMsg{Width: 236, Height: 30})
	mainW, _ = m.mainSize()
	if got, want := m.contentLeft(), uikit.SidebarWidth+(mainW-dashboardMaxWidth)/2; got != want {
		t.Fatalf("wide dashboard contentLeft = %d, want %d", got, want)
	}
}
