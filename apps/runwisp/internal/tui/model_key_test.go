// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/execlist"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/logsearch"
	"github.com/stretchr/testify/assert"
)

func keyMsg(s string) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: []rune(s)[0], Text: s}
}

func keyMsgSpecial(code rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: code}
}

// ─── handleKeyN ─────────────────────────────────────────────────────────────

func TestHandleKeyN_OpensNotificationsPage(t *testing.T) {
	m := newTestModel(nil)
	newM, _, handled := handleKeyN(m, keyMsg("n"))
	if !handled {
		t.Fatal("expected handled=true")
	}
	if !newM.notificationsFocused() {
		t.Fatalf("expected the focused Notifications page, got page %v focus %v", newM.sidebar.ActivePage(), newM.panelFocus)
	}
}

func TestHandleKeyN_WithExecViewReturnsFalse(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "run1", TaskName: "task1"}
	ev := execlist.NewExecView(run)
	m.execView = &ev

	_, _, handled := handleKeyN(m, keyMsg("n"))
	if handled {
		t.Fatal("expected handled=false when execView is set")
	}
}

// ─── handleKeyEsc ────────────────────────────────────────────────────────────

func TestHandleKeyEsc_NotificationsBackToSidebar(t *testing.T) {
	m := newTestModel(nil)
	openNotifications(&m)

	newM, _, handled := handleKeyEsc(m, keyMsgSpecial(tea.KeyEsc))
	if !handled {
		t.Fatal("expected handled=true")
	}
	if newM.panelFocus != uikit.PanelSidebar {
		t.Fatal("expected esc to focus the sidebar")
	}
}

func TestHandleKeyEsc_ExecViewNonFullscreen(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r1", TaskName: "t1"}
	ev := execlist.NewExecView(run)
	m.execView = &ev

	newM, _, handled := handleKeyEsc(m, keyMsgSpecial(tea.KeyEsc))
	if !handled {
		t.Fatal("expected handled=true")
	}
	if newM.execView != nil {
		t.Fatal("expected execView nil after esc")
	}
}

func TestHandleKeyEsc_PanelMainFocusesSidebar(t *testing.T) {
	m := newTestModel(nil)
	m.focusMainPanel()

	newM, _, handled := handleKeyEsc(m, keyMsgSpecial(tea.KeyEsc))
	if !handled {
		t.Fatal("expected handled=true")
	}
	if newM.panelFocus != uikit.PanelSidebar {
		t.Fatalf("expected PanelSidebar, got %v", newM.panelFocus)
	}
}

func TestHandleKeyEsc_NothingApplies(t *testing.T) {
	m := newTestModel(nil)
	// default: panelFocus=PanelSidebar, no execView, no expanded notifications
	_, _, handled := handleKeyEsc(m, keyMsgSpecial(tea.KeyEsc))
	if handled {
		t.Fatal("expected handled=false")
	}
}

// ─── handleKeyBackspace ───────────────────────────────────────────────────────

func TestHandleKeyBackspace_NoExecViewReturnsFalse(t *testing.T) {
	m := newTestModel(nil)
	_, _, handled := handleKeyBackspace(m, keyMsgSpecial(tea.KeyBackspace))
	if handled {
		t.Fatal("expected handled=false when no execView")
	}
}

func TestHandleKeyBackspace_WithExecView(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r1", TaskName: "t1"}
	ev := execlist.NewExecView(run)
	m.execView = &ev

	newM, _, handled := handleKeyBackspace(m, keyMsgSpecial(tea.KeyBackspace))
	if !handled {
		t.Fatal("expected handled=true with execView")
	}
	if newM.execView != nil {
		t.Fatal("expected execView closed")
	}
}

// ─── handleKeyF ──────────────────────────────────────────────────────────────

func TestHandleKeyF_NoExecViewReturnsFalse(t *testing.T) {
	m := newTestModel(nil)
	_, _, handled := handleKeyF(m, keyMsg("f"))
	if handled {
		t.Fatal("expected handled=false when no execView")
	}
}

func TestHandleKeyF_WithExecViewTogglesFullscreen(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r1", TaskName: "t1"}
	ev := execlist.NewExecView(run)
	m.execView = &ev

	if m.execView.Fullscreen() {
		t.Fatal("expected not fullscreen initially")
	}
	_, _, handled := handleKeyF(m, keyMsg("f"))
	if !handled {
		t.Fatal("expected handled=true with execView")
	}
}

// ─── handleKeyLeft ────────────────────────────────────────────────────────────

func TestHandleKeyLeft_NoExecViewCallsNoExecViewHandler(t *testing.T) {
	m := newTestModel(nil)
	m.focusMainPanel()

	newM, _, handled := handleKeyLeft(m, keyMsgSpecial(tea.KeyLeft))
	if !handled {
		t.Fatal("expected handled=true from handleKeyLeftNoExecView")
	}
	if newM.panelFocus != uikit.PanelSidebar {
		t.Fatalf("expected PanelSidebar, got %v", newM.panelFocus)
	}
}

func TestHandleKeyLeft_ExecViewAtLeftEdge(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r1", TaskName: "t1"}
	ev := execlist.NewExecView(run)
	ev.HeaderFocus = execlist.HeaderFocusBack
	m.execView = &ev

	newM, _, handled := handleKeyLeft(m, keyMsgSpecial(tea.KeyLeft))
	if !handled {
		t.Fatal("expected handled=true when at left edge")
	}
	if newM.panelFocus != uikit.PanelSidebar {
		t.Fatalf("expected PanelSidebar focus, got %v", newM.panelFocus)
	}
}

// ─── handleKeyLeftNoExecView ─────────────────────────────────────────────────

func TestHandleKeyLeftNoExecView_MainPanelNotDebug(t *testing.T) {
	m := newTestModel(nil)
	m.focusMainPanel()
	// default page is PageHome, not PageDebug
	newM, _, handled := handleKeyLeftNoExecView(m)
	if !handled {
		t.Fatal("expected handled=true")
	}
	if newM.panelFocus != uikit.PanelSidebar {
		t.Fatal("expected sidebar focus")
	}
}

// ─── isAtExecViewLeftEdge ─────────────────────────────────────────────────────

func TestIsAtExecViewLeftEdge_FocusBack(t *testing.T) {
	ev := &execlist.ExecView{HeaderFocus: execlist.HeaderFocusBack}
	if !isAtExecViewLeftEdge(ev) {
		t.Fatal("HeaderFocusBack should be at left edge")
	}
}

func TestIsAtExecViewLeftEdge_FocusStarted(t *testing.T) {
	ev := &execlist.ExecView{HeaderFocus: execlist.HeaderFocusStarted}
	if !isAtExecViewLeftEdge(ev) {
		t.Fatal("HeaderFocusStarted should be at left edge")
	}
}

func TestIsAtExecViewLeftEdge_FocusNoneHScrollZero(t *testing.T) {
	ev := &execlist.ExecView{HeaderFocus: execlist.HeaderFocusNone}
	// Pane.HScroll defaults to 0
	if !isAtExecViewLeftEdge(ev) {
		t.Fatal("HeaderFocusNone with HScroll=0 should be at left edge")
	}
}

func TestIsAtExecViewLeftEdge_FocusNoneHScrollPositive(t *testing.T) {
	ev := &execlist.ExecView{HeaderFocus: execlist.HeaderFocusNone}
	ev.Pane.HScroll = 5
	if isAtExecViewLeftEdge(ev) {
		t.Fatal("HeaderFocusNone with HScroll>0 should NOT be at left edge")
	}
}

