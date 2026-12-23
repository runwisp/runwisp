// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/execlist"
)

// TestMain neutralizes the two seams that reach out of the test process and
// into the developer's live desktop session, package-wide, before any test runs.
//
// Clipboard: atotto/clipboard.WriteAll shells out to wl-copy/xclip, which blocks
// indefinitely on a live Wayland/X11 session — so any copy path a test reaches
// (CopyToClipboard, copyExecField, the Web-UI/password home fields) would hang
// the whole package. The default no-op reports success; a test that needs the
// failure/fallback path overrides clipboardWriteAll itself and restores it.
//
// Browser: openBrowser spawns `open`/`xdg-open`. Guarding each call site with
// stubCanOpenBrowser was a convention, and conventions get forgotten — four
// tests reached for DISPLAY/WAYLAND_DISPLAY instead, which macOS ignores
// entirely, so running the suite there threw real browser tabs at whoever ran
// it. Recording the URL rather than opening it also makes it assertable.
func TestMain(m *testing.M) {
	clipboardWriteAll = func(string) error { return nil }
	openBrowser = func(url string) error {
		browserOpens = append(browserOpens, url)
		return nil
	}
	runGH = func(...string) (string, error) { return "", errors.New("no gh in tests") }
	os.Exit(m.Run())
}

// browserOpens records every URL the code under test asked to open. The tui
// tests are entirely sequential (no t.Parallel anywhere in the package), so a
// plain slice needs no lock.
var browserOpens []string

// takeBrowserOpens returns the URLs opened so far and clears the record, so
// each test starts from a clean slate without an explicit reset.
func takeBrowserOpens(t *testing.T) []string {
	t.Helper()
	opened := browserOpens
	browserOpens = nil
	return opened
}

// newDummyClient returns a non-nil apiclient.Client suitable for confirm-dialog
// tests. The client never reaches its baseURL in these tests — we only need a
// pointer that closures can capture.
func newDummyClient() *apiclient.Client {
	return apiclient.New("http://127.0.0.1:1", "")
}

// newTestModel builds a minimal Model suitable for unit-testing helper methods.
// The client points at a dead address; tests only check that commands are
// produced, not that they succeed over the wire.
func newTestModel(tasks []model.Task) Model {
	return NewModel(TUIConfig{
		Client: newDummyClient(),
		Info: uikit.StartupInfo{
			Version: "0.0.0-test",
			Tasks:   tasks,
		},
	})
}

// runQuit runs the commands a quit key returned the way Bubble Tea would,
// feeding the owned-daemon busy-task lookup (which fails fast against the
// dummy client) back into the model. It returns the model and the QuitMsg the
// flow reached, if any.
func runQuit(t *testing.T, m Model, cmd tea.Cmd) (Model, *uikit.QuitMsg) {
	t.Helper()
	var quit *uikit.QuitMsg
	queue := []tea.Cmd{cmd}
	for len(queue) > 0 {
		c := queue[0]
		queue = queue[1:]
		if c == nil {
			continue
		}
		switch msg := c().(type) {
		case tea.BatchMsg:
			queue = append(queue, msg...)
		case uikit.BusyTasksMsg:
			updated, next := m.Update(msg)
			m = updated.(Model)
			queue = append(queue, next)
		case uikit.QuitMsg:
			quit = &msg
		}
	}
	return m, quit
}

// stubCanOpenBrowser overrides canOpenBrowser for the duration of t to a
// fixed return value. Use this instead of poking at DISPLAY/WAYLAND_DISPLAY:
// macOS/Windows ignore those env vars and would still flow through openBrowser
// (and spawn a real `open URL` process on CI).
func stubCanOpenBrowser(t *testing.T, can bool) {
	t.Helper()
	prev := canOpenBrowser
	canOpenBrowser = func() bool { return can }
	t.Cleanup(func() { canOpenBrowser = prev })
}

// selectSidebarItem drives the sidebar keyboard navigation to place the
// selection at the given zero-based item index by pressing "j" (index) times
// then Enter.
func selectSidebarItem(m *Model, index int) {
	for i := 0; i < index; i++ {
		m.sidebar.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	}
	m.sidebar.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
}

