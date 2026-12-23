// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/netguard"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/chatpane"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/dashboard"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/execlist"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/home"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/info"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/logfind"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/logsearch"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/notifications"
)

const (
	tickInterval  = 1 * time.Second
	maxDebugLines = 500
	// infoPollInterval paces the /api/daemon refresh that keeps the
	// config-stale notice live. The probe re-hashes a handful of small
	// files over the local socket — cheap, but no need to do it every tick.
	infoPollInterval = 5 * time.Second
)

// mouseState tracks mouse position and double-click detection.
type mouseState struct {
	lastClickTime time.Time
	lastClickY    int
	hoverX        int
	hoverY        int
	homeHover     int
}

// headerLayout caches header geometry computed by recalcExecListHeight.
// Values are invalidated (recomputed) on every WindowSizeMsg or active-task change.
type headerLayout struct {
	taskH       int // newline count of the task header
	taskBtnY    int // Y line of the task header buttons
	homeH       int // newline count of the home header
	homeFieldsY int // Y line where the first interactive home field begins
}

// Model is the root Bubble Tea model for the RunWisp TUI.
type Model struct {
	sidebar    home.Sidebar
	execList   execlist.ExecList
	execWindow *execlist.ExecWindow
	execView   *execlist.ExecView
	// unsentChats are the chats left with a message that isn't sent yet, by ID.
	unsentChats map[string]*chatpane.Model
	infoView    *info.InfoView
	debugView   DebugView
	// dashboard is the Home page; a pointer so View can record what it drew
	// (rows for the keys and mouse) across the value-copied model.
	dashboard *dashboard.Dashboard
	// activityGen numbers the pending activity refetches; only the newest
	// fires (see scheduleActivityRefetch).
	activityGen int
	// lastActivityFetch paces the periodic activity refresh.
	lastActivityFetch time.Time
	// nextRuns is each scheduled task's next run, from the task-state poll.
	nextRuns map[string]time.Time

	dialogs       DialogManager
	streams       StreamManager
	notifications notifications.Panel
	logSearch     *logsearch.Model
	// logFind is the open run's find bar (ctrl+f), nil when no find is active.
	logFind *logfind.Model
	// pendingHighlight, when non-zero, is the 1-based gutter line number the
	// next exec-view fetch should land on (line index N is gutter N+1). Set when a search hit is
	// selected for a run that's not yet open; consumed by the log
	// streamer/fetcher when the buffer is ready. pendingHighlightRun is the
	// run ID it targets — required because opening that run can be
	// asynchronous (openRunByID falls back to a GetRun fetch), leaving a
	// window where the user navigates to a different run before it lands. A
	// bare line number without this guard could jump an unrelated run's pane
	// to whatever line happens to satisfy the numeric comparison.
	pendingHighlight    int64
	pendingHighlightRun string

	// lastRuns is each task's newest known run, for the sidebar status marks.
	lastRuns lastRuns
	// lastEnded is each task's newest ended run: the dashboard keeps a task
	// whose last run failed in Needs attention while its next run goes.
	lastEnded lastRuns

	// debugBack is the page the Debug key came from, so pressing it again
	// goes back there.
	debugBack struct {
		page uikit.Page
		task string
	}

	panelFocus uikit.PanelFocus
	info       uikit.StartupInfo
	// loc is the daemon's timezone; every timestamp the TUI shows is in it, so a
	// TUI running in another zone (a container, a service user) still agrees with
	// the scheduler. taskZones memoises per-task [tasks.*] timezone lookups.
	loc       *time.Location
	taskZones map[string]*time.Location

	// Home page cursor for interactive fields (-1 = not in header area).
	homeCursor int
	// starFocused is true while keyboard focus is on the Home title row's
	// Star button, the stop above the first field; homeCursor is then -1.
	starFocused bool
	// star is the Star button's state, settled by the gh check in Init.
	star home.Star
	// Cached header geometry, recomputed by recalcExecListHeight.
	layout headerLayout

	// Quit action: leave the daemon running (attached) or shut it down (owned).
	quitAction   uikit.QuitAction
	shutdownFunc func() error
	// shutdownErr records a failed daemon shutdown so the caller can report it
	// instead of the TUI closing as if the daemon had stopped.
	shutdownErr      error
	launchTicketFunc func() (string, error)
	// readOnly: the session was opened with the read-only password, so every
	// write (run, stop, pause, delete, reload, mark read) is hidden.
	readOnly bool

	mouse mouseState

	// Frame coalescing: Bubble Tea rebuilds the full View() after every message,
	// so bursts (log lines, SSE events, mouse motion/wheel) are throttled; see
	// Model.Update. The first event
	// after an idle gap renders immediately (instant scroll feedback); events
	// arriving within coalesceInterval of the last frame reuse the cached one and
	// schedule a single trailing rebuild, so a flood rebuilds at ~60fps instead
	// of per-event. `frame` is a pointer so it survives the value-copied model;
	// `coalesce` tells View() to return it; `flushPending` dedupes the rebuild
	// tick; `lastRenderAt` is when the last real frame was built.
	frame        *string
	coalesce     bool
	flushPending bool
	lastRenderAt time.Time

	// lastInfoFetch paces the periodic /api/daemon poll (see infoPollInterval).
	lastInfoFetch time.Time

	width  int
	height int
	ready  bool
	// outOfProcess is set when the daemon runs outside this process (no local
	// debug writer): its logs arrive over the API.
	outOfProcess bool
	// daemon decides what quitting does to the attached daemon (see requestQuit).
	daemon DaemonOwnership
}