// ─── handleKeyRight ───────────────────────────────────────────────────────────

func TestHandleKeyRight_NoExecViewMainPanelHomePageFocusesMain(t *testing.T) {
	m := newTestModel(nil)
	// default: PanelSidebar, PageHome
	newM, _, handled := handleKeyRight(m, keyMsgSpecial(tea.KeyRight))
	if !handled {
		t.Fatal("expected handled=true")
	}
	if newM.panelFocus != uikit.PanelMain {
		t.Fatal("expected PanelMain")
	}
}

func TestHandleKeyRight_NoExecViewMainPanelDebugPageReturnsFalse(t *testing.T) {
	m := newTestModel(nil)
	openDebug(&m)
	if m.sidebar.ActivePage() != uikit.PageDebug {
		t.Fatalf("expected PageDebug, got %v", m.sidebar.ActivePage())
	}
	// Now focus the main panel while Debug is active.
	m.panelFocus = uikit.PanelMain

	_, _, handled := handleKeyRight(m, keyMsgSpecial(tea.KeyRight))
	if handled {
		t.Fatal("expected handled=false when on PageDebug with PanelMain")
	}
}

func TestHandleKeyRight_ExecViewFullscreenReturnsFalse(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r1", TaskName: "t1"}
	ev := execlist.NewExecView(run)
	ev.ToggleFullscreen()
	m.execView = &ev

	_, _, handled := handleKeyRight(m, keyMsgSpecial(tea.KeyRight))
	if handled {
		t.Fatal("expected handled=false when execView is fullscreen")
	}
}

func TestHandleKeyRight_ExecViewNonFullscreenSidebarFocuseMain(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r1", TaskName: "t1"}
	ev := execlist.NewExecView(run)
	m.execView = &ev
	// panelFocus is PanelSidebar by default

	newM, _, handled := handleKeyRight(m, keyMsgSpecial(tea.KeyRight))
	if !handled {
		t.Fatal("expected handled=true when sidebar focused and execView non-fullscreen")
	}
	if newM.panelFocus != uikit.PanelMain {
		t.Fatalf("expected PanelMain, got %v", newM.panelFocus)
	}
}

func TestHandleKeyRight_ExecViewNonFullscreenMainPanelReturnsFalse(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r1", TaskName: "t1"}
	ev := execlist.NewExecView(run)
	m.execView = &ev
	m.panelFocus = uikit.PanelMain

	_, _, handled := handleKeyRight(m, keyMsgSpecial(tea.KeyRight))
	if handled {
		t.Fatal("expected handled=false when already on main panel with non-fullscreen execView")
	}
}

// ─── handleKeyEnter ───────────────────────────────────────────────────────────

func TestHandleKeyEnter_MainPanelNoExecViewHomeCursorGte0(t *testing.T) {
	m := newTestModel(nil)
	m.focusMainPanel()
	m.homeCursor = 0

	_, _, handled := handleKeyEnter(m, keyMsgSpecial(tea.KeyEnter))
	if !handled {
		t.Fatal("expected handled=true for homeCursor>=0 path")
	}
}

// TestHandleKeyEnter_SidebarVersionFocused_ShowsNewReleaseDialog covers the
// branch that opens the update-details modal when the sidebar's version
// indicator holds keyboard focus.
func TestHandleKeyEnter_SidebarVersionFocused_ShowsNewReleaseDialog(t *testing.T) {
	m := newTestModel(nil)
	m.info.Version = "1.0.0"
	m.sidebar.SetUpdate(true, "v2.0.0")
	m.sidebar.FocusVersion()

	newM, _, handled := handleKeyEnter(m, keyMsgSpecial(tea.KeyEnter))
	if !handled {
		t.Fatal("expected handled=true when the version indicator is focused")
	}
	if !newM.dialogs.Has(dlgNewRelease) {
		t.Fatal("expected the new-release dialog to open")
	}
}

func TestHandleKeyEnter_SidebarWithExecView(t *testing.T) {
	m := newTestModel(nil)
	// panelFocus = PanelSidebar by default
	run := &model.Run{ID: "r1", TaskName: "t1"}
	ev := execlist.NewExecView(run)
	m.execView = &ev

	newM, _, handled := handleKeyEnter(m, keyMsgSpecial(tea.KeyEnter))
	if handled {
		t.Fatal("expected handled=false for sidebar+execView path (delegates to sidebar)")
	}
	if newM.execView != nil {
		t.Fatal("expected execView cleared by the sidebar+execView path")
	}
}

// ─── handleKeyEnterNotifications ─────────────────────────────────────────────

func TestHandleKeyEnterNotifications_NilSelected(t *testing.T) {
	m := newTestModel(nil)
	// no notifications seeded, selected == nil
	_, _, handled := handleKeyEnterNotifications(m)
	if !handled {
		t.Fatal("expected handled=true even for nil selection")
	}
}

// TestHandleKeyEnterNotifications_SelectedWithRunID covers the
// `sel != nil && sel.RunID != ""` branch by seeding a notification carrying a
// RunID so Selected() is non-nil.
func TestHandleKeyEnterNotifications_SelectedWithRunID(t *testing.T) {
	m := newTestModel(nil)
	n := testNotif("n1")
	n.RunID = "run-1"
	n.TaskName = "t1"
	m.notifications.Upsert(n)
	openNotifications(&m)

	if m.notifications.Selected() == nil {
		t.Fatal("precondition: expected a selection after Upsert")
	}

	newM, _, handled := handleKeyEnterNotifications(m)
	if !handled {
		t.Fatal("expected handled=true for selected with RunID")
	}
	// The run isn't loaded locally, so the lookup is async: the page must
	// stay until it resolves (it may turn out deleted, see #306).
	if !newM.notificationsFocused() {
		t.Fatal("expected the Notifications page to stay while the run is fetched")
	}
}

func TestHandleKeyEnterNotifications_CachedRunOpens(t *testing.T) {
	m := newTestModel(nil)
	m.execWindow.UpsertRun(model.Run{ID: "run-1", TaskName: "t1", Status: model.PhasePending})
	n := testNotif("n1")
	n.RunID = "run-1"
	n.TaskName = "t1"
	m.notifications.Upsert(n)
	openNotifications(&m)

	newM, _, _ := handleKeyEnterNotifications(m)
	if newM.execView == nil || newM.execView.Run.ID != "run-1" {
		t.Fatal("expected exec view for run-1")
	}
	// Closing the run returns to the page it was opened from.
	if newM.sidebar.ActivePage() != uikit.PageNotifications {
		t.Fatalf("expected to stay on the Notifications page, got %v", newM.sidebar.ActivePage())
	}
}

// ─── handleKeyEnterHeader ─────────────────────────────────────────────────────

func TestHandleKeyEnterHeader_FocusBack(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r1", TaskName: "t1"}
	ev := execlist.NewExecView(run)
	ev.HeaderFocus = execlist.HeaderFocusBack
	m.execView = &ev

	newM, _, handled := handleKeyEnterHeader(m)
	if !handled {
		t.Fatal("expected handled=true for HeaderFocusBack")
	}
	if newM.execView != nil {
		t.Fatal("expected closeExecView to clear execView")
	}
}

