// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package keys is the single source of truth for the TUI's keyboard help text.
//
// The same keybindings are surfaced in three places: the contextual help bar
// (tui/model_view.go), the help overlay (tui/helpdialog.go), and the
// notifications panel header (tui/views/notifications/panel.go). Defining each
// action once here means the three can never disagree about what a key does.
//
// A Binding carries both renderings an action needs: the spaced Keys/Desc the
// overlay table shows, and the compact Bar segment the width-constrained help
// bar shows. Where the bar wording is conditional (run-now vs restart) or a
// one-off (exec header hints), the bar keeps that logic inline — only the
// shared, repeated segments live here.
package keys

// Binding is one keyboard action. Keys/Desc render the overlay table row; Bar
// is the compact help-bar segment (empty when the action never appears in the
// bar). Writes marks an action a read-only session can't take, so the overlay
// leaves it out there.
type Binding struct {
	Keys   string
	Desc   string
	Bar    string
	Writes bool
}

// Section groups bindings under a heading in the help overlay.
type Section struct {
	Title    string
	Bindings []Binding
}

// Global actions available almost everywhere.
var (
	Help         = Binding{Keys: "?", Desc: "toggle this help", Bar: "? help"}
	Quit         = Binding{Keys: "q / ctrl+c", Desc: "quit", Bar: "q/^C quit"}
	NotifPanel   = Binding{Keys: "n", Desc: "go to notifications", Bar: "n notifications"}
	Warnings     = Binding{Keys: "w", Desc: "list config warnings (Home)"}
	Debug        = Binding{Keys: "`", Desc: "open / close the daemon's log (Debug)"}
	ReloadConfig = Binding{Keys: "R", Desc: "reload runwisp.toml", Bar: "R reload", Writes: true}
	SearchLogs   = Binding{Keys: "/", Desc: "search logs of the focused task"}
	// FilterTasks shares `/` with SearchLogs; it applies when the sidebar is
	// focused, SearchLogs applies in an exec view / on the main panel.
	FilterTasks = Binding{Keys: "/", Desc: "filter tasks (sidebar)", Bar: "/ filter"}
)

// Navigation between and within panels.
var (
	Move        = Binding{Keys: "↑↓ / kj", Desc: "move selection", Bar: "↑↓ navigate"}
	SwitchPanel = Binding{Keys: "←→ / hl", Desc: "switch sidebar ↔ main panel"}
	Open        = Binding{Keys: "enter", Desc: "open / activate / copy field", Bar: "enter open"}
	Back        = Binding{Keys: "esc / ⌫", Desc: "back"}
)

// Task / run actions. RunNow, Restart and Start are the conditional forms the
// bar picks between; the overlay shows the combined Run row.
var (
	Run      = Binding{Keys: "r", Desc: "run now (task) · restart / start (service)", Writes: true}
	RunNow   = Binding{Bar: "r run now"}
	Restart  = Binding{Bar: "r restart"}
	Start    = Binding{Bar: "r start"}
	Stop     = Binding{Keys: "s", Desc: "stop service · stop run (log view)", Bar: "s stop", Writes: true}
	OpenRun  = Binding{Keys: "enter", Desc: "open the selected run"}
	TaskInfo = Binding{Keys: "i", Desc: "task health, or run details in a log view", Bar: "i details"}
	Undo     = Binding{Keys: "u", Desc: "undo the last action (while the toast shows)", Bar: "u undo", Writes: true}
	// Pause and Resume are the two bar forms of `p`, like RunNow and Restart.
	Pause  = Binding{Keys: "p", Desc: "pause / resume the cron schedule", Bar: "p pause", Writes: true}
	Resume = Binding{Bar: "p resume"}
)

// Dashboard keys, active while a dashboard row has focus. f, o and / drive
// the task list at the bottom of the page.
var (
	Panels     = Binding{Keys: "tab / shift+tab", Desc: "next / previous dashboard panel", Bar: "tab panels"}
	TaskFilter = Binding{Keys: "f", Desc: "next tab: all, attention, running...", Bar: "f filter"}
	TaskSort   = Binding{Keys: "o", Desc: "sort: priority, last activity, next run, name", Bar: "o sort"}
	TaskGroup  = Binding{Keys: "t", Desc: "show one group", Bar: "t group"}
	TaskSearch = Binding{Keys: "/", Desc: "search task names", Bar: "/ search"}
)

// Run-list filter action, active when the executions list is focused.
var (
	Filter = Binding{Keys: "f", Desc: "filter by status", Bar: "f filter"}
	Sort   = Binding{Keys: "o", Desc: "sort: newest, oldest, longest, shortest first", Bar: "o sort"}
)

// Run-list multi-select actions. Select/SelectAll start a selection; the rest
// act on it and only appear in the bar once one or more runs are selected.
var (
	Select      = Binding{Keys: "space", Desc: "select / deselect the run under the cursor", Bar: "space select", Writes: true}
	SelectRange = Binding{Keys: "shift+↑↓", Desc: "extend the selection up / down", Writes: true}
	SelectAll   = Binding{Keys: "a", Desc: "select all runs matching the filter", Bar: "a select all", Writes: true}
	BulkDelete  = Binding{Keys: "d", Desc: "delete selected runs (undoable)", Bar: "d delete", Writes: true}
	BulkCancel  = Binding{Keys: "c", Desc: "cancel selected runs", Bar: "c cancel", Writes: true}
	BulkRerun   = Binding{Keys: "e", Desc: "rerun selected runs", Bar: "e rerun", Writes: true}
	ClearSelect = Binding{Keys: "esc", Desc: "clear the selection", Bar: "esc clear", Writes: true}
)