// DaemonOwnership says how the TUI relates to the daemon it is attached to,
// which decides what quitting does to it.
type DaemonOwnership int

const (
	// DaemonAttached: the TUI didn't start the daemon; quitting leaves it running.
	DaemonAttached DaemonOwnership = iota
	// DaemonOwned: the daemon runs in this process and lives as long as the
	// TUI; quitting shuts it down. Always-on is what a service is for.
	DaemonOwned
)

// TUIConfig holds the dependencies needed to start the interactive TUI.
type TUIConfig struct {
	Info             uikit.StartupInfo
	Client           *apiclient.Client
	Daemon           DaemonOwnership        // what quitting does to the daemon (see requestQuit)
	ShutdownFunc     func() error           // if set, called inside the TUI to shut down the daemon
	LaunchTicketFunc func() (string, error) // generates a single-use launch ticket for browser auth
}

func NewModel(cfg TUIConfig) Model {
	sidebar := home.NewSidebar("RunWisp", cfg.Info.Version, cfg.Info.Label(), cfg.Info.Tasks)
	execWindow := execlist.NewExecWindow(cfg.Client)
	execList := execlist.NewExecList(execWindow)
	infoView := info.NewInfoView(cfg.Info)
	debugView := NewDebugView()

	m := Model{
		unsentChats:      make(map[string]*chatpane.Model),
		sidebar:          sidebar,
		lastRuns:         lastRuns{},
		lastEnded:        lastRuns{},
		execList:         execList,
		execWindow:       execWindow,
		infoView:         &infoView,
		debugView:        debugView,
		dashboard:        dashboard.New(),
		dialogs:          DialogManager{},
		streams:          NewStreamManager(cfg.Client),
		notifications:    notifications.NewPanel(),
		panelFocus:       uikit.PanelSidebar,
		info:             cfg.Info,
		loc:              uikit.ResolveLocation(cfg.Info.Timezone),
		taskZones:        make(map[string]*time.Location),
		homeCursor:       -1,
		mouse:            mouseState{homeHover: -1},
		frame:            new(string),
		daemon:           cfg.Daemon,
		shutdownFunc:     cfg.ShutdownFunc,
		launchTicketFunc: cfg.LaunchTicketFunc,
		readOnly:         cfg.Client != nil && cfg.Client.ReadOnly(),
	}
	m.sidebar.ReadOnly = m.readOnly
	// serviceInstances reads only the immutable info.Tasks snapshot, so this
	// closure stays correct across the value-copied model.
	m.execList.SetInstanceCountLookup(m.serviceInstances)
	m.execWindow.SetLocation(m.loc)
	return m
}