// ─── handleKeyEnterActionButton ───────────────────────────────────────────────

// TestHandleKeyEnterActionButton_NilClient_Actions covers the four ev.Action()
// branches that route through confirmAction → nil-client guard → nil cmd.
// Each row picks an execView state that produces a distinct Action() and
// verifies the handler still reports handled=true.
func TestHandleKeyEnterActionButton_NilClient_Actions(t *testing.T) {
	reason := model.ReasonFailed
	tests := []struct {
		name string
		make func() execlist.ExecView
	}{
		{
			"ActionStop (running, non-service)",
			func() execlist.ExecView {
				return execlist.NewExecView(&model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseRunning})
			},
		},
		{
			"ActionStopService (running service)",
			func() execlist.ExecView {
				ev := execlist.NewExecView(&model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseRunning})
				ev.TaskIsService = true
				return ev
			},
		},
		{
			"ActionRetry (ended, retryable)",
			func() execlist.ExecView {
				return execlist.NewExecView(&model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseEnded, EndReason: &reason})
			},
		},
		{
			"ActionRestartService (service stopped)",
			func() execlist.ExecView {
				ev := execlist.NewExecView(&model.Run{ID: "r1", TaskName: "t1"})
				ev.TaskIsService = true
				ev.SetServiceStopped(true)
				return ev
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newTestModel(nil)
			ev := tt.make()
			m.execView = &ev

			_, cmd, handled := handleKeyEnterActionButton(m)
			if !handled {
				t.Fatal("expected handled=true")
			}
			if cmd != nil {
				t.Fatalf("expected nil cmd (confirm dialog opens), got %v", cmd)
			}
		})
	}
}

// ─── handleKeyEnterMainPanel ──────────────────────────────────────────────────

func TestHandleKeyEnterMainPanel_HomeCursorGte0(t *testing.T) {
	m := newTestModel(nil)
	m.homeCursor = 0

	_, _, handled := handleKeyEnterMainPanel(m)
	if !handled {
		t.Fatal("expected handled=true for homeCursor>=0")
	}
}

func TestHandleKeyEnterMainPanel_RunNil(t *testing.T) {
	m := newTestModel(nil)
	m.homeCursor = -1
	// execList is empty, SelectedRun() == nil

	_, _, handled := handleKeyEnterMainPanel(m)
	if handled {
		t.Fatal("expected handled=false when no run selected")
	}
}

// ─── handleKeyS ───────────────────────────────────────────────────────────────

func TestHandleKeyS_NoExecViewReturnsFalse(t *testing.T) {
	m := newTestModel(nil)
	_, _, handled := handleKeyS(m, keyMsg("s"))
	if handled {
		t.Fatal("expected handled=false when no execView")
	}
}

// `s` stops a service straight from its task page, no run needs to be open.
// It stays a no-op where the header offers no Stop button.
func TestHandleKeyS_StopsServiceFromTaskPage(t *testing.T) {
	tasks := []model.Task{
		{Name: "web", Kind: model.KindService, ManualTrigger: true},
		{Name: "locked", Kind: model.KindService},
		{Name: "backup", Cron: "0 3 * * *", ManualTrigger: true},
	}
	for _, tt := range []struct {
		name    string
		item    int
		stopped bool
		want    bool
	}{
		{"running service", 3, false, true},
		{"stopped service", 3, true, false},
		{"locked service", 4, false, false},
		{"cron task", 5, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := newTestModel(tasks)
			selectSidebarItem(&m, tt.item)
			m.focusMainPanel()
			if tt.stopped {
				m.info.StoppedServices = map[string]bool{"web": true}
			}
			got, _, handled := handleKeyS(m, keyMsg("s"))
			assert.Equal(t, tt.want, handled)
			assert.Equal(t, tt.want, got.dialogs.Has(dlgConfirm))
			assert.Equal(t, tt.want, strings.Contains(got.buildHelpText().String(), "s stop"), "help bar lists s only when it acts")
		})
	}
}

// TestHandleKeyS_ExecViewActions exercises the three execView-present
// branches of handleKeyS — ActionStop, ActionStopService, and a non-stop
// action. Each path should report handled=true with a nil cmd because the
// action opens a confirm dialog rather than running immediately.
func TestHandleKeyS_ExecViewActions(t *testing.T) {
	reason := model.ReasonFailed
	tests := []struct {
		name string
		make func() execlist.ExecView
	}{
		{
			"ActionStop (running, non-service)",
			func() execlist.ExecView {
				return execlist.NewExecView(&model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseRunning})
			},
		},
		{
			"ActionStopService (running service)",
			func() execlist.ExecView {
				ev := execlist.NewExecView(&model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseRunning})
				ev.TaskIsService = true
				return ev
			},
		},
		{
			"non-stop action (ended, retryable)",
			func() execlist.ExecView {
				return execlist.NewExecView(&model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseEnded, EndReason: &reason})
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newTestModel(nil)
			ev := tt.make()
			m.execView = &ev

			_, cmd, handled := handleKeyS(m, keyMsg("s"))
			if !handled {
				t.Fatal("expected handled=true")
			}
			if cmd != nil {
				t.Fatalf("expected nil cmd (confirm dialog opens), got %v", cmd)
			}
		})
	}
}

// ─── handleKeyD ───────────────────────────────────────────────────────────────

func TestHandleKeyD_NoExecViewReturnsFalse(t *testing.T) {
	m := newTestModel(nil)
	_, _, handled := handleKeyD(m, keyMsg("d"))
	if handled {
		t.Fatal("expected handled=false when no execView")
	}
}

func TestHandleKeyDCapital_DeletableRun_ReturnsHandled(t *testing.T) {
	m := newTestModel(nil)
	success := model.ReasonSuccess
	ev := execlist.NewExecView(&model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseEnded, EndReason: &success})
	m.execView = &ev

	_, cmd, handled := handleKeyD(m, keyMsg("D"))
	if !handled {
		t.Fatal("expected handled=true for D on deletable run")
	}
	if cmd == nil {
		t.Fatal("expected the delete command for a deletable run")
	}
}

func TestHandleKeyDCapital_RunningRun_NoOp(t *testing.T) {
	m := newTestModel(nil)
	ev := execlist.NewExecView(&model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseRunning})
	m.execView = &ev

	_, cmd, handled := handleKeyD(m, keyMsg("D"))
	if !handled {
		t.Fatal("expected handled=true (swallowed) for D on running run")
	}
	if cmd != nil {
		t.Fatalf("expected nil cmd for non-deletable run, got %v", cmd)
	}
}

// ─── handleKeyUp ──────────────────────────────────────────────────────────────

func TestHandleKeyUp_MainPanelNoExecViewHomeNoActiveTask(t *testing.T) {
	m := newTestModel(nil)
	m.width = 120 // room for the Star button beside the title
	m.focusMainPanel()
	// PageHome, no active task, no execView

	// handleKeyUpHome: execList empty, homeCursor<0 and no fields → the Star button
	got, _, handled := handleKeyUp(m, keyMsgSpecial(tea.KeyUp))
	if !handled || !got.starFocused {
		t.Fatal("expected ↑ to focus the Star button when no fields and no exec items")
	}
}

// ─── handleKeyUpHome ──────────────────────────────────────────────────────────

