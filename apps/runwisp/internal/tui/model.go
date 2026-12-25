// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"cmp"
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
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/settings"
)

const (
	tickInterval  = 1 * time.Second
	maxDebugLines = 500
	// infoPollInterval paces the /api/daemon refresh. Each one re-hashes the config
	// files, so not on every tick.
	infoPollInterval = 5 * time.Second
)

type mouseState struct {
	lastClickTime time.Time
	lastClickY    int
	hoverX        int
	hoverY        int
	homeHover     int
}

// headerLayout is recomputed on every WindowSizeMsg and active-task change.
type headerLayout struct {
	taskH       int // newline count of the task header
	taskBtnY    int // Y line of the task header buttons
	homeH       int // newline count of the home header
	homeFieldsY int // Y line where the first interactive home field begins
}

type Model struct {
	sidebar    home.Sidebar
	execList   execlist.ExecList
	execWindow *execlist.ExecWindow
	execView   *execlist.ExecView
	// unsentChats are the closed chats with a message that isn't sent yet, by ID.
	unsentChats map[string]*chatpane.Model
	infoView    *info.InfoView
	debugView   DebugView
	settings    *settings.View
	// saveSettings is nil when there is nowhere to keep them.
	saveSettings func(settings.Values) error
	// A pointer so View can record what it drew across the value-copied model.
	dashboard *dashboard.Dashboard
	// activityGen numbers the pending activity refetches; only the newest fires.
	activityGen       int
	runsDeleted       bool // that refetch also has to find each task's last run anew
	lastActivityFetch time.Time
	nextRuns          map[string]time.Time

	dialogs       DialogManager
	streams       StreamManager
	notifications notifications.Panel
	logSearch     *logsearch.Model
	// logFind is nil when no find is active.
	logFind *logfind.Model
	// pendingHighlight is the 1-based gutter line the next fetch should land on
	// (line index N is gutter N+1), 0 when none. pendingHighlightRun is the run it
	// targets: opening a run can be asynchronous, and without it another run opened
	// meanwhile would jump to that line.
	pendingHighlight    int64
	pendingHighlightRun string

	lastRuns lastRuns
	// lastEnded is each task's newest ended run, so the dashboard keeps a failed task
	// in Needs attention while its next run goes.
	lastEnded lastRuns

	// debugBack is the page the Debug key came from and returns to.
	debugBack struct {
		page uikit.Page
		task string
	}

	panelFocus uikit.PanelFocus
	info       uikit.StartupInfo
	// loc is the zone every timestamp is shown in: the daemon's, so a TUI in another
	// zone agrees with the scheduler, unless Settings picks this computer's.
	// taskZones memoises per-task zones.
	loc       *time.Location
	taskZones map[string]*time.Location

	// Home page cursor, -1 when not in the header.
	homeCursor int
	// starFocused is the stop above the first field; homeCursor is then -1.
	starFocused bool
	star        home.Star
	layout      headerLayout

	quitAction   uikit.QuitAction
	shutdownFunc func() error
	// shutdownErr is a failed daemon shutdown, for the caller to report.
	shutdownErr      error
	launchTicketFunc func() (string, error)
	// readOnly hides every write: the session used the read-only password.
	readOnly bool

	mouse mouseState

	// Frame coalescing, see Model.coalesced. `frame` is the cached frame, a pointer so
	// it survives the value-copied model; `coalesce` tells View() to return it;
	// `flushPending` dedupes the rebuild tick; `lastRenderAt` is when the last real
	// frame was built.
	frame        *string
	coalesce     bool
	flushPending bool
	lastRenderAt time.Time

	lastInfoFetch time.Time

	width  int
	height int
	ready  bool
	// outOfProcess: the daemon runs elsewhere, so its logs arrive over the API.
	outOfProcess bool
	daemon       DaemonOwnership
}

// DaemonOwnership decides what quitting does to the attached daemon.
type DaemonOwnership int

const (
	// DaemonAttached: the TUI didn't start it; quitting leaves it running.
	DaemonAttached DaemonOwnership = iota
	// DaemonOwned: it runs in this process; quitting shuts it down.
	DaemonOwned
)

type TUIConfig struct {
	Info             uikit.StartupInfo
	Client           *apiclient.Client
	Daemon           DaemonOwnership        // what quitting does to the daemon (see requestQuit)
	ShutdownFunc     func() error           // if set, called inside the TUI to shut down the daemon
	LaunchTicketFunc func() (string, error) // generates a single-use launch ticket for browser auth
	Settings         settings.Values
	SaveSettings     func(settings.Values) error // if set, keeps changes made on the Settings page
}