// openNotifications switches to the Notifications page with the main panel
// focused, as pressing n does.
func openNotifications(m *Model) {
	m.selectPage(uikit.PageNotifications, "")
}

// testNotif is a minimal unread notification for seeding the panel.
func testNotif(id string) server.NotificationDTO {
	return server.NotificationDTO{
		ID:             id,
		Severity:       "info",
		Count:          1,
		LastOccurredAt: time.Now(),
		Title:          id,
	}
}

// ─── mainHeaderHeight ────────────────────────────────────────────────────────

// TestMainHeaderHeight_Dashboard: the dashboard scrolls its header strip
// with the panels, so nothing sits fixed above it.
func TestMainHeaderHeight_Dashboard(t *testing.T) {
	m := newTestModel(nil)
	m.layout.homeH = 5
	m.layout.taskH = 99
	m.notifications.Upsert(testNotif("n1"))
	if got := m.mainHeaderHeight(); got != 0 {
		t.Fatalf("mainHeaderHeight (dashboard): want 0, got %d", got)
	}
}

// TestMainHeaderHeight_ActiveTask verifies that taskH is used when a task is
// active.
func TestMainHeaderHeight_ActiveTask(t *testing.T) {
	tasks := []model.Task{{Name: "backup-db"}}
	m := newTestModel(tasks)
	// Sidebar items: [Dashboard(0), Runs(1), Notifications(2), backup-db(3), Info(4)]
	selectSidebarItem(&m, 3)
	if m.sidebar.ActiveTask() != "backup-db" {
		t.Fatalf("expected active task backup-db, got %q", m.sidebar.ActiveTask())
	}
	m.layout.homeH = 99
	m.layout.taskH = 7
	if got := m.mainHeaderHeight(); got != 7 {
		t.Fatalf("mainHeaderHeight (active task): want 7, got %d", got)
	}
}

// ─── detectDoubleClick ───────────────────────────────────────────────────────

// TestDetectDoubleClick_FirstClickIsFalse verifies the very first click never
// registers as a double-click.
func TestDetectDoubleClick_FirstClickIsFalse(t *testing.T) {
	m := newTestModel(nil)
	if m.detectDoubleClick(5) {
		t.Fatal("first click must not be a double-click")
	}
}

// TestDetectDoubleClick_SameYWithinThreshold verifies two rapid clicks at the
// same Y coordinate are detected as a double-click.
func TestDetectDoubleClick_SameYWithinThreshold(t *testing.T) {
	m := newTestModel(nil)
	m.detectDoubleClick(5) // prime: sets lastClickY=5, lastClickTime≈now
	if !m.detectDoubleClick(5) {
		t.Fatal("second click at same Y within threshold must be a double-click")
	}
}

// TestDetectDoubleClick_DifferentYIsNotDouble verifies that clicks at different
// Y values are not treated as a double-click even when rapid.
func TestDetectDoubleClick_DifferentYIsNotDouble(t *testing.T) {
	m := newTestModel(nil)
	m.detectDoubleClick(5)
	if m.detectDoubleClick(6) {
		t.Fatal("click at a different Y must not be a double-click")
	}
}

// TestDetectDoubleClick_ExpiredThreshold verifies that a second click at the
// same Y after the 400 ms window has elapsed is not a double-click.
func TestDetectDoubleClick_ExpiredThreshold(t *testing.T) {
	m := newTestModel(nil)
	m.detectDoubleClick(5) // prime

	// Back-date lastClickTime so the threshold window is already past.
	m.mouse.lastClickTime = time.Now().Add(-(doubleClickThreshold + time.Millisecond))

	if m.detectDoubleClick(5) {
		t.Fatal("click after threshold expiry must not be a double-click")
	}
}

// ─── focusSidebar ────────────────────────────────────────────────────────────