func TestHandleKeyUpHome_EmptyFieldsEmptyList(t *testing.T) {
	m := newTestModel(nil)
	m.width = 120 // room for the Star button beside the title
	// No port set -> Fields() returns empty -> the Star button is the only stop.
	got, _, handled := handleKeyUpHome(m)
	if !handled || !got.starFocused {
		t.Fatal("expected ↑ to focus the Star button when no fields and empty list")
	}
}

func TestHandleKeyUpHome_HomeCursorNegativeWithFields(t *testing.T) {
	m := newTestModel(nil)
	// Set up info so Fields() returns something
	m.info.Port = 8080
	m.homeCursor = -1

	newM, cmd, handled := handleKeyUpHome(m)
	if !handled {
		t.Fatal("expected handled=true when fields exist and cursor<0")
	}
	_ = cmd
	// Should have moved cursor to last field
	if newM.homeCursor < 0 {
		t.Fatal("expected homeCursor >= 0 after pressing up")
	}
}

func TestHandleKeyUpHome_HomeCursorPositiveDecrement(t *testing.T) {
	m := newTestModel(nil)
	m.info.Port = 8080
	m.homeCursor = 1

	newM, _, handled := handleKeyUpHome(m)
	if !handled {
		t.Fatal("expected handled=true")
	}
	if newM.homeCursor != 0 {
		t.Fatalf("expected homeCursor=0, got %d", newM.homeCursor)
	}
}

// ─── handleKeyDown ────────────────────────────────────────────────────────────

func TestHandleKeyDown_MainPanelHomeCursorGte0(t *testing.T) {
	m := newTestModel(nil)
	m.focusMainPanel()
	m.homeCursor = 0
	m.info.Port = 8080

	// handleKeyDownHome: cursor at 0, fields has items
	_, _, handled := handleKeyDown(m, keyMsgSpecial(tea.KeyDown))
	if !handled {
		t.Fatal("expected handled=true")
	}
}

// ─── handleKeyDownHome ────────────────────────────────────────────────────────

func TestHandleKeyDownHome_LastFieldResetsCursor(t *testing.T) {
	m := newTestModel(nil)
	// Only FieldWebUI (no launchTicket, no password)
	m.info.Port = 8080
	// Set cursor to last field index
	m.homeCursor = 0 // WebUI is only field (index 0)

	newM, _, handled := handleKeyDownHome(m)
	if !handled {
		t.Fatal("expected handled=true")
	}
	if newM.homeCursor != -1 {
		t.Fatalf("expected homeCursor=-1 at last field, got %d", newM.homeCursor)
	}
}

// ─── handleKeyBackspace (fullscreen) ─────────────────────────────────────────

func TestHandleKeyBackspace_WithFullscreenExecView(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseRunning}
	ev := execlist.NewExecView(run)
	ev.ToggleFullscreen()
	m.execView = &ev

	newM, _, handled := handleKeyBackspace(m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	if !handled {
		t.Fatal("expected handled=true for backspace on fullscreen exec view")
	}
	if newM.execView.Fullscreen() {
		t.Fatal("expected fullscreen=false after backspace")
	}
}

// ─── handleKeyEnterHeader (FocusAction, FocusCopyField) ──────────────────────

func TestHandleKeyEnterHeader_FocusAction(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseRunning}
	ev := execlist.NewExecView(run)
	ev.HeaderFocus = execlist.HeaderFocusAction
	m.execView = &ev
	_, _, handled := handleKeyEnterHeader(m)
	if !handled {
		t.Fatal("expected handled=true for HeaderFocusAction")
	}
}

func TestHandleKeyEnterHeader_FocusCopyField(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseRunning}
	ev := execlist.NewExecView(run)
	ev.HeaderFocus = execlist.HeaderFocusStarted
	m.execView = &ev
	_, _, handled := handleKeyEnterHeader(m)
	if !handled {
		t.Fatal("expected handled=true for HeaderFocusStarted (copy field)")
	}
}

// ─── handleKeyR (notifications expanded, R key, execView retry/restart) ───────

func TestHandleKeyR_NotificationsExpanded(t *testing.T) {
	m := newTestModel(nil)
	m.notifications.Upsert(server.NotificationDTO{ID: "n1", Severity: "error", Count: 1, Title: "t"})
	openNotifications(&m)
	_, _, handled := handleKeyR(m, tea.KeyPressMsg{Code: 'r', Text: "r"})
	if !handled {
		t.Fatal("expected handled=true when notifications expanded")
	}
}

func TestHandleKeyR_CapitalRReloadsConfig(t *testing.T) {
	m := newTestModel(nil)
	_, _, handled := handleKeyR(m, tea.KeyPressMsg{Code: 'R', Text: "R"})
	if !handled {
		t.Fatal("expected capital R to be handled (triggers config reload)")
	}
}

func TestHandleKeyR_WithExecViewRetry(t *testing.T) {
	m := newTestModel(nil)
	reason := model.ReasonFailed
	run := &model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseEnded, EndReason: &reason}
	ev := execlist.NewExecView(run)
	m.execView = &ev
	_, _, handled := handleKeyRExecView(m)
	if !handled {
		t.Fatal("expected handled=true for execView with retry action")
	}
}

// ─── handleKeyUp/Down (notifications) ────────────────────────────────────────

func TestHandleKeyUp_NotificationsScrollable(t *testing.T) {
	m := newTestModel(nil)
	for i := 0; i < 5; i++ {
		m.notifications.Upsert(server.NotificationDTO{
			ID:       "n" + string(rune('0'+i)),
			Severity: "error",
			Count:    1,
			Title:    "x",
		})
	}
	openNotifications(&m)
	_, _, handled := handleKeyUp(m, tea.KeyPressMsg{Code: tea.KeyUp})
	if !handled {
		t.Fatal("expected handled=true when notifications expanded and can scroll")
	}
}

func TestHandleKeyDown_NotificationsScrollable(t *testing.T) {
	m := newTestModel(nil)
	for i := 0; i < 5; i++ {
		m.notifications.Upsert(server.NotificationDTO{
			ID:       "n" + string(rune('0'+i)),
			Severity: "error",
			Count:    1,
			Title:    "x",
		})
	}
	openNotifications(&m)
	_, _, handled := handleKeyDown(m, tea.KeyPressMsg{Code: tea.KeyDown})
	if !handled {
		t.Fatal("expected handled=true when notifications expanded")
	}
}

// ─── handleKeyHelp ──────────────────────────────────────────────────────────

func TestHandleKeyHelp_OpensOverlay(t *testing.T) {
	m := newTestModel(nil)

	updated, _ := m.handleKey(keyMsg("?"))
	got, ok := updated.(Model)
	if !ok {
		t.Fatal("expected Model")
	}
	if !got.dialogs.Has(dlgHelp) {
		t.Fatal("expected '?' to open the help overlay")
	}
}

func TestHandleKeyHelp_SecondQuestionMarkCloses(t *testing.T) {
	m := newTestModel(nil)
	m.dialogs.Show(dlgHelp, &HelpDialog{})

	updated, _ := m.Update(keyMsg("?"))
	got, ok := updated.(Model)
	if !ok {
		t.Fatal("expected Model")
	}
	if got.dialogs.Has(dlgHelp) {
		t.Fatal("expected '?' to close an open help overlay")
	}
}

