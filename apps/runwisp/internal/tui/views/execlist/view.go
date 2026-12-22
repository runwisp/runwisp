// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package execlist

import (
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/chatpane"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/logpane"
)

// MaxLogLines caps stored log lines to avoid unbounded memory growth.
const MaxLogLines = 100_000

// LogTailLines is the initial tail window when opening a run's log stream.
const LogTailLines = 1000

type HeaderFocusItem int

const (
	HeaderFocusNone HeaderFocusItem = iota
	HeaderFocusBack
	HeaderFocusAction
	HeaderFocusStarted
	HeaderFocusDuration
	HeaderFocusParams
	// HeaderFocusView switches between the chat and the log.
	HeaderFocusView
	HeaderFocusID
	HeaderFocusDelete
)

type Action int

const (
	ActionNone Action = iota
	ActionStop
	ActionRetry
	// ActionStopService cancels every instance of a service and marks
	// it operator-stopped (in-memory for the daemon's lifetime).
	ActionStopService
	// ActionRestartService re-spawns a stopped service or restarts a
	// running one.
	ActionRestartService
)

type headerHitBox struct {
	item HeaderFocusItem
	x0   int
	x1   int
	y    int
}

type execHeaderLayout struct {
	hitBoxes []headerHitBox
}

func (l *execHeaderLayout) reset() {
	l.hitBoxes = l.hitBoxes[:0]
}

func (l *execHeaderLayout) add(item HeaderFocusItem, x0, x1, y int) {
	l.hitBoxes = append(l.hitBoxes, headerHitBox{
		item: item,
		x0:   x0,
		x1:   x1,
		y:    y,
	})
}

func (l *execHeaderLayout) hitAt(x, y int) HeaderFocusItem {
	for _, hitBox := range l.hitBoxes {
		if hitBox.y == y && x >= hitBox.x0 && x < hitBox.x1 {
			return hitBox.item
		}
	}
	return HeaderFocusNone
}

type ExecView struct {
	Run  *model.Run
	Pane logpane.Pane
	// Chat is the agent chat the run is a turn of, nil when it has none. It shows
	// in place of the log unless ShowLog is set.
	Chat           *chatpane.Model
	ShowLog        bool
	focused        bool
	fullscreen     bool
	HeaderFocus    HeaderFocusItem
	HoveredHeader  HeaderFocusItem
	headerLayout   execHeaderLayout
	TaskIsService  bool
	serviceStopped bool
	// paramsHidden is set by View when the Params chip didn't fit the header
	// width, so keyboard navigation skips it.
	paramsHidden bool
	LoadingOlder bool
	// InstanceCount is the task's currently configured instance count. When it
	// exceeds 1 the header shows a 1-based #N instance suffix.
	InstanceCount int
	// Loc is the daemon's timezone for the header's timestamps; nil means the
	// process zone.
	Loc *time.Location
	// Usage is the run's live CPU and memory use while it runs; nil when it
	// isn't running or measured.
	Usage *model.ResourceUsage
	// ReadOnly drops the Action and Delete buttons: the session can't change
	// anything.
	ReadOnly bool
}

// execHeaderHeight is the number of header lines drawn above the log in normal mode.
const execHeaderHeight = 4

func NewExecView(run *model.Run) ExecView {
	return ExecView{
		Run: run,
		Pane: logpane.NewPane(logpane.Config{
			MaxLines:    MaxLogLines,
			LineNumbers: true,
			HScroll:     true,
		}),
	}
}

func (v *ExecView) SetSize(w, h int) {
	v.Pane.SetSize(w, h)
	v.Pane.SetHeaderHeight(v.headerHeight())
	if v.Chat != nil {
		v.Chat.SetSize(w, h-v.headerHeight())
	}
}

func (v *ExecView) headerHeight() int {
	if v.fullscreen {
		return 0
	}
	return execHeaderHeight
}