func NewModel(cfg TUIConfig) Model {
	sidebar := home.NewSidebar("RunWisp", cfg.Info.Version, cfg.Info.Label(), cfg.Info.Tasks)
	execWindow := execlist.NewExecWindow(cfg.Client)
	execList := execlist.NewExecList(execWindow)
	debugView := NewDebugView()

	m := Model{
		unsentChats:      make(map[string]*chatpane.Model),
		sidebar:          sidebar,
		lastRuns:         lastRuns{},
		lastEnded:        lastRuns{},
		execList:         execList,
		execWindow:       execWindow,
		infoView:         &info.InfoView{},
		debugView:        debugView,
		settings:         settings.New(cfg.Settings),
		saveSettings:     cfg.SaveSettings,
		dashboard:        dashboard.New(),
		dialogs:          DialogManager{},
		streams:          NewStreamManager(cfg.Client),
		notifications:    notifications.NewPanel(),
		panelFocus:       uikit.PanelSidebar,
		info:             cfg.Info,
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
	// serviceInstances reads only the immutable info.Tasks snapshot, so this closure
	// stays correct across the value-copied model.
	m.execList.SetInstanceCountLookup(m.serviceInstances)
	m.applyLocation()
	return m
}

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

// openExecView opens the given run, or a newer version of it from the exec window,
// as SSE events may arrive before the response that triggered this. It marks the
// run's notifications read.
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
		// Seed the tail in one page so the viewer paints at the bottom at once; the live
		// stream then carries only new lines.
		cmds = append(cmds, m.streams.FetchLogTail(run, int64(execlist.LogTailLines)))
	}
	return tea.Batch(cmds...)
}

// markRunNotificationsRead marks runID's notifications read, locally first. Nil
// when nothing matches.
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

func (m *Model) markAllNotificationsRead() tea.Cmd {
	if !m.notifications.MarkAllReadLocal(time.Now()) {
		return nil
	}
	m.updateLayout()
	return m.streams.MarkAllNotificationsRead()
}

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

// attachChat gives the exec view its run's agent chat, reusing the open one when
// the operator only moved to another turn of it.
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

// leaveChat closes a hidden chat, or keeps it until its message is sent.
func (m *Model) leaveChat(chat *chatpane.Model) {
	if !chat.Unsent() {
		chat.Close()
		return
	}
	chat.Blur()
	m.unsentChats[chat.ID()] = chat
}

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

func (m *Model) closeExecView() {
	m.streams.CancelLogStream()
	if m.execView != nil && m.execView.Chat != nil {
		m.leaveChat(m.execView.Chat)
	}
	m.execView = nil
	m.logFind = nil
	if m.panelFocus == uikit.PanelMain {
		m.execList.SetFocused(true)
	}
}

func (m *Model) isExecFullscreen() bool {
	return m.execView != nil && m.execView.Fullscreen()
}

func (m *Model) fetchExecWindow() tea.Cmd {
	return m.streams.FetchExecWindow(m.execWindow, m.execList.Scroll, m.execList.ViewportHeight())
}