// Init loads initial data and starts subscriptions.
func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{
		m.streams.FetchExecWindow(m.execWindow, m.execList.Scroll, m.execList.ViewportHeight()),
		m.streams.SubscribeEvents(),
		m.streams.FetchUnreadCount(),
		m.streams.FetchNotifications(),
		m.streams.FetchTaskState(),
		m.streams.FetchDashboardRuns(),
		m.streams.FetchRunActivity(),
		m.streams.FetchSystemStats(),
		m.streams.FetchMetricsHistory(),
		m.tickCmd(),
		checkStarCmd,
	}
	if m.outOfProcess {
		cmds = append(cmds, m.streams.SubscribeDaemonLogs())
	}
	return tea.Batch(cmds...)
}

func (m Model) tickCmd() tea.Cmd {
	return tea.Tick(tickInterval, func(time.Time) tea.Msg {
		return uikit.TickMsg{}
	})
}

// openExecView creates the execution detail view for the given run.
// It checks the exec window for a more recent version of the run
// (SSE events may arrive before the API response that triggered this call).
// Any unread notifications attached to this run are marked read — opening the
// run is the operator acknowledging it.
// Returns a tea.Cmd to start log streaming if the run is active or completed.
func (m *Model) openExecView(run *model.Run) tea.Cmd {
	if latest := m.execWindow.FindRun(run.ID); latest != nil {
		run = latest
	}
	ev := execlist.NewExecView(run)
	ev.Loc = m.loc
	ev.TaskIsService = m.isService(run.TaskName)
	ev.ReadOnly = m.readOnly
	ev.InstanceCount = m.serviceInstances(run.TaskName)
	ev.SetServiceStopped(m.info.StoppedServices[run.TaskName])
	ev.Usage = m.runUsage(run.ID)
	// A search hit is in the log.
	ev.ShowLog = m.pendingHighlight != 0 && m.pendingHighlightRun == run.ID
	ev.HeaderFocus = execlist.HeaderFocusBack
	old := m.execView
	m.execView = &ev
	cmds := []tea.Cmd{m.markRunNotificationsRead(run.ID), m.attachChat(old)}
	mainW, mainH := m.mainSize()
	ev.SetSize(mainW, mainH)
	ev.SetFocused(true)
	m.logFind = nil
	m.execList.SetFocused(false)

	if run.Status != model.PhasePending {
		// Seed the tail in one page so the viewer paints at the bottom
		// immediately; the live stream (opened once the page lands) then carries
		// only genuinely new lines.
		cmds = append(cmds, m.streams.FetchLogTail(run, int64(execlist.LogTailLines)))
	}
	return tea.Batch(cmds...)
}

// markRunNotificationsRead applies an optimistic local mark-read to every
// known notification tied to runID and fires per-row API calls. Returns nil
// when nothing matches so the caller doesn't pay for an empty batch.
func (m *Model) markRunNotificationsRead(runID string) tea.Cmd {
	if m.readOnly {
		return nil
	}
	ids := m.notifications.UnreadIDsForRun(runID)
	if len(ids) == 0 {
		return nil
	}
	now := time.Now()
	cmds := make([]tea.Cmd, 0, len(ids))
	for _, id := range ids {
		m.notifications.MarkReadLocal(id, now)
		cmds = append(cmds, m.streams.MarkNotificationRead(id))
	}
	return tea.Batch(cmds...)
}

// markAllNotificationsRead optimistically clears every unread notification and
// the badge, then persists the change. No-op when nothing is unread.
func (m *Model) markAllNotificationsRead() tea.Cmd {
	if !m.notifications.MarkAllReadLocal(time.Now()) {
		return nil
	}
	m.updateLayout()
	return m.streams.MarkAllNotificationsRead()
}

// toggleSelectedNotificationRead flips the read state of the cursor row in
// the expanded notifications panel. Optimistically updates the local store
// and returns a command that persists the change to the daemon.
func (m *Model) toggleSelectedNotificationRead() tea.Cmd {
	sel := m.notifications.Selected()
	if sel == nil {
		return nil
	}
	if sel.ReadAt == nil {
		m.notifications.MarkReadLocal(sel.ID, time.Now())
		return m.streams.MarkNotificationRead(sel.ID)
	}
	m.notifications.MarkUnreadLocal(sel.ID)
	return m.streams.MarkNotificationUnread(sel.ID)
}