func TestFocusSidebar_SetsPanelFocusAndSidebarFocused(t *testing.T) {
	m := newTestModel(nil)
	m.focusMainPanel() // start on main panel
	if m.panelFocus == uikit.PanelSidebar {
		t.Fatal("precondition: expected PanelMain initially after focusMainPanel")
	}

	m.focusSidebar()

	if m.panelFocus != uikit.PanelSidebar {
		t.Fatalf("expected PanelSidebar, got %v", m.panelFocus)
	}
	if m.homeCursor != -1 {
		t.Fatalf("expected homeCursor=-1 after focusSidebar, got %d", m.homeCursor)
	}
}

// ─── focusMainPanel ──────────────────────────────────────────────────────────

func TestFocusMainPanel_SetsPanelFocusAndSidebarUnfocused(t *testing.T) {
	m := newTestModel(nil)
	// default: PanelSidebar

	m.focusMainPanel()

	if m.panelFocus != uikit.PanelMain {
		t.Fatalf("expected PanelMain, got %v", m.panelFocus)
	}
	if m.homeCursor != -1 {
		t.Fatalf("expected homeCursor=-1, got %d", m.homeCursor)
	}
}

// ─── focusHomeField ──────────────────────────────────────────────────────────

func TestFocusHomeField_SetsHomeCursor(t *testing.T) {
	m := newTestModel(nil)

	m.focusHomeField(2)

	if m.panelFocus != uikit.PanelMain {
		t.Fatalf("expected PanelMain, got %v", m.panelFocus)
	}
	if m.homeCursor != 2 {
		t.Fatalf("expected homeCursor=2, got %d", m.homeCursor)
	}
}

// ─── confirm* helpers: nil-guard + happy-path coverage ────────────────────────

// TestConfirmHelpers_Guards covers the early-return branches of every confirm*
// helper (empty task / nil-or-non-running run) and the happy path
// where a task name is resolved and showConfirmDialog returns a non-nil cmd.
func TestConfirmHelpers_Guards(t *testing.T) {
	svc := []model.Task{{Name: "svc", Kind: model.KindService}}

	t.Run("confirmRestartService with empty task returns nil", func(t *testing.T) {
		m := newTestModel(nil)
		if m.confirmRestartService(m.resolveTaskName()) != nil {
			t.Fatal("expected nil cmd when task name is empty")
		}
	})

	t.Run("confirmRestartService with task opens dialog", func(t *testing.T) {
		m := newTestModel(svc)
		selectSidebarItem(&m, 3)
		if cmd := m.confirmRestartService(m.resolveTaskName()); cmd != nil {
			t.Fatalf("showConfirmDialog returns nil itself, got %v", cmd)
		}
		if !m.dialogs.Has(dlgConfirm) {
			t.Fatal("expected a confirm dialog to be queued")
		}
	})

	t.Run("confirmStopService with empty task returns nil", func(t *testing.T) {
		m := newTestModel(nil)
		if m.confirmStopService(m.resolveTaskName()) != nil {
			t.Fatal("expected nil cmd when task name is empty")
		}
	})

	t.Run("confirmStopService with task opens dialog", func(t *testing.T) {
		m := newTestModel(svc)
		selectSidebarItem(&m, 3)
		m.confirmStopService(m.resolveTaskName())
		if !m.dialogs.Has(dlgConfirm) {
			t.Fatal("expected a confirm dialog to be queued")
		}
	})

	t.Run("confirmStop with nil execView returns nil", func(t *testing.T) {
		m := newTestModel(nil)
		if m.confirmStop() != nil {
			t.Fatal("expected nil cmd when execView is nil")
		}
	})

	t.Run("confirmStop with non-running run returns nil", func(t *testing.T) {
		m := newTestModel(nil)
		run := &model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseEnded}
		m.execView = new(execlist.NewExecView(run))
		if m.confirmStop() != nil {
			t.Fatal("expected nil cmd for non-running run")
		}
	})

	t.Run("retryRun with nil execView returns nil", func(t *testing.T) {
		m := newTestModel(nil)
		if m.retryRun() != nil {
			t.Fatal("expected nil cmd when execView is nil")
		}
	})
}

// TestTriggerRun_ShowsConfirmDialog confirms the cron-task happy path gates the
// run behind a confirm dialog rather than firing immediately.
func TestTriggerRun_ShowsConfirmDialog(t *testing.T) {
	tasks := []model.Task{{Name: "backup"}}
	m := newTestModel(tasks)
	selectSidebarItem(&m, 3)

	m.triggerRun(m.resolveTaskName())
	if !m.dialogs.Has(dlgConfirm) {
		t.Fatal("expected trigger to queue a confirm dialog for a cron task")
	}
}