func TestHandleKeyHelp_CtrlCEscalatesToQuitConfirm(t *testing.T) {
	m := newTestModel(nil)
	m.daemon = DaemonOwned
	m.dialogs.Show(dlgHelp, &HelpDialog{})

	updated, cmd := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	got, ok := updated.(Model)
	if !ok {
		t.Fatal("expected Model")
	}
	got, _ = runQuit(t, got, cmd)
	if got.dialogs.Has(dlgHelp) {
		t.Fatal("expected ctrl+c to dismiss the help overlay")
	}
	if !got.dialogs.Has(dlgConfirm) {
		t.Fatal("expected ctrl+c to open the quit confirm")
	}
}

func TestInterceptHelpDialog_ScrollKeyConsumedAndStaysOpen(t *testing.T) {
	m := newTestModel(nil)
	m.dialogs.Show(dlgHelp, &HelpDialog{})

	got, _, intercepted := m.interceptActiveDialog(keyMsgSpecial(tea.KeyDown))
	if !intercepted {
		t.Fatal("expected arrow-down to be consumed by the modal help overlay")
	}
	gotModel := got.(Model)
	if !gotModel.dialogs.Has(dlgHelp) {
		t.Fatal("expected help overlay to remain open")
	}
}

func TestInterceptHelpDialog_CloseKeysIntercept(t *testing.T) {
	closeKeys := []tea.Msg{
		keyMsg("?"),
		keyMsgSpecial(tea.KeyEsc),
		keyMsgSpecial(tea.KeyEnter),
		keyMsg("q"),
	}
	for _, key := range closeKeys {
		m := newTestModel(nil)
		m.dialogs.Show(dlgHelp, &HelpDialog{})

		got, _, intercepted := m.interceptActiveDialog(key)
		if !intercepted {
			t.Fatalf("expected close key %v to be intercepted", key)
		}
		gotModel := got.(Model)
		if gotModel.dialogs.Has(dlgHelp) {
			t.Fatalf("expected help overlay dismissed after close key %v", key)
		}
	}
}

// ─── handleKeyQuit ───────────────────────────────────────────────────────────

func TestHandleKeyQuit_StartsQuitFlow(t *testing.T) {
	m := newTestModel(nil)
	m.daemon = DaemonOwned
	newM, cmd, handled := handleKeyQuit(m, keyMsg("q"))
	if !handled {
		t.Fatal("expected handled=true")
	}
	// The dummy client can't answer the busy-task lookup, so it asks.
	if newM, _ = runQuit(t, newM, cmd); !newM.dialogs.Has(dlgConfirm) {
		t.Fatal("expected a confirm dialog to be queued")
	}
}

// ─── delegateToExecList ──────────────────────────────────────────────────────

func TestDelegateToExecList_EmptyListReturnsEmptyCmds(t *testing.T) {
	m := newTestModel(nil)
	cmds := delegateToExecList(&m, keyMsgSpecial(tea.KeyDown))
	// Empty exec list → no fetch cmd, possibly no update cmd.
	for _, c := range cmds {
		if c == nil {
			t.Fatal("delegateToExecList must not return nil entries in cmds slice")
		}
	}
}

// ─── handleKey (global handler dispatch + unknown key) ───────────────────────

// TestHandleKey_UnknownKeyDelegates verifies that a key not in
// globalKeyHandlers falls through to delegateKeyToFocusedView.
func TestHandleKey_UnknownKeyDelegates(t *testing.T) {
	m := newTestModel(nil)
	// "x" is not in globalKeyHandlers; expect delegation to sub-component.
	newM, _ := m.handleKey(keyMsg("x"))
	if _, ok := newM.(Model); !ok {
		t.Fatalf("expected Model return, got %T", newM)
	}
}

// TestHandleKey_GlobalHandledKey verifies a global key (q) takes the
// `handled=true` branch and returns early.
func TestHandleKey_GlobalHandledKey(t *testing.T) {
	m := newTestModel(nil)
	m.daemon = DaemonOwned
	newM, cmd := m.handleKey(keyMsg("q"))
	got, ok := newM.(Model)
	if !ok {
		t.Fatalf("expected Model return, got %T", newM)
	}
	got, _ = runQuit(t, got, cmd)
	if !got.dialogs.Has(dlgConfirm) {
		t.Fatal("expected quit dialog after pressing q")
	}
}

// ─── delegateKeyToFocusedView paths ───────────────────────────────────────────

// TestDelegateKeyToFocusedView_ExecViewMainPanel covers the execView-with-main-
// panel branch. With no log lines loaded, maybeLoadOlderLogs returns nil.
func TestDelegateKeyToFocusedView_ExecViewMainPanel(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r-1234567890", TaskName: "t1", Status: model.PhaseRunning}
	ev := execlist.NewExecView(run)
	ev.SetFocused(true)
	m.execView = &ev
	m.focusMainPanel()

	newM, _ := m.delegateKeyToFocusedView(keyMsgSpecial(tea.KeyDown))
	if _, ok := newM.(Model); !ok {
		t.Fatalf("expected Model, got %T", newM)
	}
}

// TestDelegateKeyToFocusedView_SidebarBranch covers the panelFocus==Sidebar
// branch which forwards through sidebar.Update + applySidebarSelectionChange.
func TestDelegateKeyToFocusedView_SidebarBranch(t *testing.T) {
	tasks := []model.Task{{Name: "backup"}}
	m := newTestModel(tasks)
	// Default focus is Sidebar.
	newM, _ := m.delegateKeyToFocusedView(keyMsg("j"))
	if _, ok := newM.(Model); !ok {
		t.Fatalf("expected Model, got %T", newM)
	}
}

// TestDelegateKeyToFocusedView_InfoPage covers the info-page branch.
func TestDelegateKeyToFocusedView_InfoPage(t *testing.T) {
	tasks := []model.Task{{Name: "t1"}}
	m := newTestModel(tasks)
	selectSidebarItem(&m, 4) // Info
	m.focusMainPanel()
	newM, _ := m.delegateKeyToFocusedView(keyMsgSpecial(tea.KeyDown))
	if _, ok := newM.(Model); !ok {
		t.Fatalf("expected Model, got %T", newM)
	}
}

// TestDelegateKeyToFocusedView_DebugPage covers the debug-page branch.
func TestDelegateKeyToFocusedView_DebugPage(t *testing.T) {
	tasks := []model.Task{{Name: "t1"}}
	m := newTestModel(tasks)
	openDebug(&m)
	m.focusMainPanel()
	newM, _ := m.delegateKeyToFocusedView(keyMsgSpecial(tea.KeyDown))
	if _, ok := newM.(Model); !ok {
		t.Fatalf("expected Model, got %T", newM)
	}
}

// TestDelegateKeyToFocusedView_MainPanelHomeDelegatesToExecList covers the
// fall-through branch that delegates to the exec list.
func TestDelegateKeyToFocusedView_MainPanelHomeDelegatesToExecList(t *testing.T) {
	m := newTestModel(nil)
	m.focusMainPanel()
	m.homeCursor = -1 // ensure delegateToExecList branch
	newM, _ := m.delegateKeyToFocusedView(keyMsgSpecial(tea.KeyDown))
	if _, ok := newM.(Model); !ok {
		t.Fatalf("expected Model, got %T", newM)
	}
}

// ─── handleKeyEsc additional branches ─────────────────────────────────────────