// attachChat gives the exec view the agent chat its run is a turn of: the one
// that is open already when the operator only moved on to another turn of it.
func (m *Model) attachChat(old *execlist.ExecView) tea.Cmd {
	ev := m.execView
	if old != nil && old.Chat != nil {
		if ev.Run.ChatID != nil && *ev.Run.ChatID == old.Chat.ID() {
			ev.Chat = old.Chat
			ev.HeaderFocus = execlist.HeaderFocusNone
			return nil
		}
		m.leaveChat(old.Chat)
	}
	if ev.Run.ChatID == nil || ev.Chat != nil {
		return nil
	}
	if chat := m.unsentChats[*ev.Run.ChatID]; chat != nil {
		delete(m.unsentChats, chat.ID())
		ev.Chat = chat
		return chat.Reopen(*ev.Run)
	}
	ev.Chat = chatpane.New(m.streams.streamCtx, *ev.Run, chatpane.Config{
		Client:   m.streams.client,
		ReadOnly: m.readOnly,
		Loc:      m.loc,
		Local:    m.streams.client.Local(),
	})
	if ev.ShowsChat() {
		ev.HeaderFocus = execlist.HeaderFocusNone // enter starts a reply at once
	}
	return ev.Chat.Load()
}

// leaveChat closes a chat that is no longer shown, or keeps it going until what
// the operator wrote in it is sent.
func (m *Model) leaveChat(chat *chatpane.Model) {
	if !chat.Unsent() {
		chat.Close()
		return
	}
	chat.Blur()
	m.unsentChats[chat.ID()] = chat
}

// updateUnsentChats gives the chats left behind what they wait for.
func (m *Model) updateUnsentChats(msg tea.Msg) tea.Cmd {
	var cmds []tea.Cmd
	for id, chat := range m.unsentChats {
		cmds = append(cmds, chat.Update(msg))
		if !chat.Unsent() {
			chat.Close()
			delete(m.unsentChats, id)
		}
	}
	return tea.Batch(cmds...)
}

func (m *Model) closeExecView() tea.Cmd {
	m.streams.CancelLogStream()
	if m.execView != nil && m.execView.Chat != nil {
		m.leaveChat(m.execView.Chat)
	}
	m.execView = nil
	m.logFind = nil
	if m.panelFocus == uikit.PanelMain {
		m.execList.SetFocused(true)
	}
	return m.syncMouseState()
}

// isExecFullscreen reports whether the exec view is showing in fullscreen mode.
func (m *Model) isExecFullscreen() bool {
	return m.execView != nil && m.execView.Fullscreen()
}

// syncMouseState refreshes the mouse-hold derived from non-dialog state
// (currently: fullscreen log) and dispatches any enable/disable command.
func (m *Model) syncMouseState() tea.Cmd {
	m.dialogs.SetMouseHold(m.isExecFullscreen())
	return m.dialogs.SyncMouseState()
}

// fetchExecWindow is a convenience wrapper for StreamManager.
func (m *Model) fetchExecWindow() tea.Cmd {
	return m.streams.FetchExecWindow(m.execWindow, m.execList.Scroll, m.execList.ViewportHeight())
}

func (m *Model) updateLayout() {
	mainW, mainH := m.mainSize()
	m.sidebar.SetSize(uikit.SidebarWidth, m.height-1) // -1 for help bar
	m.infoView.SetSize(m.contentWidth(), mainH)
	m.debugView.SetSize(m.contentWidth(), mainH)
	if m.execView != nil {
		m.execView.SetSize(mainW, mainH)
	}
	m.recalcExecListHeight()
}

func (m *Model) mainSize() (int, int) {
	w := m.width
	if !m.isExecFullscreen() {
		w -= uikit.SidebarWidth
	}
	w = max(w, 20)
	h := max(m.height-1, 5) // -1 for help bar
	return w, h
}

// contentWidth is the main panel width bounded by MaxContentWidth so pages
// don't stretch on wide terminals.
func (m *Model) contentWidth() int {
	mainW, _ := m.mainSize()
	return min(mainW, uikit.MaxContentWidth)
}

// dashboardMaxWidth caps the dashboard: by then its three panel columns are
// about 59 cells each and the task table hugs its names, so more width would
// only be empty space inside the panels.
const dashboardMaxWidth = 180