func (m *Model) updateLayout() {
	mainW, mainH := m.mainSize()
	m.sidebar.SetSize(uikit.SidebarWidth, m.height-1) // -1 for help bar
	m.infoView.SetSize(m.contentWidth(), mainH)
	m.debugView.SetSize(m.contentWidth(), mainH)
	m.settings.SetSize(m.contentWidth(), mainH)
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

func (m *Model) contentWidth() int {
	mainW, _ := m.mainSize()
	return min(mainW, uikit.MaxContentWidth)
}

// dashboardMaxWidth caps the dashboard; more width would only add empty space
// inside its panels.
const dashboardMaxWidth = 180

// pageWidth lets the dashboard grow to dashboardMaxWidth, as its grid shows more
// the wider it gets. Other pages use contentWidth.
func (m *Model) pageWidth() int {
	if m.onDashboard() {
		mainW, _ := m.mainSize()
		return min(mainW, dashboardMaxWidth)
	}
	return m.contentWidth()
}

// contentLeft is the screen column where the centered page starts.
func (m *Model) contentLeft() int {
	mainW, _ := m.mainSize()
	return uikit.SidebarWidth + (mainW-m.pageWidth())/2
}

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

func (m *Model) taskDisplayByName(name string) *model.Task {
	for i := range m.info.Tasks {
		if m.info.Tasks[i].Name == name {
			return &m.info.Tasks[i]
		}
	}
	return nil
}

// applyLocation follows the daemon's zone and the time zone setting.
func (m *Model) applyLocation() {
	m.loc = time.Local
	if !m.settings.Values.LocalTime {
		m.loc = uikit.ResolveLocation(m.info.Timezone)
	}
	m.execWindow.SetLocation(m.loc)
}

// applySettings puts a change on the Settings page into effect and saves it.
func (m *Model) applySettings() tea.Cmd {
	v := m.settings.Values
	if err := uikit.SetTheme(cmp.Or(v.Theme, uikit.Themes[0])); err != nil {
		return m.dialogs.FlashError(err.Error(), flashLong)
	}
	m.applyLocation()
	if m.saveSettings != nil {
		if err := m.saveSettings(v); err != nil {
			return m.dialogs.FlashError("Applied, but couldn't save it: "+err.Error(), flashLong)
		}
	}
	return nil
}

// taskLoc is the task's own timezone when set, else the daemon's, unless Settings
// picks this computer's. task may be nil.
func (m *Model) taskLoc(task *model.Task) *time.Location {
	if task == nil || task.Timezone == "" || m.settings.Values.LocalTime {
		return m.loc
	}
	loc, ok := m.taskZones[task.Timezone]
	if !ok {
		loc = uikit.ResolveLocation(task.Timezone)
		m.taskZones[task.Timezone] = loc
	}
	return loc
}

// taskHeader is the one value the header, the help bar and the r/s keys read.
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

func lookup[V any](values map[string]V, key string) *V {
	v, ok := values[key]
	if !ok {
		return nil
	}
	return &v
}

func (m *Model) nextRun(name string) *time.Time { return lookup(m.nextRuns, name) }

func (m *Model) isPaused(name string) bool {
	_, ok := m.info.PausedTasks[name]
	return ok
}

// taskUsage is nil when nothing of the task is running or measured.
func (m *Model) taskUsage(name string) *model.ResourceUsage { return lookup(m.info.TaskUsage, name) }

// runUsage is nil when the run isn't running or measured.
func (m *Model) runUsage(id string) *model.ResourceUsage { return lookup(m.info.RunUsage, id) }

func (m *Model) isSingleInstanceService(name string) bool {
	task := m.taskDisplayByName(name)
	return task != nil && task.Kind.IsService() && task.Instances <= 1
}

func (m *Model) isService(name string) bool {
	task := m.taskDisplayByName(name)
	return task != nil && task.Kind.IsService()
}

// serviceInstances is the configured instance count, 0 for a non-service.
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

func (m *Model) autoOpenService(taskName string) tea.Cmd {
	if !m.isSingleInstanceService(taskName) {
		return nil
	}
	if run := m.execWindow.LatestRunning(taskName); run != nil {
		return m.openExecView(run)
	}
	return nil
}

func (m Model) QuitAction() uikit.QuitAction {
	return m.quitAction
}

// ShutdownErr is nil when the daemon stopped cleanly or was kept running.
func (m Model) ShutdownErr() error {
	return m.shutdownErr
}

// requestQuit leaves an attached daemon running. An owned one is shut down, after
// a confirm when task runs would be interrupted.
func (m *Model) requestQuit() tea.Cmd {
	if m.daemon == DaemonAttached {
		return func() tea.Msg { return uikit.QuitMsg{Action: uikit.QuitKeepDaemon} }
	}
	return m.streams.FetchBusyTasks()
}

// handleBusyTasks asks before quitting when task runs are in flight. A failed
// lookup asks too: better an extra keypress than a silently killed run.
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

// resolveTaskName picks the task to act on. An open exec view wins, since the
// sidebar doesn't know a run opened from Home.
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

// showRunParams is a no-op when the run has no resolved parameters.
func (m *Model) showRunParams() {
	if m.currentRun() == nil || len(m.execView.Run.Params) == 0 {
		return
	}
	run := m.execView.Run
	m.dialogs.Show(dlgRunParams, NewRunParamsDialog(run.TaskName, run.Params))
}

func (m *Model) hasLaunchTicket() bool {
	return m.launchTicketFunc != nil
}

// openRunByID looks in the in-memory window first, then asks the API.
func (m *Model) openRunByID(runID string) tea.Cmd {
	if run := m.execWindow.FindRun(runID); run != nil {
		return m.openExecView(run)
	}
	return m.streams.FetchRun(runID)
}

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

// openWebUI opens the browser with a launch ticket, or offers the URL to copy
// without a graphical session.
func (m *Model) openWebUI() tea.Cmd {
	return m.openLaunchURL("/")
}

// downloadExecLog opens the raw-log endpoint in the browser with a single-use
// launch ticket, with the same fallbacks as openWebUI.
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

// openLaunchURL opens target (a same-origin path, default "/") with a launch
// ticket. A ticket redeems into a full session, so when it would travel in clear
// text over the network, a confirm dialog comes first.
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

// launchBrowserCmd mints a launch ticket and opens or offers the URL.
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

// isInsecureRemoteURL reports an http:// URL to a non-loopback host, where a
// launch ticket would be exposed on the network.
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