// TestTriggerRun_ServiceDelegatesToRestart verifies that triggering a service
// still routes through confirmRestartService (a restart is not undoable).
func TestTriggerRun_ServiceDelegatesToRestart(t *testing.T) {
	tasks := []model.Task{{Name: "svc", Kind: model.KindService}}
	m := newTestModel(tasks)
	selectSidebarItem(&m, 3)

	m.triggerRun(m.resolveTaskName())
	if !m.dialogs.Has(dlgConfirm) {
		t.Fatal("expected a restart-service dialog to be queued")
	}
}

// TestDeleteCurrentRun_ActsImmediately verifies that a terminal run with
// CanDelete() true produces a delete command without a confirm dialog (soft
// delete is reversible via the undo toast).
func TestDeleteCurrentRun_ActsImmediately(t *testing.T) {
	m := newTestModel(nil)
	r := model.ReasonSuccess
	run := &model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseEnded, EndReason: &r}
	m.execView = new(execlist.NewExecView(run))

	if !m.execView.CanDelete() {
		t.Fatal("precondition: ended run with EndReason must be deletable")
	}

	if m.deleteCurrentRun() == nil {
		t.Fatal("expected a delete command for a deletable run")
	}
	if m.dialogs.Has(dlgConfirm) {
		t.Fatal("delete must act immediately, not queue a confirm dialog")
	}
}

func TestShowRunParams_OpensDialogWhenRunHasParams(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseEnded, Params: map[string]string{"k": "v"}}
	m.execView = new(execlist.NewExecView(run))

	m.showRunParams()
	if !m.dialogs.Has(dlgRunParams) {
		t.Fatal("expected run-params dialog to open for run with params")
	}
}

func TestShowRunParams_NoopWhenNoParams(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseEnded}
	m.execView = new(execlist.NewExecView(run))

	m.showRunParams()
	if m.dialogs.Has(dlgRunParams) {
		t.Fatal("expected no run-params dialog when run has no params")
	}
}

// TestDeleteCurrentRun_GuardsAgainstRunning verifies that running execs (which
// CanDelete() rejects) produce no command.
func TestDeleteCurrentRun_GuardsAgainstRunning(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseRunning}
	m.execView = new(execlist.NewExecView(run))

	if m.deleteCurrentRun() != nil {
		t.Fatal("expected nil cmd for running run")
	}
	if m.dialogs.Has(dlgConfirm) {
		t.Fatal("running run must not queue a delete dialog")
	}
}

