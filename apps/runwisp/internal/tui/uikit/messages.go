// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package uikit

import (
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
)

type Page int

const (
	PageHome Page = iota
	PageRuns
	PageNotifications
	PageInfo
	PageSettings
	PageDebug
)

func (p Page) String() string {
	switch p {
	case PageHome:
		return "Dashboard"
	case PageRuns:
		return "Runs"
	case PageNotifications:
		return "Notifications"
	case PageInfo:
		return "Info"
	case PageSettings:
		return "Settings"
	case PageDebug:
		return "Debug"
	default:
		return "Unknown"
	}
}

type PanelFocus int

const (
	PanelSidebar PanelFocus = iota
	PanelMain
)

type TickMsg struct{}

type ExecListItem struct {
	Run      model.Run
	Duration string
}

type DebugLogMsg struct {
	Message string
}

type TriggerRunMsg struct {
	TaskName string
	Run      *model.Run
	Err      error
	Retry    bool
}

type StopRunMsg struct {
	TaskName string
	Err      error
}

type DeleteRunMsg struct {
	RunID    string
	TaskName string
	Err      error
}

// BulkActionMsg is the result of a bulk delete, restore, cancel or rerun, or an
// undo. Action is the past-tense verb for the toast.
type BulkActionMsg struct {
	Action   string
	Affected int
	Err      error
}

// BulkDeleteResultMsg is separate from BulkActionMsg so the handler can offer an
// undo. Restore reverses the delete, and is only offered for explicit IDs: a
// MatchAll filter could revive runs deleted earlier.
type BulkDeleteResultMsg struct {
	Affected int
	Restore  model.RunSelector
	Err      error
}

type RestartServiceMsg struct {
	TaskName string
	Err      error
}

type StopServiceMsg struct {
	TaskName string
	Err      error
}

type SchedulePauseMsg struct {
	TaskName string
	Paused   bool
	Err      error
}

// TaskStateMsg is the live per-task state of an /api/tasks read, keyed by name.
type TaskStateMsg struct {
	NextRuns  map[string]time.Time
	Paused    map[string]time.Time
	Usage     map[string]model.ResourceUsage
	Stopped   map[string]bool
	LastRuns  map[string]model.Run
	LastEnded map[string]model.Run
	Services  map[string]model.ServiceStatus
	Commands  map[string]string
	Err       error
}

// BusyTasksMsg names the tasks with a pending or running run, fetched on quit.
type BusyTasksMsg struct {
	Tasks []string
	Err   error
}

type QuitAction int

const (
	QuitKeepDaemon QuitAction = iota
	QuitShutdownDaemon
)

type QuitMsg struct {
	Action QuitAction
}

type FlashExpiredMsg struct{}

type SSEConnectedMsg struct {
	Ch <-chan apiclient.RunStreamEvent
}

type SSEEventMsg struct {
	Event apiclient.RunStreamEvent
}

// SSEDisconnectedMsg signals that the SSE stream dropped or connecting it failed.
// Either way the model subscribes again.
type SSEDisconnectedMsg struct{ Err error }

type ExecWindowFetchedMsg struct {
	Items  []ExecListItem
	Offset int
	Total  int
	// Gen is the window generation the page was fetched under; a page from before a
	// filter change is dropped.
	Gen uint64
}

type LogOlderLoadedMsg struct {
	RunID string
	Lines []server.LogLineEntry
	Total int64
	// FirstAvailable is the lowest line a rotated log still holds.
	FirstAvailable int64
	Err            error
}

// LogTailLoadedMsg delivers the initial tail page for a run's log.
type LogTailLoadedMsg struct {
	RunID     string
	Lines     []server.LogLineEntry
	Finalized bool
}

type LogStreamConnectedMsg struct {
	RunID string
	Ch    <-chan apiclient.LogStreamMsg
}

type LogStreamMsg struct {
	RunID string
	apiclient.LogStreamMsg
}

type LogDoneMsg struct {
	RunID string
}

type ReconnectLogMsg struct {
	RunID string
}

type SystemStatsMsg struct {
	Stats *model.SystemStats
	Err   error
}

type DaemonInfoMsg struct {
	Info *model.DaemonInfo
	Err  error
}

// ReloadResultMsg is the outcome of a config reload. Info is the /api/daemon read
// that follows it, nil when either failed.
type ReloadResultMsg struct {
	Result *model.ReloadResult
	Info   *model.DaemonInfo
	Err    error
}

type MetricsHistoryMsg struct {
	Samples []model.MetricsSample
	Err     error
}

type DashboardRunsMsg struct {
	Running []model.Run
	Total   int64
	Err     error
}

type RunActivityMsg struct {
	Activity *model.RunActivity
	Err      error
}

// ActivityRefetchMsg asks for the activity chart once run events settle; only the
// newest Gen fetches.
type ActivityRefetchMsg struct{ Gen int }

// TaskSummaryMsg delivers a task's health figures. Total is all-time; the rest
// covers the most recent Window runs. LastFailure is an end time. Usual is the
// median measured usage and UsualDuration the median wall time, nil without data.
type TaskSummaryMsg struct {
	TaskName      string
	Total         int64
	Success       int
	Failed        int
	Other         int
	Window        int
	LastFailure   *time.Time
	Usual         *RunUsage
	UsualDuration *time.Duration
	Err           error
}

type DaemonLogConnectedMsg struct {
	Ch <-chan string
}

type DaemonLogLineMsg struct {
	Line string
}

type DaemonLogDisconnectedMsg struct{}

type OpenBrowserMsg struct {
	URL           string // launch URL (empty only if ticket generation failed)
	BrowserOpened bool   // true when openBrowser was called and returned nil
	Err           error  // ticket generation error or browser open error
}

type ShutdownDoneMsg struct {
	Err error
}

// OpenRunMsg opens the exec view for a run that had to be looked up. Err is set,
// and Run nil, when the lookup failed.
type OpenRunMsg struct {
	Run   *model.Run
	RunID string
	Err   error
}

// NotificationUnreadCountMsg seeds the badge at startup, since older unread items
// can live beyond the loaded page.
type NotificationUnreadCountMsg struct {
	Count int64
	Err   error
}

// NotificationsLoadedMsg delivers a page of notifications. Resync marks a
// reconnect refresh, which also updates existing rows.
type NotificationsLoadedMsg struct {
	Items  []server.NotificationDTO
	Err    error
	Resync bool
}

// NotificationReadStateMsg is the result of a mark-read or mark-unread. The local
// update came first, so this only handles failures.
type NotificationReadStateMsg struct {
	ID   string
	Read bool
	Err  error
}

// NotificationBoundaryFlashClearedMsg repaints the panel once a boundary flash
// has elapsed.
type NotificationBoundaryFlashClearedMsg struct{}

// LogLineHistoryMsg delivers the frames an anchor line went through, nil when none
// are available. Committed is the line's final text.
type LogLineHistoryMsg struct {
	RunID     string
	Line      int64
	Frames    [][]string
	Committed string
	Err       error
}