// ShowsChat reports whether the chat is what shows under the header.
func (v *ExecView) ShowsChat() bool { return v.Chat != nil && !v.ShowLog }

// ChatPos turns a screen position into one in the chat.
func (v *ExecView) ChatPos(x, y int) (int, int) {
	return x - uikit.SidebarWidth, y - v.headerHeight()
}

// ToggleFullscreen flips fullscreen mode. In fullscreen, the header is hidden,
// line numbers are suppressed, and header focus/hover are cleared so the pane
// behaves as a plain scrollback buffer suited for native terminal text selection.
func (v *ExecView) ToggleFullscreen() {
	v.fullscreen = !v.fullscreen
	v.Pane.SetLineNumbers(!v.fullscreen)
	v.Pane.SetHeaderHeight(v.headerHeight())
	if v.fullscreen {
		v.HeaderFocus = HeaderFocusNone
		v.HoveredHeader = HeaderFocusNone
		v.headerLayout.reset()
	}
}

func (v *ExecView) Fullscreen() bool { return v.fullscreen }
func (v *ExecView) MaxHScroll() int  { return v.Pane.MaxHScroll() }

func (v *ExecView) SetFocused(focused bool) {
	v.focused = focused
	if v.Chat != nil && !focused {
		v.Chat.Blur()
	}
}

func (v *ExecView) HitAt(x, y int) HeaderFocusItem {
	if v.fullscreen {
		return HeaderFocusNone
	}
	return v.headerLayout.hitAt(x, y)
}

func (v *ExecView) RunID() string {
	if v.Run == nil {
		return ""
	}
	return v.Run.ID
}

func (v *ExecView) Update(msg tea.Msg) tea.Cmd {
	if !v.focused {
		return nil
	}
	keyMsg, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return nil
	}
	key := keyMsg.String()
	if v.fullscreen {
		v.Pane.HandleKeyScroll(key)
		return nil
	}
	switch key {
	case "up", "k":
		return v.handleKeyUp()
	case "down", "j":
		return v.handleKeyDown(key)
	case "left":
		return v.handleKeyLeft(key)
	case "right":
		return v.handleKeyRight(key)
	}
	v.Pane.HandleKeyScroll(key)
	return nil
}

// Header focus moves on a two-row grid:
//
//	Row 1:  Back .................... ID
//	Row 2:  Started Duration [Params] ... [Chat/Log] [Action] [Delete]
//
// The bracketed ones are optional. Up/Down cross between rows (and into what is
// under the header); Left/Right walk within a row. The buttons are the right
// end of row 2 (focus-wise, even when a narrow header draws them on the line
// below), reachable from row 1 by pressing Down on ID, and from row 2 by
// walking Right through the meta fields.

// metaRow lists what row 2 holds right now, left to right.
func (v *ExecView) metaRow() []HeaderFocusItem {
	items := []HeaderFocusItem{HeaderFocusStarted, HeaderFocusDuration}
	if v.hasParams() {
		items = append(items, HeaderFocusParams)
	}
	return append(items, v.buttons()...)
}

// buttons lists the header's buttons, left to right.
func (v *ExecView) buttons() []HeaderFocusItem {
	var items []HeaderFocusItem
	if v.Chat != nil {
		items = append(items, HeaderFocusView)
	}
	if v.hasActionButton() {
		items = append(items, HeaderFocusAction)
	}
	if v.CanDelete() {
		items = append(items, HeaderFocusDelete)
	}
	return items
}

func (v *ExecView) handleKeyUp() tea.Cmd {
	switch v.HeaderFocus {
	case HeaderFocusBack, HeaderFocusID:
	case HeaderFocusNone:
		if v.Pane.Scroll > 0 && !v.ShowsChat() {
			v.Pane.Scroll--
			v.Pane.Follow = false
		} else {
			v.HeaderFocus = HeaderFocusStarted
		}
	default:
		v.HeaderFocus = HeaderFocusID
	}
	return nil
}