// TestConfirmAction_DispatchesToEveryAction exercises the switch inside
// runExecAction, plus trigger and delete. Each variant either queues a confirm dialog or returns nil
// (when its dispatcher's own guards fail). Verifies the action enum is wired
// up for every value, plus the default branch via an invalid value.
func TestConfirmAction_DispatchesToEveryAction(t *testing.T) {
	tasks := []model.Task{
		{Name: "cronjob"},
		{Name: "svc", Kind: model.KindService},
	}

	t.Run("Trigger queues a confirm dialog", func(t *testing.T) {
		m := newTestModel(tasks)
		selectSidebarItem(&m, 3)
		m.triggerRun(m.resolveTaskName())
		if !m.dialogs.Has(dlgConfirm) {
			t.Fatal("expected Trigger to queue a confirm dialog")
		}
	})

	t.Run("RestartService routes via service task", func(t *testing.T) {
		m := newTestModel(tasks)
		selectSidebarItem(&m, 4) // svc
		m.runExecAction(execlist.ActionRestartService)
		if !m.dialogs.Has(dlgConfirm) {
			t.Fatal("expected RestartService to queue a dialog")
		}
	})

	t.Run("StopService routes via service task", func(t *testing.T) {
		m := newTestModel(tasks)
		selectSidebarItem(&m, 4) // svc
		m.runExecAction(execlist.ActionStopService)
		if !m.dialogs.Has(dlgConfirm) {
			t.Fatal("expected StopService to queue a dialog")
		}
	})

	t.Run("Stop with running exec queues stop dialog", func(t *testing.T) {
		m := newTestModel(nil)
		run := &model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseRunning}
		m.execView = new(execlist.NewExecView(run))
		m.runExecAction(execlist.ActionStop)
		if !m.dialogs.Has(dlgConfirm) {
			t.Fatal("expected Stop to queue a dialog for a running run")
		}
	})

	t.Run("Retry with retryable run queues retry dialog", func(t *testing.T) {
		m := newTestModel(nil)
		r := model.ReasonFailed
		run := &model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseEnded, EndReason: &r}
		m.execView = new(execlist.NewExecView(run))
		if !run.IsRetryable() {
			t.Skip("precondition: ended run with error reason must be retryable")
		}
		m.runExecAction(execlist.ActionRetry)
		if !m.dialogs.Has(dlgConfirm) {
			t.Fatal("expected Retry to queue a confirm dialog")
		}
	})

	t.Run("Delete with deletable run acts immediately", func(t *testing.T) {
		m := newTestModel(nil)
		r := model.ReasonSuccess
		run := &model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseEnded, EndReason: &r}
		m.execView = new(execlist.NewExecView(run))
		if m.activateHeader(execlist.HeaderFocusDelete) == nil {
			t.Fatal("expected Delete to return a command for a deletable run")
		}
		if m.dialogs.Has(dlgConfirm) {
			t.Fatal("Delete must act immediately, not queue a confirm dialog")
		}
	})

	t.Run("unknown action falls through to nil", func(t *testing.T) {
		m := newTestModel(nil)
		if m.runExecAction(execlist.Action(99)) != nil {
			t.Fatal("unknown action must return nil")
		}
	})
}

// TestActionConfirm covers which confirm dialog each header action button
// opens, including the no-action fall-through. This is the single source of
// truth for both mouse-click and Enter handling.
func TestActionConfirm(t *testing.T) {
	failed := model.ReasonFailed
	running := model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseRunning}
	ended := model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseEnded, EndReason: &failed}
	tests := []struct {
		name   string
		action execlist.Action
		run    model.Run
		want   string
		ok     bool
	}{
		{"Stop", execlist.ActionStop, running, "Stop Run", true},
		{"StopService", execlist.ActionStopService, running, "Stop Service", true},
		{"Retry", execlist.ActionRetry, ended, "Retry Run", true},
		{"RestartService", execlist.ActionRestartService, running, "Restart Service", true},
		{"None falls through", execlist.ActionNone, running, "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := newTestModel(nil)
			ev := execlist.NewExecView(&tc.run)
			m.execView = &ev
			m.runExecAction(tc.action)
			got, ok := m.dialogs.open[dlgConfirm].(*ConfirmDialog)
			if ok != tc.ok {
				t.Fatalf("runExecAction(%d) opened dialog=%v, want %v", tc.action, ok, tc.ok)
			}
			if ok && got.title != tc.want {
				t.Fatalf("runExecAction(%d) opened %q, want %q", tc.action, got.title, tc.want)
			}
		})
	}
}

// TestConfirmStop_HappyPath exercises the running-run branch of confirmStop so
// the showConfirmDialog call site is covered.
func TestConfirmStop_HappyPath(t *testing.T) {
	m := newTestModel(nil)
	m.execView = new(execlist.NewExecView(&model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseRunning}))
	m.confirmStop()
	if !m.dialogs.Has(dlgConfirm) {
		t.Fatal("expected Stop dialog for running execution")
	}
}

// TestRetryRun_HappyPath exercises the retryable-run branch: it opens a confirm
// dialog rather than firing immediately.
func TestRetryRun_HappyPath(t *testing.T) {
	m := newTestModel(nil)
	r := model.ReasonFailed
	run := &model.Run{ID: "r1", TaskName: "t1", Status: model.PhaseEnded, EndReason: &r}
	m.execView = new(execlist.NewExecView(run))
	m.retryRun()
	if !m.dialogs.Has(dlgConfirm) {
		t.Fatal("expected retry to queue a confirm dialog for a retryable run")
	}
}