// Exec-view log actions. DownloadDel counts as a write: the download needs a
// launch ticket, which a read-only session can't mint.
var (
	Retry       = Binding{Keys: "r", Desc: "retry · restart", Writes: true}
	DownloadDel = Binding{Keys: "d / D", Desc: "download log / delete run", Writes: true}
	Fullscreen  = Binding{Keys: "f", Desc: "fullscreen logs", Bar: "f fullscreen"}
	TopEnd      = Binding{Keys: "g / G", Desc: "jump to top / end"}
	Page        = Binding{Keys: "pgup / pgdn", Desc: "page through logs", Bar: "pgup/pgdn page"}
	FrameHist   = Binding{Keys: "[ / ] · enter", Desc: "previous / next redraw · frame history"}
	Find        = Binding{Keys: "ctrl+f", Desc: "find in this run's log", Bar: "^F find"}
	FindNext    = Binding{Keys: "n / N", Desc: "find: next / previous match"}
	FindEnds    = Binding{Keys: "home / end", Desc: "find: first / last match"}
	FindJump    = Binding{Keys: "pgup / pgdn", Desc: "find: jump 10% of the log"}
	Scroll      = Binding{Bar: "↑↓ scroll"}
	Pan         = Binding{Bar: "←→ pan"}
	BackToList  = Binding{Bar: "esc/⌫ back"}
	ExitFull    = Binding{Bar: "esc/f exit fullscreen"}
	ToSidebar   = Binding{Bar: "esc/← sidebar"}
	BackSidebar = Binding{Bar: "← sidebar"}
	LogJump     = Binding{Bar: "G end  g top  pgup/pgdn page"}
)

// Agent-chat actions, in an exec view that shows a chat.
var (
	ChatLog   = Binding{Keys: "c", Desc: "switch between the agent chat and the log", Bar: "c log"}
	LogChat   = Binding{Bar: "c chat"}
	Reply     = Binding{Keys: "enter", Desc: "reply to the agent · open the picked step", Bar: "enter reply", Writes: true}
	Steps     = Binding{Keys: "[ / ]", Desc: "previous / next step of the agent", Bar: "[ ] steps"}
	Approve   = Binding{Keys: "←→ · enter", Desc: "answer the agent's question", Bar: "←→ answer", Writes: true}
	SignIn    = Binding{Keys: "L", Desc: "sign the agent in, when it isn't", Bar: "L sign in", Writes: true}
	SendReply = Binding{Keys: "enter", Desc: "send", Bar: "enter send"}
	NewLine   = Binding{Keys: "shift+enter / ^J", Desc: "new line in a reply", Bar: "shift+enter/^J new line", Writes: true}
)

// Run Now parameter dialog actions.
var (
	FlagToggle  = Binding{Keys: "space / ←→", Desc: "toggle a flag on/off", Writes: true}
	ChooseOpt   = Binding{Keys: "←→ / hl", Desc: "choose an option", Writes: true}
	IncludeOmit = Binding{Keys: "ctrl+t", Desc: "include empty / omit value", Writes: true}
	RunCancel   = Binding{Keys: "enter", Desc: "run · esc cancel", Writes: true}
)

// Notifications page actions. Navigation reuses Move; these add the
// page-specific actions.
var (
	NotifOpen    = Binding{Keys: "enter", Desc: "open the run", Bar: "enter open"}
	NotifRead    = Binding{Keys: "r", Desc: "mark read", Bar: "r mark read", Writes: true}
	NotifReadAll = Binding{Keys: "a", Desc: "mark all read", Bar: "a all read", Writes: true}
)

// OverlaySections is the help overlay's full reference table, in display order.
// Each row's Keys/Desc come from the bindings above, so the overlay and the
// contextual bars are guaranteed consistent.
var OverlaySections = []Section{
	{Title: "Global", Bindings: []Binding{Help, Quit, NotifPanel, Warnings, ReloadConfig, SearchLogs, Debug}},
	{Title: "Navigate", Bindings: []Binding{Move, SwitchPanel, Panels, Open, Back, FilterTasks}},
	{Title: "Dashboard tasks", Bindings: []Binding{TaskFilter, TaskSort, TaskGroup, TaskSearch}},
	{Title: "Task", Bindings: []Binding{Run, Stop, Pause, OpenRun, TaskInfo, Undo}},
	{Title: "Run list", Bindings: []Binding{Filter, Sort, Select, SelectRange, SelectAll, BulkDelete, BulkCancel, BulkRerun, ClearSelect}},
	{Title: "Exec view", Bindings: []Binding{Retry, DownloadDel, Fullscreen, TopEnd, Page, FrameHist, Find, FindNext, FindEnds, FindJump}},
	{Title: "Agent chat", Bindings: []Binding{ChatLog, Reply, NewLine, Approve, Steps, SignIn}},
	{Title: "Run dialog", Bindings: []Binding{FlagToggle, ChooseOpt, IncludeOmit, RunCancel}},
	{Title: "Notifications", Bindings: []Binding{NotifOpen, NotifRead, NotifReadAll}},
}