// pageWidth is the width the active page renders at: the main pane up to
// dashboardMaxWidth for the dashboard, a grid of panels that shows more the
// wider it gets, and contentWidth for the list and table pages.
func (m *Model) pageWidth() int {
	if m.onDashboard() {
		mainW, _ := m.mainSize()
		return min(mainW, dashboardMaxWidth)
	}
	return m.contentWidth()
}

// contentLeft is the screen column where a page starts: pages are centered
// in the main pane like a web page.
func (m *Model) contentLeft() int {
	mainW, _ := m.mainSize()
	return uikit.SidebarWidth + (mainW-m.pageWidth())/2
}

// recalcExecListHeight adjusts the exec list height based on the active view header.
func (m *Model) recalcExecListHeight() {
	_, mainH := m.mainSize()
	listH := mainH
	switch {
	case m.sidebar.ActiveTask() != "":
		header, btnY := m.taskHeader(m.sidebar.ActiveTask()).Render(m.contentWidth())
		m.layout.taskBtnY = btnY
		m.layout.taskH = strings.Count(header, "\n")
		listH -= m.layout.taskH
	case m.sidebar.ActivePage() == uikit.PageHome:
		header, fieldsStartY := home.RenderHeader(m.info, m.hasLaunchTicket(), m.pageWidth(), -1, -1, m.star, false)
		m.layout.homeH = strings.Count(header, "\n")
		m.layout.homeFieldsY = fieldsStartY
		listH -= m.layout.homeH
	case m.sidebar.ActivePage() == uikit.PageRuns:
		listH -= uikit.TitleBandHeight
	}
	panelW := m.contentWidth()
	m.notifications.SetSize(panelW, mainH)
	listH = max(listH, 5)
	m.execList.SetSize(panelW, listH)
}

// taskDisplayByName looks up a task definition by name.
func (m *Model) taskDisplayByName(name string) *model.Task {
	for i := range m.info.Tasks {
		if m.info.Tasks[i].Name == name {
			return &m.info.Tasks[i]
		}
	}
	return nil
}

// taskLoc is the zone a task's schedule runs in: its own [tasks.*] timezone when
// set, otherwise the daemon's. A nil task (definition not cached) gets the
// daemon's.
func (m *Model) taskLoc(task *model.Task) *time.Location {
	if task == nil || task.Timezone == "" {
		return m.loc
	}
	loc, ok := m.taskZones[task.Timezone]
	if !ok {
		loc = uikit.ResolveLocation(task.Timezone)
		m.taskZones[task.Timezone] = loc
	}
	return loc
}

// taskHeader describes the named task's header: its state and the task-level
// buttons it offers. The help bar and the r/s keys read the same value.
func (m *Model) taskHeader(name string) home.TaskHeader {
	task := m.taskDisplayByName(name)
	return home.TaskHeader{
		Name:     name,
		Task:     task,
		Paused:   m.isPaused(name),
		Stopped:  m.info.StoppedServices[name],
		Usage:    m.taskUsage(name),
		NextRun:  m.nextRun(name),
		Loc:      m.taskLoc(task),
		ReadOnly: m.readOnly,
	}
}

// lookup returns a copy of the value under key, nil when there is none.
func lookup[V any](values map[string]V, key string) *V {
	v, ok := values[key]
	if !ok {
		return nil
	}
	return &v
}

// nextRun is the scheduler's next fire for the named task, nil when none.
func (m *Model) nextRun(name string) *time.Time { return lookup(m.nextRuns, name) }

// isPaused reports whether an operator paused the named task's cron schedule.
func (m *Model) isPaused(name string) bool {
	_, ok := m.info.PausedTasks[name]
	return ok
}

// taskUsage is the named task's live CPU and memory use, or nil when nothing
// of it is running or measured.
func (m *Model) taskUsage(name string) *model.ResourceUsage { return lookup(m.info.TaskUsage, name) }

// runUsage is a running run's live CPU and memory use, or nil when it isn't
// running or measured.
func (m *Model) runUsage(id string) *model.ResourceUsage { return lookup(m.info.RunUsage, id) }

// isSingleInstanceService reports whether the task is a service with exactly one instance.
// Used to decide whether to auto-open its log view on start.
func (m *Model) isSingleInstanceService(name string) bool {
	task := m.taskDisplayByName(name)
	return task != nil && task.Kind.IsService() && task.Instances <= 1
}