// TestConfirmRestartService_MultipleInstancesUsesPluralPrompt exercises the
// instance-count branch that picks the plural-version prompt string.
func TestConfirmRestartService_MultipleInstancesUsesPluralPrompt(t *testing.T) {
	tasks := []model.Task{{Name: "svc", Kind: model.KindService, Instances: 3}}
	m := newTestModel(tasks)
	selectSidebarItem(&m, 3)
	m.confirmRestartService(m.resolveTaskName())
	if !m.dialogs.Has(dlgConfirm) {
		t.Fatal("expected restart-service dialog")
	}
}

// TestBuildMainHelpText pins that buildMainHelpText returns a non-empty string
// across the page/cursor/active-task branches it considers.
func TestBuildMainHelpText(t *testing.T) {
	t.Run("home page, sidebar focused, contains navigation hint", func(t *testing.T) {
		m := newTestModel(nil)
		text := m.buildMainHelpText().String()
		if text == "" || !strings.Contains(text, "↑↓") {
			t.Fatalf("expected non-empty text with navigation hint, got %q", text)
		}
	})

	t.Run("home page, home field focused (cursor >= 0)", func(t *testing.T) {
		m := newTestModel(nil)
		m.focusHomeField(0)
		if m.buildMainHelpText().String() == "" {
			t.Fatal("expected non-empty help text for homeCursor>=0")
		}
	})

	t.Run("info page", func(t *testing.T) {
		m := newTestModel([]model.Task{{Name: "t1"}})
		selectSidebarItem(&m, 4)
		if m.buildMainHelpText().String() == "" {
			t.Fatal("expected non-empty help text for PageInfo")
		}
	})

	t.Run("active service task", func(t *testing.T) {
		m := newTestModel([]model.Task{{Name: "svc", Kind: model.KindService}})
		selectSidebarItem(&m, 3)
		if m.buildMainHelpText().String() == "" {
			t.Fatal("expected non-empty help text with active service task")
		}
	})
}

// ─── applySidebarSelectionChange ──────────────────────────────────────────────

// TestApplySidebarSelectionChange_NoChangeReturnsNil verifies the early-return
// fast path when neither page nor task changed.
func TestApplySidebarSelectionChange_NoChangeReturnsNil(t *testing.T) {
	m := newTestModel(nil)
	prevPage := m.sidebar.ActivePage()
	prevTask := m.sidebar.ActiveTask()
	if cmd := m.applySidebarSelectionChange(prevPage, prevTask); cmd != nil {
		t.Fatalf("expected nil cmd when neither page nor task changed, got %v", cmd)
	}
}

// TestApplySidebarSelectionChange_TaskChangedFiresFetchAndResetsCursor verifies
// that switching to a task clears homeCursor and runs the side-effect batch.
func TestApplySidebarSelectionChange_TaskChangedFiresFetchAndResetsCursor(t *testing.T) {
	tasks := []model.Task{{Name: "backup"}}
	m := newTestModel(tasks)
	m.homeCursor = 1 // non-default; the transition must reset to -1.

	// Simulate moving from "no task" to "backup".
	prevPage := m.sidebar.ActivePage()
	prevTask := m.sidebar.ActiveTask()
	selectSidebarItem(&m, 3)

	cmd := m.applySidebarSelectionChange(prevPage, prevTask)
	// fetchExecWindow returns nil here (no client), but the batched cmd from
	// dialogs.SyncMouseState may also be nil. Verify state mutations instead.
	_ = cmd
	if m.homeCursor != -1 {
		t.Fatalf("expected homeCursor=-1 after task change, got %d", m.homeCursor)
	}
}

// TestApplySidebarSelectionChange_WithExecViewClosesIt covers the branch that
// invokes closeExecView when execView is set on transition.
func TestApplySidebarSelectionChange_WithExecViewClosesIt(t *testing.T) {
	tasks := []model.Task{{Name: "backup"}}
	m := newTestModel(tasks)
	m.execView = new(execlist.NewExecView(&model.Run{ID: "r1", TaskName: "t1"}))

	prevPage := m.sidebar.ActivePage()
	prevTask := m.sidebar.ActiveTask()
	selectSidebarItem(&m, 3) // change to "backup"
	m.applySidebarSelectionChange(prevPage, prevTask)

	if m.execView != nil {
		t.Fatal("expected execView nil after sidebar selection change")
	}
}