// TestHandleKeyEsc_FullscreenExecViewExitsFullscreen covers the
// `execView.Fullscreen()==true` branch.
func TestHandleKeyEsc_FullscreenExecViewExitsFullscreen(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r-1234567890", TaskName: "t1"}
	ev := execlist.NewExecView(run)
	ev.ToggleFullscreen()
	m.execView = &ev

	newM, _, handled := handleKeyEsc(m, keyMsgSpecial(tea.KeyEsc))
	if !handled {
		t.Fatal("expected handled=true for esc on fullscreen exec view")
	}
	if newM.execView.Fullscreen() {
		t.Fatal("expected fullscreen=false after esc")
	}
}

// ─── handleKeyLeft additional branches ──────────────────────────────────────

// TestHandleKeyLeft_ExecViewFullscreenReturnsFalse covers the fullscreen
// branch where Left is delegated to scroll panning.
func TestHandleKeyLeft_ExecViewFullscreenReturnsFalse(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r-1234567890", TaskName: "t1"}
	ev := execlist.NewExecView(run)
	ev.ToggleFullscreen()
	m.execView = &ev

	_, _, handled := handleKeyLeft(m, keyMsgSpecial(tea.KeyLeft))
	if handled {
		t.Fatal("expected handled=false for left on fullscreen exec view")
	}
}

// TestHandleKeyLeft_ExecViewNotAtLeftEdge covers the not-at-left-edge branch.
func TestHandleKeyLeft_ExecViewNotAtLeftEdge(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r-1234567890", TaskName: "t1"}
	ev := execlist.NewExecView(run)
	ev.HeaderFocus = execlist.HeaderFocusID // not a left-edge focus
	m.execView = &ev

	_, _, handled := handleKeyLeft(m, keyMsgSpecial(tea.KeyLeft))
	if handled {
		t.Fatal("expected handled=false when not at left edge")
	}
}

// TestHandleKeyLeftNoExecView_DebugWithHScroll covers the
// debug-page-with-hscroll>0 branch which yields handled=false.
func TestHandleKeyLeftNoExecView_DebugWithHScroll(t *testing.T) {
	tasks := []model.Task{{Name: "t1"}}
	m := newTestModel(tasks)
	openDebug(&m)
	m.focusMainPanel()
	m.debugView.pane.HScroll = 5

	_, _, handled := handleKeyLeftNoExecView(m)
	if handled {
		t.Fatal("expected handled=false when on Debug page with HScroll>0")
	}
}

// ─── handleKeyEnter additional branches ─────────────────────────────────────

// TestHandleKeyEnter_NotificationsPage covers the notifications
// branch.
func TestHandleKeyEnter_NotificationsPage(t *testing.T) {
	m := newTestModel(nil)
	openNotifications(&m)
	_, _, handled := handleKeyEnter(m, keyMsgSpecial(tea.KeyEnter))
	if !handled {
		t.Fatal("expected handled=true on notifications branch")
	}
}

// TestHandleKeyEnter_ExecViewHeaderFocus covers the execView with
// HeaderFocus != None branch.
func TestHandleKeyEnter_ExecViewHeaderFocus(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r-1234567890", TaskName: "t1"}
	ev := execlist.NewExecView(run)
	ev.HeaderFocus = execlist.HeaderFocusBack
	m.execView = &ev
	m.focusMainPanel()

	_, _, handled := handleKeyEnter(m, keyMsgSpecial(tea.KeyEnter))
	if !handled {
		t.Fatal("expected handled=true for execView header focus")
	}
}

// TestHandleKeyEnter_BareNoOp covers the final fall-through (handled=false).
func TestHandleKeyEnter_BareNoOp(t *testing.T) {
	m := newTestModel(nil)
	// default: sidebar focus, no execView, no notifications expanded
	_, _, handled := handleKeyEnter(m, keyMsgSpecial(tea.KeyEnter))
	if handled {
		t.Fatal("expected handled=false in default sidebar/no-execView state")
	}
}

// ─── handleKeyEnterHeader: HeaderFocusDuration ────────────────────────────────

func TestHandleKeyEnterHeader_FocusDuration(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r-1234567890", TaskName: "t1", Status: model.PhaseRunning}
	ev := execlist.NewExecView(run)
	ev.HeaderFocus = execlist.HeaderFocusDuration
	m.execView = &ev
	_, _, handled := handleKeyEnterHeader(m)
	if !handled {
		t.Fatal("expected handled=true for HeaderFocusDuration (copy field)")
	}
}

// TestHandleKeyEnterHeader_FocusNone covers the default branch — handled=true
// with nil cmd.
func TestHandleKeyEnterHeader_FocusNone(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r-1234567890", TaskName: "t1"}
	ev := execlist.NewExecView(run)
	ev.HeaderFocus = execlist.HeaderFocusNone
	m.execView = &ev
	_, _, handled := handleKeyEnterHeader(m)
	if !handled {
		t.Fatal("expected handled=true for default HeaderFocus")
	}
}

// ─── handleKeyEnterHeader: Delete button ─────────────────────────────────────

// Enter on a focused Delete button deletes the run, failed runs included (#298).
func TestHandleKeyEnterHeader_Delete(t *testing.T) {
	m := newTestModel(nil)
	ev := execlist.NewExecView(&model.Run{
		ID:        "r-1234567890",
		TaskName:  "t1",
		Status:    model.PhaseEnded,
		EndReason: model.EndReasonPtr(model.ReasonFailed),
	})
	ev.HeaderFocus = execlist.HeaderFocusDelete
	m.execView = &ev
	_, cmd, handled := handleKeyEnterHeader(m)
	if !handled || cmd == nil {
		t.Fatalf("expected a delete command, got handled=%v cmd=%v", handled, cmd)
	}
}

// ─── handleKeyR: cron task path (no execView) ────────────────────────────────

func TestHandleKeyR_CronTaskTriggers(t *testing.T) {
	tasks := []model.Task{{Name: "backup"}}
	m := newTestModel(tasks)
	selectSidebarItem(&m, 3)
	_, _, handled := handleKeyR(m, keyMsg("r"))
	if !handled {
		t.Fatal("expected handled=true for r on cron task")
	}
}

// ─── handleKeyRExecView: ActionRestartService and default branches ──────────

func TestHandleKeyRExecView_RestartService(t *testing.T) {
	m := newTestModel(nil)
	ev := execlist.NewExecView(&model.Run{ID: "r-1234567890", TaskName: "t1"})
	ev.TaskIsService = true
	ev.SetServiceStopped(true)
	m.execView = &ev

	_, _, handled := handleKeyRExecView(m)
	if !handled {
		t.Fatal("expected handled=true for restart-service action")
	}
}

func TestHandleKeyRExecView_DefaultAction(t *testing.T) {
	m := newTestModel(nil)
	// Pending status produces an action like ActionStop or none; in any case
	// the default branch returns handled=true with nil cmd.
	ev := execlist.NewExecView(&model.Run{ID: "r-1234567890", TaskName: "t1", Status: model.PhasePending})
	m.execView = &ev
	_, _, handled := handleKeyRExecView(m)
	if !handled {
		t.Fatal("expected handled=true for default exec view r")
	}
}

// ─── handleKeyD: fullscreen branch ───────────────────────────────────────────

func TestHandleKeyD_FullscreenReturnsFalse(t *testing.T) {
	m := newTestModel(nil)
	ev := execlist.NewExecView(&model.Run{ID: "r-1234567890", TaskName: "t1"})
	ev.ToggleFullscreen()
	m.execView = &ev
	_, _, handled := handleKeyD(m, keyMsg("d"))
	if handled {
		t.Fatal("expected handled=false on fullscreen exec view")
	}
}