// isService reports whether the named task is configured as an always-on service.
func (m *Model) isService(name string) bool {
	task := m.taskDisplayByName(name)
	return task != nil && task.Kind.IsService()
}

// serviceInstances returns the configured instance count for a service, or 0 if not a service.
func (m *Model) serviceInstances(name string) int {
	task := m.taskDisplayByName(name)
	if task == nil || !task.Kind.IsService() {
		return 0
	}
	if task.Instances < 1 {
		return 1
	}
	return task.Instances
}

// autoOpenService opens the latest running execution for single-instance services.
// Returns a command if a log stream should be started, or nil.
func (m *Model) autoOpenService(taskName string) tea.Cmd {
	if !m.isSingleInstanceService(taskName) {
		return nil
	}
	if run := m.execWindow.LatestRunning(taskName); run != nil {
		return m.openExecView(run)
	}
	return nil
}

// QuitAction returns the quit action chosen by the user.
func (m Model) QuitAction() uikit.QuitAction {
	return m.quitAction
}

// ShutdownErr returns the error from a shutdown-on-exit attempt, or nil when the
// daemon stopped cleanly (or the user kept it running).
func (m Model) ShutdownErr() error {
	return m.shutdownErr
}

// requestQuit handles a quit key. Attached to a daemon the TUI didn't start
// (a service, `runwisp tui`, --url) it quits right away and the daemon keeps
// running. A daemon this TUI owns is shut down, after a confirm when task runs
// would be interrupted (see handleBusyTasks).
func (m *Model) requestQuit() tea.Cmd {
	if m.daemon == DaemonAttached {
		return func() tea.Msg { return uikit.QuitMsg{Action: uikit.QuitKeepDaemon} }
	}
	return m.streams.FetchBusyTasks()
}

// handleBusyTasks quits an owned daemon outright when nothing would be
// interrupted, and asks first when task runs are in flight. A failed lookup
// asks too: better one extra keypress than a silently killed run.
func (m *Model) handleBusyTasks(msg uikit.BusyTasksMsg) tea.Cmd {
	shutdown := func() tea.Msg { return uikit.QuitMsg{Action: uikit.QuitShutdownDaemon} }
	if msg.Err == nil && len(msg.Tasks) == 0 {
		return shutdown
	}
	message := "Quitting stops RunWisp and any runs in progress."
	if msg.Err == nil {
		message = "Quitting stops RunWisp and interrupts: " + strings.Join(msg.Tasks, ", ") + "."
	}
	dialog := NewConfirmDialog("Quit", message, shutdown).Danger()
	m.dialogs.Show(dlgConfirm, dialog)
	return nil
}

// resolveTaskName determines which task to act on based on current focus. An
// open exec view wins: its header actions target the run's task, which the
// sidebar doesn't know about when the run was opened from Home.
func (m *Model) resolveTaskName() string {
	if m.currentRun() != nil {
		return m.execView.Run.TaskName
	}
	if m.panelFocus == uikit.PanelMain {
		if m.onDashboard() {
			return m.dashboardTask()
		}
		return m.sidebar.ActiveTask()
	}
	name := m.sidebar.CursorTaskName()
	if name == "" {
		name = m.sidebar.ActiveTask()
	}
	return name
}

// copyExecField copies a meta field value of the execution detail view.
func (m *Model) copyExecField(field execlist.HeaderFocusItem) tea.Cmd {
	if m.execView == nil {
		return nil
	}
	value := m.execView.CopyValueFor(field)
	if value == "" {
		return nil
	}
	return m.dialogs.CopyToClipboard(value)
}

// showRunParams opens the read-only run-params modal for the focused run.
// No-op when the run has no resolved parameters.
func (m *Model) showRunParams() tea.Cmd {
	if m.currentRun() == nil || len(m.execView.Run.Params) == 0 {
		return nil
	}
	run := m.execView.Run
	m.dialogs.Show(dlgRunParams, NewRunParamsDialog(run.TaskName, run.Params))
	return m.dialogs.SyncMouseState()
}

// hasLaunchTicket reports whether the one-click browser-open action is available.
func (m *Model) hasLaunchTicket() bool {
	return m.launchTicketFunc != nil
}

