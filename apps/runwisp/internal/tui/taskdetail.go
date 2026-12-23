// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"fmt"
	"image/color"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/home"
)

// taskHealth reads as "loading" until a TaskSummaryMsg fills it in.
type taskHealth struct {
	loaded  bool
	summary uikit.TaskSummaryMsg
}

// TaskDetailDialog is the task inspector: run command, definition and recent
// health. `c` expands the command into a full-width view.
type TaskDetailDialog struct {
	taskName string
	task     *model.Task
	// command is empty for container and compose tasks, or before the first
	// /api/tasks poll.
	command string
	health  taskHealth
	scroll  modalScroll
	// commandOpen shows the command view, which keeps its own scroll so closing it
	// returns to the same spot.
	commandOpen   bool
	commandScroll modalScroll
	paused        bool
	nextRun       *time.Time
	loc           *time.Location
}

// NewTaskDetailDialog accepts a nil task (definition not cached), and then shows
// only the name and health.
func NewTaskDetailDialog(taskName string, task *model.Task) *TaskDetailDialog {
	return &TaskDetailDialog{taskName: taskName, task: task}
}

// ApplySummary ignores a stale fetch for another task.
func (d *TaskDetailDialog) ApplySummary(msg uikit.TaskSummaryMsg) {
	if msg.TaskName != d.taskName {
		return
	}
	d.health = taskHealth{loaded: true, summary: msg}
}

func (d *TaskDetailDialog) Update(msg tea.Msg) (tea.Cmd, bool) {
	scroll := &d.scroll
	if d.commandOpen {
		scroll = &d.commandScroll
	}
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		switch key := msg.String(); {
		case d.commandOpen && (key == "c" || key == "esc" || key == "q"):
			d.commandOpen = false
		case key == "i" || key == "esc" || key == "enter" || key == "q":
			return nil, true
		case key == "c" && d.command != "":
			d.commandOpen = true
		default:
			scroll.handleKey(key)
		}
	case tea.MouseWheelMsg:
		scroll.handleWheel(msg)
	case tea.MouseClickMsg:
		if d.commandOpen {
			d.commandOpen = false
			return nil, false
		}
		return nil, true
	}
	return nil, false
}

func (d *TaskDetailDialog) View(screenWidth, screenHeight int) string {
	if d.commandOpen {
		return d.commandView(screenWidth, screenHeight)
	}
	// Fits the longest label ("Manual trigger", "Manual control") plus a gap.
	const labelCol = 16
	dialogWidth, innerWidth := modalDimensions(screenWidth, 58, 44)

	row := func(label, value string, color color.Color) string {
		return taskDetailRow(label, value, color, labelCol, innerWidth)
	}

	body := d.descriptionLines(innerWidth)
	body = append(body, modalEmptyLine(innerWidth))
	closeHint := "i / esc close"
	if d.command != "" {
		body = append(body, modalSectionLine("Command", innerWidth))
		body = append(body, commandPreviewLines(d.command, innerWidth)...)
		body = append(body, modalEmptyLine(innerWidth))
		closeHint = "c full command · " + closeHint
	}
	body = append(body, d.definitionRows(row)...)
	if retention := d.retentionRows(row); len(retention) > 0 {
		body = append(body, modalEmptyLine(innerWidth), modalSectionLine("Output and retention", innerWidth))
		body = append(body, retention...)
	}
	body = append(body,
		modalEmptyLine(innerWidth),
		modalSectionLine("Recent health", innerWidth),
	)
	body = append(body, d.healthRows(row)...)

	lines := d.scroll.card(d.taskName, uikit.ColorTextBright, body, closeHint, innerWidth, screenHeight)
	return renderModalBox(screenWidth, screenHeight, dialogWidth, uikit.ColorPrimary, lines).view
}

// commandView shows the whole script as wide as the screen allows.
func (d *TaskDetailDialog) commandView(screenWidth, screenHeight int) string {
	dialogWidth, innerWidth := modalDimensions(screenWidth, screenWidth, 44)
	lines := d.commandScroll.card(d.taskName+" · command", uikit.ColorTextBright, commandLines(d.command, innerWidth), "c / esc back", innerWidth, screenHeight)
	return renderModalBox(screenWidth, screenHeight, dialogWidth, uikit.ColorPrimary, lines).view
}

const maxDescriptionLines = 3

func (d *TaskDetailDialog) descriptionLines(innerWidth int) []string {
	if d.task == nil || strings.TrimSpace(d.task.Description) == "" {
		return nil
	}
	wrapped := strings.Split(ansi.Wrap(strings.TrimSpace(d.task.Description), innerWidth-4, ""), "\n")
	if len(wrapped) > maxDescriptionLines {
		wrapped = wrapped[:maxDescriptionLines]
		wrapped[maxDescriptionLines-1] = uikit.TruncateToWidth(wrapped[maxDescriptionLines-1]+"…", innerWidth-4)
	}
	out := make([]string, len(wrapped))
	for i, l := range wrapped {
		out[i] = modalSurfaceLine(l, innerWidth, uikit.ColorTextMuted, false)
	}
	return out
}