// TestHandleKeyD_LowerCaseDDownload covers the lowercase-d download branch.
func TestHandleKeyD_LowerCaseDDownload(t *testing.T) {
	m := newTestModel(nil)
	m.launchTicketFunc = func() (string, error) { return "tkt", nil }
	ev := execlist.NewExecView(&model.Run{ID: "r-1234567890", TaskName: "t1"})
	m.execView = &ev

	_, cmd, handled := handleKeyD(m, keyMsg("d"))
	if !handled {
		t.Fatal("expected handled=true for lowercase d")
	}
	if cmd == nil {
		t.Fatal("expected non-nil download cmd")
	}
}

// ─── handleKeyDown additional branches ───────────────────────────────────────

// TestHandleKeyDown_NoCursorReturnsFalse covers the no-homeCursor branch off
// the dashboard: the run list handles ↓ itself.
func TestHandleKeyDown_NoCursorReturnsFalse(t *testing.T) {
	m := newTestModel(nil)
	selectSidebarItem(&m, 1) // Runs
	m.focusMainPanel()
	m.homeCursor = -1
	_, _, handled := handleKeyDown(m, keyMsgSpecial(tea.KeyDown))
	if handled {
		t.Fatal("expected handled=false when homeCursor=-1")
	}
}

// ─── handleKeyDownHome (cursor < last field) ─────────────────────────────────

func TestHandleKeyDownHome_IncrementsWithinFields(t *testing.T) {
	m := newTestModel(nil)
	m.info.Port = 8181
	m.info.PasswordEphemeral = true
	m.info.Password = "swordfish"
	// Fields: [FieldWebUI(0), FieldPassword(1)] (no launch ticket)
	m.homeCursor = 0

	newM, _, handled := handleKeyDownHome(m)
	if !handled {
		t.Fatal("expected handled=true")
	}
	if newM.homeCursor != 1 {
		t.Fatalf("expected homeCursor=1 after increment, got %d", newM.homeCursor)
	}
}

// ─── handleKeyUp additional branches ─────────────────────────────────────────

// TestHandleKeyUp_NotificationsBoundaryFlash covers the BumpBoundaryFlash
// branch where MoveCursor(-1) fails at the top boundary.
func TestHandleKeyUp_NotificationsBoundaryFlash(t *testing.T) {
	m := newTestModel(nil)
	m.notifications.Upsert(server.NotificationDTO{ID: "n1", Severity: "info", Count: 1, Title: "x"})
	openNotifications(&m)
	// Cursor at 0 already; up should hit boundary.
	_, cmd, handled := handleKeyUp(m, keyMsgSpecial(tea.KeyUp))
	if !handled {
		t.Fatal("expected handled=true")
	}
	if cmd == nil {
		t.Fatal("expected non-nil cmd (ScheduleFlashClear)")
	}
}

// TestHandleKeyDown_NotificationsBoundaryFlash mirrors the same for down.
func TestHandleKeyDown_NotificationsBoundaryFlash(t *testing.T) {
	m := newTestModel(nil)
	m.notifications.Upsert(server.NotificationDTO{ID: "n1", Severity: "info", Count: 1, Title: "x"})
	openNotifications(&m)
	// Cursor at 0 on a single-item panel: down hits boundary immediately.
	_, cmd, handled := handleKeyDown(m, keyMsgSpecial(tea.KeyDown))
	if !handled {
		t.Fatal("expected handled=true")
	}
	if cmd == nil {
		t.Fatal("expected non-nil cmd (ScheduleFlashClear)")
	}
}

// ─── handleKeyUpHome (cursor at top, no items) ───────────────────────────────

// TestHandleKeyUpHome_CursorTopBoundary covers ↑ from the first field: the Star
// button on the title row takes focus, Enter opens the repo, ↓ comes back.
func TestHandleKeyUpHome_CursorTopBoundary(t *testing.T) {
	m := newTestModel(nil)
	m.width = 120 // room for the Star button beside the title
	m.info.Port = 8181
	m.info.PasswordEphemeral = true
	m.info.Password = "swordfish"
	m.homeCursor = 0 // already at top
	newM, _, handled := handleKeyUpHome(m)
	if !handled || !newM.starFocused || newM.homeCursor != -1 {
		t.Fatalf("expected the Star button focused, got starFocused=%v homeCursor=%d", newM.starFocused, newM.homeCursor)
	}
	if !strings.Contains(newM.buildMainHelpText().String(), "star on GitHub") {
		t.Fatal("expected the help bar to name the Star action")
	}

	// Another ↑ stays put.
	if again, _, handled := handleKeyUpHome(newM); !handled || !again.starFocused {
		t.Fatal("expected ↑ on the Star button to be swallowed")
	}

	_, cmd, handled := handleKeyEnterMainPanel(newM)
	if !handled || cmd == nil {
		t.Fatal("expected Enter on the Star button to open the repo")
	}

	down, _, handled := handleKeyDown(newM, keyMsgSpecial(tea.KeyDown))
	if !handled || down.starFocused || down.homeCursor != 0 {
		t.Fatalf("expected ↓ back to the first field, got starFocused=%v homeCursor=%d", down.starFocused, down.homeCursor)
	}
}

// TestHandleKey_ExtraCmdWithUnhandled covers the `extraCmd != nil && !handled`
// branch in handleKey. Only handleKeyEnter takes this path (Sidebar focus with
// an open fullscreen exec view: closeExecView() shifts the mouse state and
// returns a non-nil EnableMouseAllMotion cmd alongside handled=false so the
// sidebar can also react to Enter).
func TestHandleKey_ExtraCmdWithUnhandled(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r-1", TaskName: "t1", Status: model.PhaseRunning}
	ev := execlist.NewExecView(run)
	m.execView = &ev
	// Toggle fullscreen + sync mouse state so the dialog manager records
	// mouseDisabled=true; the subsequent closeExecView then emits a non-nil
	// EnableMouseAllMotion cmd, satisfying `extraCmd != nil`.
	m.execView.ToggleFullscreen()
	if cmd := m.syncMouseState(); cmd != nil {
		_ = cmd()
	}
	m.panelFocus = uikit.PanelSidebar

	newM, cmd := m.handleKey(keyMsgSpecial(tea.KeyEnter))
	got, ok := newM.(Model)
	if !ok {
		t.Fatalf("expected Model, got %T", newM)
	}
	if got.execView != nil {
		t.Fatal("expected execView cleared via closeExecView path")
	}
	if cmd == nil {
		t.Fatal("expected non-nil cmd from extraCmd batch (mouse re-enable)")
	}
}

// ─── canOpenLogSearch / openLogSearch / handleLogSearchKey / handleLogSearchSelect

func TestCanOpenLogSearch_NoClient(t *testing.T) {
	m := newTestModel(nil)
	if m.canOpenLogSearch() {
		t.Fatal("expected false when client is nil")
	}
}

func TestCanOpenLogSearch_ExecViewRun(t *testing.T) {
	m := newTestModel(nil)
	ev := execlist.NewExecView(&model.Run{ID: "r1", TaskName: "t1"})
	m.execView = &ev
	if !m.canOpenLogSearch() {
		t.Fatal("expected true when execView has a run")
	}
}