// openRunByID opens the exec view for a run identified by its ID.
// Looks the run up in the in-memory window first; falls back to a REST call.
func (m *Model) openRunByID(runID string) tea.Cmd {
	if run := m.execWindow.FindRun(runID); run != nil {
		return m.openExecView(run)
	}
	return m.streams.FetchRun(runID)
}

// activateHomeField performs the primary action for the currently selected home field:
// opens the browser for "Open Web UI", copies to clipboard for URL/password fields.
func (m *Model) activateHomeField() tea.Cmd {
	fields := home.Fields(m.info, m.hasLaunchTicket())
	if m.homeCursor < 0 || m.homeCursor >= len(fields) {
		return nil
	}

	switch fields[m.homeCursor] {
	case home.FieldOpenWebUI:
		return m.openWebUI()
	case home.FieldWebUI:
		return m.dialogs.CopyToClipboard(m.info.WebURL())
	case home.FieldPassword:
		return m.dialogs.CopyToClipboard(m.info.Password)
	default:
		return nil
	}
}

// openWebUI generates a launch ticket and opens the browser (or offers the
// URL for manual copy when no graphical session is available, e.g. SSH).
func (m *Model) openWebUI() tea.Cmd {
	return m.openLaunchURL("/")
}

// downloadExecLog opens the raw-log endpoint for the currently focused exec
// view in the operator's browser via a single-use launch ticket. On a
// non-graphical session (e.g. SSH) the URL is offered for clipboard copy
// instead, with the modal dialog as the final fallback.
func (m *Model) downloadExecLog() tea.Cmd {
	if m.currentRun() == nil {
		return nil
	}
	run := m.execView.Run
	if run.ID == "" {
		return nil
	}
	target := fmt.Sprintf("/api/runs/%s/log/raw", url.PathEscape(run.ID))
	return m.openLaunchURL(target)
}

// openLaunchURL builds a one-shot launch URL pointing the daemon at `target`
// (a same-origin absolute path) and routes it through the existing browser
// → clipboard → modal fallback. `target` defaults to "/" when empty.
//
// A launch ticket redeems into a full session, so over a plain-HTTP remote
// connection it would travel in clear text. When the resolved Web UI base is
// insecure (http:// to a non-loopback host) we gate the action behind a
// confirmation dialog; loopback and https bases open directly.
func (m *Model) openLaunchURL(target string) tea.Cmd {
	if m.launchTicketFunc == nil {
		return nil
	}
	if target == "" {
		target = "/"
	}
	base := m.info.WebURL()
	if isInsecureRemoteURL(base) {
		return m.showDangerConfirm(
			"Insecure connection",
			fmt.Sprintf("The Web UI at\n%s\nuses unencrypted HTTP. Opening it sends a single-use\nsession ticket in clear text over the network.\n\nContinue anyway?", base),
			m.launchBrowserCmd(base, target),
		)
	}
	return m.launchBrowserCmd(base, target)
}

// launchBrowserCmd mints a launch ticket and opens (or offers) the resulting
// URL built from base. Factored out of openLaunchURL so it can be deferred
// behind the insecure-connection confirmation dialog.
func (m *Model) launchBrowserCmd(base, target string) tea.Cmd {
	ticketFunc := m.launchTicketFunc
	return func() tea.Msg {
		ticket, err := ticketFunc()
		if err != nil {
			return uikit.OpenBrowserMsg{Err: err}
		}
		launchURL := fmt.Sprintf("%s/api/auth/launch-ticket?ticket=%s&redirect=%s",
			strings.TrimRight(base, "/"), ticket, url.QueryEscape(target))
		return browseMsg(launchURL)
	}
}

// isInsecureRemoteURL reports whether base is an http:// URL pointing at a
// non-loopback host — the case where redeeming a launch ticket would expose
// it in clear text over the network. A loopback host (localhost / 127/8 /
// ::1) or an https:// base is considered safe.
func isInsecureRemoteURL(base string) bool {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "http" {
		return false
	}
	return !netguard.IsLoopbackHost(u.Hostname())
}

func (m *Model) logActionResult(action, taskName string, err error) {
	if err != nil {
		m.debugView.AppendLine(fmt.Sprintf("%s failed for %s: %s", action, taskName, err))
	} else {
		m.debugView.AppendLine(fmt.Sprintf("%s %s", action, taskName))
	}
}