// commandPreviewLines shows the command's first rows, each clipped, then a pointer
// to the full view when anything was cut.
func commandPreviewLines(command string, innerWidth int) []string {
	src := strings.Split(strings.TrimRight(command, "\n"), "\n")
	shown := src[:min(len(src), commandPreviewRows)]
	clipped := len(src) > len(shown)
	out := make([]string, 0, len(shown)+1)
	for _, l := range shown {
		if ansi.StringWidth(l) > innerWidth {
			clipped = true
		}
		out = append(out, modalLeftLine(uikit.TruncateToWidth(l, innerWidth), innerWidth, uikit.ColorText))
	}
	if clipped {
		more := "press c for the full command"
		if hidden := len(src) - len(shown); hidden > 0 {
			more = fmt.Sprintf("… %d more lines · %s", hidden, more)
		}
		out = append(out, modalLeftLine(more, innerWidth, uikit.ColorTextMuted))
	}
	return out
}

const commandPreviewRows = 3

// commandLines wraps the whole command, keeping its own breaks and indentation.
func commandLines(command string, innerWidth int) []string {
	wrapped := strings.Split(ansi.Wrap(strings.TrimRight(command, "\n"), innerWidth, ""), "\n")
	out := make([]string, len(wrapped))
	for i, l := range wrapped {
		out[i] = modalLeftLine(l, innerWidth, uikit.ColorText)
	}
	return out
}

// definitionRows shows only fields that carry information.
func (d *TaskDetailDialog) definitionRows(row func(label, value string, color color.Color) string) []string {
	task := d.task
	if task == nil {
		return []string{row("", "definition unavailable", uikit.ColorTextMuted)}
	}

	var out []string
	add := func(label, value string) {
		if value != "" {
			out = append(out, row(label, value, uikit.ColorText))
		}
	}

	d.kindRows(add)
	if timeout := task.TimeoutValue(); timeout > 0 {
		add("Timeout", textutil.FormatDuration(timeout))
	}
	add("Group", task.Group)
	if task.Triggerable() {
		add("Manual trigger", "enabled")
	}
	if len(task.DependsOn) > 0 {
		add("Depends on", strings.Join(task.DependsOn, ", "))
	}
	if task.Compose != nil {
		ref := task.Compose.File
		switch {
		case ref == "":
			// The sidecar form: no file, a service of RunWisp's own project.
			ref = task.Compose.Service
		case task.Compose.Service != "":
			ref += " (" + task.Compose.Service + ")"
		}
		add("Compose", ref)
	}
	if task.Source.Promotable() {
		// Two rows because the value column clips at around 40 cells. The TUI only names
		// the promote command; writing TOML is the CLI's job.
		add("Source", taskSourceLabel(task.Source, task.SourceFile))
		add("Promote", "runwisp promote "+task.Name)
	}
	if len(task.Parameters) > 0 {
		add("Parameters", strings.Join(paramNames(task.Parameters), ", "))
	}
	return out
}

func (d *TaskDetailDialog) kindRows(add func(label, value string)) {
	task := d.task
	if task.Kind.IsService() {
		add("Kind", "service")
		add("Instances", strconv.Itoa(max(task.Instances, 1)))
		add("Restart", string(task.Restart))
		if !task.ManuallyControllable() {
			add("Manual control", "locked (edit runwisp.toml + reload)")
		}
		return
	}
	add("Kind", "task")
	add("Schedule", uikit.ScheduleLabel(task))
	if d.paused {
		add("Next run", "paused")
	} else {
		add("Next run", home.NextRunLabel(d.nextRun, d.loc))
	}
	if task.MaxConcurrent > 0 {
		add("Concurrency", fmt.Sprintf("max %d · %s", task.MaxConcurrent, overlapLabel(task.OnOverlap)))
	}
	add("Catch-up", catchUpLabel(task.CatchUpValue()))
}

// retentionRows skips limits that aren't set.
func (d *TaskDetailDialog) retentionRows(row func(label, value string, color color.Color) string) []string {
	task := d.task
	if task == nil {
		return nil
	}
	var out []string
	if task.LogMaxSize > 0 {
		limit := config.FormatByteSize(task.LogMaxSize)
		if task.LogOnFull != "" {
			limit += " · " + task.LogOnFull
		}
		out = append(out, row("Log limit", limit, uikit.ColorText))
	}
	if task.KeepRuns != nil {
		out = append(out, row("Keep runs", strconv.Itoa(*task.KeepRuns), uikit.ColorText))
	}
	if task.KeepSkips != nil {
		out = append(out, row("Keep skips", strconv.Itoa(*task.KeepSkips), uikit.ColorText))
	}
	if task.KeepFor > 0 {
		out = append(out, row("Keep for", retentionLabel(task.KeepFor), uikit.ColorText))
	}
	return out
}

