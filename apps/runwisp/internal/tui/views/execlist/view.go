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

const MaxLogLines = 100_000

const LogTailLines = 1000

type HeaderFocusItem int

const (
	HeaderFocusNone HeaderFocusItem = iota
	HeaderFocusBack
	HeaderFocusAction
	HeaderFocusStarted
	HeaderFocusDuration
	HeaderFocusParams
	HeaderFocusView
	HeaderFocusID
	HeaderFocusDelete
)

type Action int

const (
	ActionNone Action = iota
	ActionStop
	ActionRetry
	// ActionStopService cancels every instance and marks the service operator-stopped,
	// in memory for the daemon's lifetime.
	ActionStopService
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
	// Chat is the agent chat the run is a turn of, nil when it has none. It replaces
	// the log unless ShowLog is set.
	Chat           *chatpane.Model
	ShowLog        bool
	focused        bool
	fullscreen     bool
	HeaderFocus    HeaderFocusItem
	HoveredHeader  HeaderFocusItem
	headerLayout   execHeaderLayout
	TaskIsService  bool
	serviceStopped bool
	// paramsHidden is set by View when the Params chip didn't fit, so keyboard
	// navigation skips it.
	paramsHidden bool
	LoadingOlder bool
	// ToStart keeps paging older lines in until the log's first one is on screen.
	ToStart bool
	// Above 1, the header shows a 1-based #N instance suffix.
	InstanceCount int
	// Loc is the daemon's timezone; nil means the process zone.
	Loc *time.Location
	// Usage is live, nil when the run isn't running or measured.
	Usage *model.ResourceUsage
	// ReadOnly drops the Action and Delete buttons.
	ReadOnly bool
}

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

func (v *ExecView) ShowsChat() bool { return v.Chat != nil && !v.ShowLog }

func (v *ExecView) ChatPos(x, y int) (int, int) {
	return x - uikit.SidebarWidth, y - v.headerHeight()
}

// ToggleFullscreen hides the header and line numbers, so the pane is a plain
// scrollback suited to native text selection.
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

func (v *ExecView) Update(msg tea.Msg) {
	if !v.focused {
		return
	}
	keyMsg, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return
	}
	key := keyMsg.String()
	if v.fullscreen {
		v.Pane.HandleKeyScroll(key)
		return
	}
	switch key {
	case "up", "k":
		v.handleKeyUp()
	case "down", "j":
		v.handleKeyDown(key)
	case "left":
		v.handleKeyLeft(key)
	case "right":
		v.handleKeyRight(key)
	default:
		v.Pane.HandleKeyScroll(key)
	}
}

// Header focus moves on a two-row grid; the bracketed items are optional:
//
// 	Row 1:  Back .................... ID
// 	Row 2:  Started Duration [Params] ... [Chat/Log] [Action] [Delete]
//
// Up/Down cross between rows and into what is under the header. The buttons are
// the right end of row 2, even when a narrow header draws them on the line below.

func (v *ExecView) metaRow() []HeaderFocusItem {
	items := []HeaderFocusItem{HeaderFocusStarted, HeaderFocusDuration}
	if v.hasParams() {
		items = append(items, HeaderFocusParams)
	}
	return append(items, v.buttons()...)
}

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

func (v *ExecView) handleKeyUp() {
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
}

func (v *ExecView) handleKeyDown(key string) {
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
}

func (v *ExecView) handleKeyLeft(key string) {
	switch v.HeaderFocus {
	case HeaderFocusID:
		v.HeaderFocus = HeaderFocusBack
	case HeaderFocusBack:
	case HeaderFocusNone:
		v.Pane.HandleKeyScroll(key)
	default:
		v.walkMetaRow(-1)
	}
}

func (v *ExecView) handleKeyRight(key string) {
	switch v.HeaderFocus {
	case HeaderFocusBack:
		v.HeaderFocus = HeaderFocusID
	case HeaderFocusID:
	case HeaderFocusNone:
		v.Pane.HandleKeyScroll(key)
	default:
		v.walkMetaRow(1)
	}
}

// walkMetaRow stops at the row's ends. A button that went away under the focus
// (the run ended) counts as the last one.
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
		// A single instance can't be retried, as the supervisor owns the lifecycle. The
		// button stops or restarts the whole service.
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

// CanDelete is true for ended, non-service runs.
func (v *ExecView) CanDelete() bool {
	if v.Run == nil || v.TaskIsService || v.ReadOnly {
		return false
	}
	return v.Run.Status != model.PhaseRunning && v.Run.Status != model.PhasePending
}

func (v *ExecView) SetServiceStopped(stopped bool) { v.serviceStopped = stopped }

func (v *ExecView) hasActionButton() bool {
	return v.Action() != ActionNone
}

func (v *ExecView) hasParams() bool {
	return v.Run != nil && len(v.Run.Params) > 0 && !v.paramsHidden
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