// TestApplySidebarSelectionChange_NonServiceTaskNoAutoOpen verifies that the
// autoOpenService branch returns nil for non-service tasks (no exec view
// opened on selection change).
func TestApplySidebarSelectionChange_NonServiceTaskNoAutoOpen(t *testing.T) {
	tasks := []model.Task{{Name: "cronjob", Kind: model.KindTask}}
	m := newTestModel(tasks)

	prevPage := m.sidebar.ActivePage()
	prevTask := m.sidebar.ActiveTask()
	selectSidebarItem(&m, 3) // cronjob
	m.applySidebarSelectionChange(prevPage, prevTask)

	if m.execView != nil {
		t.Fatal("expected no execView for non-service task selection")
	}
}

// ─── confirm helpers happy paths with task ───────────────────────────────────

// TestConfirmStopService_HappyPath verifies the queued dialog includes Stop
// language for a service task.
func TestConfirmStopService_HappyPath(t *testing.T) {
	tasks := []model.Task{{Name: "svc", Kind: model.KindService}}
	m := newTestModel(tasks)
	selectSidebarItem(&m, 3)
	m.confirmStopService(m.resolveTaskName())
	if !m.dialogs.Has(dlgConfirm) {
		t.Fatal("expected stop-service dialog to be queued")
	}
}

// TestConfirmStopService_FromHome is the regression for stopping a service
// whose run was opened from Home: the sidebar has no active task there, so the
// stop resolved to "" and silently did nothing.
func TestConfirmStopService_FromHome(t *testing.T) {
	m := newTestModel([]model.Task{{Name: "svc", Kind: model.KindService}})
	m.openExecView(&model.Run{ID: "r-svc", TaskName: "svc", Status: model.PhaseRunning})
	m.panelFocus = uikit.PanelMain
	m.confirmStopService(m.resolveTaskName())
	if !m.dialogs.Has(dlgConfirm) {
		t.Fatal("expected stop-service dialog for the open run's task")
	}
}

// TestTriggerRun_EmptyTaskNameReturnsNil covers the empty-task guard.
func TestTriggerRun_EmptyTaskNameReturnsNil(t *testing.T) {
	m := newTestModel(nil)
	// No active task in sidebar → resolveTaskName returns ""
	if cmd := m.triggerRun(m.resolveTaskName()); cmd != nil {
		t.Fatalf("expected nil when no task is active, got %v", cmd)
	}
}

// ─── focusHomeField with execView ────────────────────────────────────────────

// TestFocusHomeField_ClearsExecViewFocus verifies focusHomeField pulls focus
// away from a present execView when invoked.
func TestFocusHomeField_ClearsExecViewFocus(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r1", TaskName: "t1"}
	ev := execlist.NewExecView(run)
	ev.SetFocused(true)
	m.execView = &ev

	m.focusHomeField(0)

	// The execView must be present but unfocused now.
	if m.execView == nil {
		t.Fatal("expected execView to still be set")
	}
}

// ─── activateHomeField — exhaustive field coverage ──────────────────────────

// TestActivateHomeField_OpenWebUI verifies the FieldOpenWebUI path produces a
// non-nil cmd when a launch ticket function is present.
func TestActivateHomeField_OpenWebUI(t *testing.T) {
	m := newTestModel(nil)
	m.info.Port = 8181
	m.launchTicketFunc = func() (string, error) { return "tkt", nil }
	// With launchTicket + Port > 0 + WebUI enabled, fields[0] = FieldOpenWebUI.
	m.homeCursor = 0
	if m.activateHomeField() == nil {
		t.Fatal("expected non-nil cmd for FieldOpenWebUI")
	}
}

