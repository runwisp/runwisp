// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"fmt"
	"image/color"
	"strconv"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

// RunDetailDialog is the run inspector: facts the exec view's thin header omits.
// On a retry it can jump to the run it retried.
type RunDetailDialog struct {
	run           *model.Run
	isService     bool
	instanceCount int
	// outputRedirect is where the task's command sends output RunWisp can't capture.
	outputRedirect string
	// loc is the daemon's timezone.
	loc *time.Location
}

// NewRunDetailDialog requires a non-nil run.
func NewRunDetailDialog(run *model.Run, isService bool, instanceCount int) *RunDetailDialog {
	return &RunDetailDialog{run: run, isService: isService, instanceCount: instanceCount}
}

// ParentRef returns the id of the run this one retried, if any.
func (d *RunDetailDialog) ParentRef() (runID string, ok bool) {
	if d.run == nil || d.run.RetryOfRunID == nil {
		return "", false
	}
	return *d.run.RetryOfRunID, true
}

// Update reports whether to close. Enter is left to the interceptor, which may
// open the parent run.
func (d *RunDetailDialog) Update(msg tea.Msg) (tea.Cmd, bool) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		switch msg.String() {
		case "i", "esc", "q":
			return nil, true
		}
	case tea.MouseClickMsg:
		return nil, true
	}
	return nil, false
}

func (d *RunDetailDialog) View(screenWidth, screenHeight int) string {
	const labelCol = 14
	dialogWidth, innerWidth := modalDimensions(screenWidth, 60, 44)
	run := d.run

	row := func(label, value string, color color.Color) string {
		return taskDetailRow(label, value, color, labelCol, innerWidth)
	}

	title := run.TaskName
	if d.instanceCount > 1 {
		title = fmt.Sprintf("%s #%d", run.TaskName, run.InstanceIndex+1)
	}

	lines := modalHeader(title, innerWidth, uikit.ColorTextBright)
	lines = append(lines, d.facts(row)...)
	_, hasParent := d.ParentRef()
	footer := "esc close"
	if hasParent {
		footer = "enter open parent · esc close"
	}
	lines = append(lines, modalFooter(footer, innerWidth)...)
	return renderModalBox(screenWidth, screenHeight, dialogWidth, uikit.ColorPrimary, lines).view
}

// facts omits rows that don't apply, such as the exit code of an active run.
func (d *RunDetailDialog) facts(row func(label, value string, color color.Color) string) []string {
	run := d.run
	status := run.DisplayStatus()
	out := []string{
		row("Status", uikit.StatusLabel(status), uikit.StatusColor(status)),
		row("Run ID", run.ID, uikit.ColorText),
	}
	if run.NeverStarted() {
		out = append(out, row("Exit code", "didn't start", uikit.ColorError))
	} else if run.Status == model.PhaseEnded {
		out = append(out, row("Exit code", strconv.Itoa(run.ExitCode()), exitCodeColor(run.ExitCode())))
	}
	out = append(out, row("Triggered", string(run.TriggeredBy), uikit.ColorText))
	if d.isService || d.instanceCount > 1 {
		out = append(out, row("Instance", fmt.Sprintf("#%d", run.InstanceIndex+1), uikit.ColorText))
	}
	if run.RetryAttempt > 0 {
		out = append(out, row("Retry", fmt.Sprintf("attempt %d", run.RetryAttempt), uikit.ColorWarning))
	}
	if run.RetryOfRunID != nil {
		out = append(out, row("Retry of", *run.RetryOfRunID, uikit.ColorText))
	}
	started := run.StartedAt
	if started == nil {
		started = &run.CreatedAt
	}
	out = append(out, row("Started", d.formatRunTime(started), uikit.ColorText))
	if run.EndedAt != nil {
		out = append(out, row("Ended", d.formatRunTime(run.EndedAt), uikit.ColorText))
	}
	out = append(out, row("Duration", uikit.FormatDuration(*run), uikit.ColorText))
	if run.PeakMemoryBytes != nil {
		out = append(out, row("Peak memory", config.FormatByteSize(*run.PeakMemoryBytes), uikit.ColorText))
	}
	if run.CPUTimeMs != nil {
		out = append(out, row("CPU time", (time.Duration(*run.CPUTimeMs)*time.Millisecond).String(), uikit.ColorText))
	}
	if lines, ok := run.OutputLines(); ok {
		summary := outputSummary(lines, *run.StderrLines)
		if lines == 0 && d.outputRedirect != "" {
			summary = redirectSummary(d.outputRedirect)
		}
		out = append(out, row("Output", summary, uikit.ColorText))
	}
	if len(run.Params) > 0 {
		out = append(out, row("Params", strconv.Itoa(len(run.Params)), uikit.ColorTextMuted))
	}
	return out
}

// redirectSummary says where redirected output went, so an empty log doesn't read
// as a run that printed nothing.
func redirectSummary(target string) string {
	if target == "/dev/null" {
		return "discarded (/dev/null)"
	}
	return "sent to " + target + ", not captured"
}

// outputSummary is how much a run printed: "none", "12 lines", or
// "12 lines, 3 on stderr".
func outputSummary(lines, stderr int64) string {
	switch {
	case lines == 0:
		return "none"
	case stderr == 0:
		return uikit.FormatLines(lines)
	case stderr == lines:
		return uikit.FormatLines(lines) + ", all on stderr"
	}
	return fmt.Sprintf("%s, %d on stderr", uikit.FormatLines(lines), stderr)
}

func exitCodeColor(code int) color.Color {
	if code == 0 {
		return uikit.ColorSuccess
	}
	return uikit.ColorError
}

func (d *RunDetailDialog) formatRunTime(t *time.Time) string {
	if t == nil {
		return "—"
	}
	return uikit.FormatTimestamp(*t, d.loc)
}