func TestCanOpenLogSearch_SidebarTask(t *testing.T) {
	tasks := []model.Task{{Name: "alpha"}}
	m := newTestModel(tasks)
	selectSidebarItem(&m, 3)
	if m.sidebar.ActiveTask() == "" {
		t.Fatal("precondition: sidebar should report active task")
	}
	if !m.canOpenLogSearch() {
		t.Fatal("expected true when sidebar has active task")
	}
}

func TestCanOpenLogSearch_NoSelection(t *testing.T) {
	m := newTestModel(nil)
	if m.canOpenLogSearch() {
		t.Fatal("expected false with no execView and no task selection")
	}
}

func TestOpenLogSearch_FromExecView(t *testing.T) {
	m := newTestModel(nil)
	ev := execlist.NewExecView(&model.Run{ID: "r1", TaskName: "task-x"})
	m.execView = &ev

	newM, cmd := m.openLogSearch()
	if cmd != nil {
		t.Fatal("expected no cmd from openLogSearch")
	}
	got := newM.(Model)
	if got.logSearch == nil {
		t.Fatal("expected logSearch overlay attached")
	}
	if view := got.logSearch.View(80, 24); !strings.Contains(view, "Search logs for task-x") {
		t.Fatalf("expected scoped to task-x, got %q", view)
	}
}

func TestOpenLogSearch_FromSidebar(t *testing.T) {
	tasks := []model.Task{{Name: "alpha"}}
	m := newTestModel(tasks)
	selectSidebarItem(&m, 3)

	newM, _ := m.openLogSearch()
	got := newM.(Model)
	if got.logSearch == nil || !strings.Contains(got.logSearch.View(80, 24), "Search logs for alpha") {
		t.Fatalf("expected overlay scoped to alpha, got %#v", got.logSearch)
	}
}

func TestOpenLogSearch_NoTask_NoOverlay(t *testing.T) {
	m := newTestModel(nil)
	newM, cmd := m.openLogSearch()
	if cmd != nil {
		t.Fatal("expected no cmd when no task")
	}
	got := newM.(Model)
	if got.logSearch != nil {
		t.Fatal("expected no overlay attached when no task is selected")
	}
}

func TestHandleLogSearchKey_EscClosesOverlay(t *testing.T) {
	m := newTestModel(nil)
	ls := logsearch.New(m.streams.client, "task-x")
	m.logSearch = &ls

	newM, cmd := m.handleLogSearchKey(keyMsgSpecial(tea.KeyEsc))
	if cmd != nil {
		t.Fatal("expected no cmd on esc")
	}
	got := newM.(Model)
	if got.logSearch != nil {
		t.Fatal("expected logSearch cleared on esc")
	}
}

func TestHandleLogSearchKey_ForwardsKey(t *testing.T) {
	m := newTestModel(nil)
	ls := logsearch.New(m.streams.client, "task-x")
	m.logSearch = &ls

	// Tab toggles regex inside the overlay, which its mode line shows.
	newM, _ := m.handleLogSearchKey(tea.KeyPressMsg{Code: tea.KeyTab})
	got := newM.(Model)
	if got.logSearch == nil {
		t.Fatal("overlay should still be attached after Tab")
	}
	if !strings.Contains(got.logSearch.View(80, 24), "(regex") {
		t.Fatal("expected regex toggled on after Tab")
	}
}

// The overlay's search runs as an async command; its result message must reach
// the overlay through Model.Update, not just key presses, or "Searching…" never
// clears.
func TestUpdate_RoutesSearchResultToOverlay(t *testing.T) {
	m := newTestModel(nil)
	ls := logsearch.New(m.streams.client, "task-x")
	m.logSearch = &ls

	newM, _ := m.handleLogSearchKey(keyMsg("x"))
	newM, cmd := newM.(Model).handleLogSearchKey(keyMsgSpecial(tea.KeyEnter))
	got := newM.(Model)
	if cmd == nil || !strings.Contains(got.logSearch.View(80, 24), "Searching…") {
		t.Fatal("expected an in-flight search after Enter")
	}

	// The dummy client points at a dead port, so the result is an error; any
	// result clears the loading state.
	newM, _ = got.Update(cmd())
	if strings.Contains(newM.(Model).logSearch.View(80, 24), "Searching…") {
		t.Fatal("search result never reached the overlay")
	}
}

func TestHandleLogSearchSelect_OpensRunWhenNotAlreadyOpen(t *testing.T) {
	m := newTestModel(nil)
	ls := logsearch.New(m.streams.client, "task-x")
	m.logSearch = &ls

	newM, cmd := m.handleLogSearchSelect(logsearch.SelectMsg{TaskName: "task-x", RunID: "r-other", Line: 42})
	got := newM.(Model)
	if got.logSearch != nil {
		t.Fatal("expected overlay cleared")
	}
	if got.pendingHighlight != 42 {
		t.Fatalf("pendingHighlight: got %d want 42", got.pendingHighlight)
	}
	if cmd == nil {
		t.Fatal("expected openRunByID cmd")
	}
}

func TestHandleLogSearchSelect_JumpsInPlaceIfSameRunOpen(t *testing.T) {
	m := newTestModel(nil)
	ls := logsearch.New(m.streams.client, "task-x")
	m.logSearch = &ls
	ev := execlist.NewExecView(&model.Run{ID: "r-here", TaskName: "task-x"})
	for n := range int64(10) {
		ev.Pane.AppendLogLine(n, "stdout", "line", 0)
	}
	m.execView = &ev

	newM, cmd := m.handleLogSearchSelect(logsearch.SelectMsg{TaskName: "task-x", RunID: "r-here", Line: 7})
	if cmd != nil {
		t.Fatal("expected no cmd when run is already open")
	}
	got := newM.(Model)
	if got.logSearch != nil {
		t.Fatal("expected overlay cleared")
	}
	if got.pendingHighlight != 0 {
		t.Fatalf("pendingHighlight should be cleared after in-place jump, got %d", got.pendingHighlight)
	}
	if got.execView.Pane.HighlightLine != 7 {
		t.Fatalf("expected pane highlight line to be 7, got %d", got.execView.Pane.HighlightLine)
	}
}

// openDebug opens the Debug page with its key, as the operator does.
func openDebug(m *Model) {
	got, _, _ := handleKeyDebug(*m, keyMsg("`"))
	*m = got
}

// The Debug page keeps out of the sidebar until its key opens it; the key then
// shows its entry and, pressed again, goes back to where it came from.
func TestHandleKeyDebug_TogglesTheHiddenPage(t *testing.T) {
	m := newTestModel([]model.Task{{Name: "t1"}})
	m.handleWindowSize(tea.WindowSizeMsg{Width: 120, Height: 30})
	if strings.Contains(ansi.Strip(m.sidebar.View()), "Debug") {
		t.Fatal("Debug should not be in the sidebar until opened")
	}
	selectSidebarItem(&m, 1) // Runs
	openDebug(&m)
	if m.sidebar.ActivePage() != uikit.PageDebug {
		t.Fatalf("expected PageDebug, got %v", m.sidebar.ActivePage())
	}
	if !strings.Contains(ansi.Strip(m.sidebar.View()), "Debug") {
		t.Fatal("an opened Debug page shows its sidebar entry")
	}
	openDebug(&m)
	if m.sidebar.ActivePage() != uikit.PageRuns {
		t.Fatalf("pressing it again goes back to Runs, got %v", m.sidebar.ActivePage())
	}
}