func (v *ExecView) handleKeyDown(key string) tea.Cmd {
	switch v.HeaderFocus {
	case HeaderFocusBack:
		v.HeaderFocus = HeaderFocusStarted
	case HeaderFocusID:
		row := v.metaRow()
		v.HeaderFocus = row[len(row)-1]
	case HeaderFocusNone:
		v.Pane.HandleKeyScroll(key)
	default:
		v.HeaderFocus = HeaderFocusNone
	}
	return nil
}

func (v *ExecView) handleKeyLeft(key string) tea.Cmd {
	switch v.HeaderFocus {
	case HeaderFocusID:
		v.HeaderFocus = HeaderFocusBack
	case HeaderFocusBack:
	case HeaderFocusNone:
		v.Pane.HandleKeyScroll(key)
	default:
		v.walkMetaRow(-1)
	}
	return nil
}

func (v *ExecView) handleKeyRight(key string) tea.Cmd {
	switch v.HeaderFocus {
	case HeaderFocusBack:
		v.HeaderFocus = HeaderFocusID
	case HeaderFocusID:
	case HeaderFocusNone:
		v.Pane.HandleKeyScroll(key)
	default:
		v.walkMetaRow(1)
	}
	return nil
}

// walkMetaRow moves along row 2, stopping at its ends. A button that went away
// under the focus (the run ended) counts as the last one.
func (v *ExecView) walkMetaRow(dir int) {
	row := v.metaRow()
	at := slices.Index(row, v.HeaderFocus)
	if at < 0 {
		at = len(row)
	}
	v.HeaderFocus = row[min(max(at+dir, 0), len(row)-1)]
}

func (v *ExecView) Action() Action {
	if v.Run == nil || v.ReadOnly {
		return ActionNone
	}
	if v.TaskIsService {
		// Per-instance retry is not a thing — the supervisor owns the lifecycle
		// (manual retry of a single instance is not a valid operation).
		// The button toggles between stop-the-service and restart-the-service
		// based on the operator-stopped flag.
		if v.serviceStopped {
			return ActionRestartService
		}
		return ActionStopService
	}
	if v.Run.Status == model.PhaseRunning {
		return ActionStop
	}
	if v.Run.Status == model.PhasePending {
		return ActionNone
	}
	if v.Run.IsRetryable() {
		return ActionRetry
	}
	return ActionNone
}

// CanDelete reports whether the run is in a state that allows deletion
// (terminal, non-service). Delete has its own header button next to the
// primary Action, so a failed run offers both Retry and Delete.
func (v *ExecView) CanDelete() bool {
	if v.Run == nil || v.TaskIsService || v.ReadOnly {
		return false
	}
	return v.Run.Status != model.PhaseRunning && v.Run.Status != model.PhasePending
}

// SetServiceStopped tells the view whether the parent service has been
// operator-stopped. The view uses this to flip the Stop/Restart button.
func (v *ExecView) SetServiceStopped(stopped bool) { v.serviceStopped = stopped }

func (v *ExecView) hasActionButton() bool {
	return v.Action() != ActionNone
}

// hasParams reports whether the run carries any resolved parameters worth
// surfacing as the focusable header chip.
func (v *ExecView) hasParams() bool {
	return v.Run != nil && len(v.Run.Params) > 0 && !v.paramsHidden
}

func (v *ExecView) CopyableValue() string {
	return v.CopyValueFor(v.HeaderFocus)
}

func (v *ExecView) CopyValueFor(f HeaderFocusItem) string {
	if v.Run == nil {
		return ""
	}
	switch f {
	case HeaderFocusStarted:
		return uikit.FormatTimestamp(v.Run.CreatedAt, v.Loc)
	case HeaderFocusDuration:
		return uikit.FormatDuration(*v.Run)
	case HeaderFocusID:
		return v.Run.ID
	default:
		return ""
	}
}