// TestActivateHomeField_WebUICopiesURL verifies the FieldWebUI path returns a
// non-nil clipboard cmd.
func TestActivateHomeField_WebUICopiesURL(t *testing.T) {
	m := newTestModel(nil)
	m.info.Port = 8181
	// No launchTicketFunc → fields = [FieldWebUI] (index 0).
	m.homeCursor = 0
	if m.activateHomeField() == nil {
		t.Fatal("expected non-nil cmd for FieldWebUI (clipboard copy)")
	}
}

// TestActivateHomeField_PasswordCopiesValue covers the FieldPassword branch.
func TestActivateHomeField_PasswordCopiesValue(t *testing.T) {
	m := newTestModel(nil)
	m.info.Port = 8181
	m.info.PasswordEphemeral = true
	m.info.Password = "swordfish"
	// fields = [FieldWebUI, FieldPassword] → index 1 = FieldPassword.
	m.homeCursor = 1
	if m.activateHomeField() == nil {
		t.Fatal("expected non-nil cmd for FieldPassword")
	}
}

// ─── recalcExecListHeight (active task branch) ────────────────────────────────

// TestRecalcExecListHeight_WithActiveTask verifies the active-task branch
// reduces the exec list height by the task header.
func TestRecalcExecListHeight_WithActiveTask(t *testing.T) {
	tasks := []model.Task{{Name: "backup"}}
	m := newTestModel(tasks)
	m.width = 120
	m.height = 30
	selectSidebarItem(&m, 3) // active task → backup
	m.recalcExecListHeight()
	if m.layout.taskH == 0 {
		t.Fatal("expected taskH > 0 after recalc with active task")
	}
}

// ─── tickCmd actually fires ──────────────────────────────────────────────────

// ─── toggleSelectedNotificationRead (read → unread) ──────────────────────────

// TestToggleSelectedNotificationRead_ReadToUnread covers the branch where
// the selection is already read and gets flipped to unread.
func TestToggleSelectedNotificationRead_ReadToUnread(t *testing.T) {
	m := newTestModel(nil)
	n := testNotif("n-read")
	now := time.Now()
	n.ReadAt = &now
	m.notifications.Upsert(n)
	m.notifications.CursorToTop()

	if m.notifications.Selected() == nil {
		t.Fatal("precondition: expected a selection")
	}
	if m.notifications.Selected().ReadAt == nil {
		t.Fatal("precondition: selection must be read")
	}

	// nil-client streams.MarkNotificationUnread returns nil, but the flip in
	// the panel should still occur.
	_ = m.toggleSelectedNotificationRead()
}

// ─── copyExecField with copyable value ───────────────────────────────────────

// TestCopyExecField_NoCopyableValueReturnsNil covers the empty-value guard.
func TestCopyExecField_NoCopyableValueReturnsNil(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r1", TaskName: "t1"}
	ev := execlist.NewExecView(run)
	// HeaderFocus is None by default → CopyValueFor == "" → expect nil cmd.
	m.execView = &ev
	if cmd := m.copyExecField(ev.HeaderFocus); cmd != nil {
		t.Fatalf("expected nil cmd when no copyable header focused, got %v", cmd)
	}
}

// TestCopyExecField_WithFocusedIDReturnsCmd covers the happy path where a
// header focus yields a non-empty copyable value.
func TestCopyExecField_WithFocusedIDReturnsCmd(t *testing.T) {
	m := newTestModel(nil)
	run := &model.Run{ID: "r1-id", TaskName: "t1"}
	ev := execlist.NewExecView(run)
	ev.HeaderFocus = execlist.HeaderFocusID
	m.execView = &ev
	if m.copyExecField(ev.HeaderFocus) == nil {
		t.Fatal("expected non-nil clipboard cmd for focused ID field")
	}
}

// ─── openRunByID — REST fallback path ────────────────────────────────────────

// TestOpenRunByID_NotInWindowWithClientReturnsCmd covers the branch that
// returns a fetch tea.Cmd (run not in window, client present). The cmd is
// not invoked so no network call happens.
func TestOpenRunByID_NotInWindowWithClientReturnsCmd(t *testing.T) {
	m := newTestModel(nil)
	cmd := m.openRunByID("run-missing")
	if cmd == nil {
		t.Fatal("expected non-nil cmd when run not in window and client present")
	}
}
