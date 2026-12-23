// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/atotto/clipboard"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

// dialog is a modal overlay. Update handles a key or mouse message and reports
// a command to run and whether the dialog should close.
type dialog interface {
	Update(msg tea.Msg) (tea.Cmd, bool)
	View(screenWidth, screenHeight int) string
}

// dialogKind names a dialog slot. The order is the precedence: when several
// dialogs are open, the lowest kind renders and gets first claim on input.
type dialogKind int

const (
	dlgConfirm dialogKind = iota
	dlgParamForm
	dlgRunParams
	dlgCopy
	dlgLogHistory
	dlgNewRelease
	dlgWarnings
	dlgTaskDetail
	dlgRunDetail
	dlgHelp
	dialogKinds
)

// Flash durations: a quick acknowledgement, a passing status, an action's
// result, and an error or undo offer the operator needs time to read or act on.
const (
	flashBrief  = 2 * time.Second
	flashShort  = 3 * time.Second
	flashResult = 4 * time.Second
	flashLong   = 6 * time.Second
)

type DialogManager struct {
	open [dialogKinds]dialog

	flashMessage string
	flashExpiry  time.Time
	flashError   bool
	// undoCmd is the inverse action the current toast offers. It expires with the
	// flash, and a plain Flash clears it.
	undoCmd tea.Cmd
}

func (dm *DialogManager) Has(k dialogKind) bool {
	return dm.open[k] != nil
}

func (dm *DialogManager) Show(k dialogKind, d dialog) {
	dm.open[k] = d
}

func (dm *DialogManager) Dismiss(k dialogKind) {
	dm.open[k] = nil
}

func (dm *DialogManager) top() (dialogKind, dialog, bool) {
	for k, d := range dm.open {
		if d != nil {
			return dialogKind(k), d, true
		}
	}
	return 0, nil, false
}

func (dm *DialogManager) confirm() *ConfirmDialog {
	d, _ := dm.open[dlgConfirm].(*ConfirmDialog)
	return d
}

func (dm *DialogManager) IsShuttingDown() bool {
	d := dm.confirm()
	return d != nil && d.shuttingDown
}

func (dm *DialogManager) StartShutdown() tea.Cmd {
	d := dm.confirm()
	if d == nil {
		return nil
	}
	return d.StartShutdown()
}

func (dm *DialogManager) UpdateSpinner(msg tea.Msg) tea.Cmd {
	d := dm.confirm()
	if d == nil {
		return nil
	}
	return d.UpdateSpinner(msg)
}

// ApplyTaskSummary feeds async health figures to the open inspector. A no-op when
// it has closed or the message is for another task.
func (dm *DialogManager) ApplyTaskSummary(msg uikit.TaskSummaryMsg) {
	if d, ok := dm.open[dlgTaskDetail].(*TaskDetailDialog); ok {
		d.ApplySummary(msg)
	}
}

// clipboardWriteAll is a var so tests can force the fallback path.
var clipboardWriteAll = clipboard.WriteAll

// CopyToClipboard opens a CopyDialog when the clipboard is unavailable.
func (dm *DialogManager) CopyToClipboard(value string) tea.Cmd {
	if err := clipboardWriteAll(value); err == nil {
		return dm.Flash("Copied", flashBrief)
	}
	dm.Show(dlgCopy, NewCopyDialog("Copy", value))
	return nil
}

// Flash shows a transient success/info toast. It clears any pending undo so a
// stale inverse can't fire after an unrelated message.
func (dm *DialogManager) Flash(msg string, duration time.Duration) tea.Cmd {
	return dm.setFlash(msg, duration, nil, false)
}

func (dm *DialogManager) FlashError(msg string, duration time.Duration) tea.Cmd {
	return dm.setFlash(msg, duration, nil, true)
}

// FlashUndo shows a toast offering an inverse action. TakeUndo (the `u` key) fires
// it, and it expires with the toast.
func (dm *DialogManager) FlashUndo(msg string, undo tea.Cmd, duration time.Duration) tea.Cmd {
	return dm.setFlash(msg, duration, undo, false)
}

func (dm *DialogManager) setFlash(msg string, duration time.Duration, undo tea.Cmd, isErr bool) tea.Cmd {
	dm.flashMessage = msg
	dm.flashExpiry = time.Now().Add(duration)
	dm.flashError = isErr
	dm.undoCmd = undo
	return tea.Tick(duration, func(time.Time) tea.Msg {
		return uikit.FlashExpiredMsg{}
	})
}

// TakeUndo returns the live toast's undo command and clears it, so it fires at
// most once. Nil when nothing is undoable.
func (dm *DialogManager) TakeUndo() tea.Cmd {
	if !dm.HasUndo() {
		return nil
	}
	cmd := dm.undoCmd
	dm.undoCmd = nil
	dm.flashMessage = ""
	return cmd
}

func (dm *DialogManager) HasUndo() bool {
	return dm.undoCmd != nil && time.Now().Before(dm.flashExpiry)
}

func (dm *DialogManager) ClearFlashIfExpired() {
	if time.Now().After(dm.flashExpiry) {
		dm.flashMessage = ""
		dm.undoCmd = nil
	}
}

func (dm *DialogManager) FlashActive() (string, bool) {
	if dm.flashMessage != "" && time.Now().Before(dm.flashExpiry) {
		return dm.flashMessage, true
	}
	return "", false
}

func (dm *DialogManager) FlashIsError() bool {
	return dm.flashError
}

func (dm *DialogManager) RenderOverlays(base string, width, height int) string {
	if _, d, ok := dm.top(); ok {
		return d.View(width, height)
	}
	return base
}