// retentionLabel renders whole days as "120d", not "2880h".
func retentionLabel(d time.Duration) string {
	const day = 24 * time.Hour
	if d%day == 0 {
		return fmt.Sprintf("%dd", d/day)
	}
	return textutil.FormatDuration(d)
}

func catchUpLabel(n int) string {
	switch {
	case n <= 0:
		return "skip"
	case n == 1:
		return "most recent"
	default:
		return fmt.Sprintf("up to %d", n)
	}
}

func (d *TaskDetailDialog) healthRows(row func(label, value string, color color.Color) string) []string {
	if !d.health.loaded {
		return []string{row("", "loading…", uikit.ColorTextMuted)}
	}
	s := d.health.summary
	if s.Err != nil {
		return []string{row("", "unavailable", uikit.ColorTextMuted)}
	}

	out := []string{row("Total runs", strconv.FormatInt(s.Total, 10), uikit.ColorText)}
	if s.Window == 0 {
		return append(out, row("", "no runs yet", uikit.ColorTextMuted))
	}

	breakdown := modalSeg(fmt.Sprintf("%d ok", s.Success), uikit.ColorSuccess) +
		modalSeg(" · ", uikit.ColorTextMuted) +
		modalSeg(fmt.Sprintf("%d failed", s.Failed), failureColor(s.Failed))
	if s.Other > 0 {
		breakdown += modalSeg(fmt.Sprintf(" · %d other", s.Other), uikit.ColorTextMuted)
	}
	out = append(out, row(fmt.Sprintf("Last %d", s.Window), breakdown, uikit.ColorText))

	if rate, ok := successRate(s.Success, s.Failed); ok {
		out = append(out, row("Success rate", rate, uikit.ColorText))
	}
	if s.LastFailure != nil {
		out = append(out, row("Last failure", uikit.FormatWhen(*s.LastFailure, time.Now(), d.loc), uikit.ColorWarning))
	} else {
		out = append(out, row("Last failure", "none", uikit.ColorSuccess))
	}
	if s.UsualDuration != nil {
		out = append(out, row("Usual duration", uikit.FormatElapsed(*s.UsualDuration), uikit.ColorText))
	}
	if s.Usual != nil {
		// The median, so one runaway run doesn't skew what is "usual".
		out = append(out,
			row("Usual CPU", uikit.FormatCPUTime(s.Usual.CPUMs), uikit.ColorText),
			row("Usual memory", config.FormatByteSize(s.Usual.MemBytes), uikit.ColorText))
	}
	return out
}

// overlapLabel shows the effective default for a zero value.
func overlapLabel(p model.ConcurrencyPolicy) string {
	if p == "" {
		return "queue"
	}
	return string(p)
}

func failureColor(failed int) color.Color {
	if failed == 0 {
		return uikit.ColorTextMuted
	}
	return uikit.ColorError
}

// successRate is false when nothing has finished yet.
func successRate(success, failed int) (string, bool) {
	decided := success + failed
	if decided == 0 {
		return "", false
	}
	return fmt.Sprintf("%d%%", success*100/decided), true
}

// taskSourceLabel names where a promotable task is defined. A crontab shows only
// its basename, since the leading path would clip; staged tasks keep the short
// staging path.
func taskSourceLabel(source model.TaskSource, file string) string {
	if source != model.SourceCron {
		return config.StagingRelPath() + " (staged)"
	}
	if file == "" {
		return "a crontab (cron)"
	}
	return filepath.Base(file) + " (cron)"
}

func paramNames(params []model.TaskParam) []string {
	names := make([]string, len(params))
	for i := range params {
		names[i] = params[i].Key
	}
	return names
}

// taskDetailRow clips the value, so a long one can't wrap and break the modal.
func taskDetailRow(label, value string, valueColor color.Color, labelCol, innerWidth int) string {
	labelCell := uikit.OnBg(uikit.ColorBgLight, uikit.ColorTextMuted).
		Style().Width(labelCol).
		Render(label)
	value = uikit.TruncateToWidth(value, innerWidth-labelCol)
	valueCell := uikit.OnBg(uikit.ColorBgLight, valueColor).
		Render(value)
	return uikit.PadLine(labelCell+valueCell, innerWidth, uikit.ColorBgLight)
}
