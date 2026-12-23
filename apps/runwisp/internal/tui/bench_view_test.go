// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"fmt"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

// benchModel is a busy install on a big terminal: 40 tasks, 500 runs with
// measured usage, a dashboard with data in every panel.
func benchModel() Model {
	tasks := make([]model.Task, 40)
	for i := range tasks {
		tasks[i] = model.Task{Name: fmt.Sprintf("backup-postgres-%02d", i), Cron: "*/5 * * * *", Group: fmt.Sprintf("group-%d", i/10)}
	}
	m := newTestModel(tasks)
	nm, _ := m.Update(tea.WindowSizeMsg{Width: 200, Height: 60})
	m = nm.(Model)

	base := time.Now()
	ok, failed := model.ReasonSuccess, model.ReasonFailed
	items := make([]uikit.ExecListItem, 500)
	m.nextRuns = map[string]time.Time{}
	for i := range items {
		start := base.Add(-time.Duration(i) * time.Minute)
		end := start.Add(time.Duration(i%50) * time.Second)
		cpu, mem := int64(i%90)*10, int64(i%70)<<20
		run := model.Run{
			ID: fmt.Sprintf("01J%023d", 500-i), TaskName: tasks[i%len(tasks)].Name, Status: model.PhaseEnded, EndReason: &ok,
			CreatedAt: start, StartedAt: &start, EndedAt: &end, TriggeredBy: model.TriggeredByCron, CPUTimeMs: &cpu, PeakMemoryBytes: &mem,
		}
		if i%9 == 0 {
			run.EndReason, run.IsFailure, run.Exit = &failed, true, new(2)
		}
		items[i] = uikit.ExecListItem{Run: run, Duration: uikit.FormatDuration(run)}
		m.observeLastRuns(run)
		m.nextRuns[run.TaskName] = base.Add(time.Duration(i) * time.Second)
	}
	m.execWindow.ApplyFetch(items, 0, len(items))
	m.info.SchedulingActive = true
	act := &model.RunActivity{Since: base.Truncate(time.Hour).Add(-23 * time.Hour)}
	for i := range 24 {
		act.Buckets = append(act.Buckets, model.RunActivityBucket{Succeeded: int64(i * 7), Failed: int64(i % 5)})
	}
	m.dashboard.SetActivity(act)
	m.dashboard.SetStats(&model.SystemStats{CPUUsage: 23, MemUsage: 61, MemUsed: 4e9, MemTotal: 8e9, OS: "linux", Arch: "amd64", Host: "box"})
	return m
}

func benchLogModel() Model {
	m := benchModel()
	m.openExecView(m.execWindow.FindRun(m.execWindow.Item(0).Run.ID))
	for i := range 2000 {
		m.execView.Pane.AppendLogLine(int64(i), "stdout", benchLogLine(i), 0)
	}
	return m
}

func benchLogLine(i int) string {
	return fmt.Sprintf("\x1b[32mINFO\x1b[0m 2026-12-22T10:00:00Z worker processed batch %d of 5000 in 12ms \x1b[2m(queue=default)\x1b[0m", i)
}

// BenchmarkFullView guards the per-frame render cost — the work Bubble Tea runs
// on every message. Bubble Tea flushes to the terminal at 60fps, so this must
// stay comfortably under ~16ms; a regression here is what makes scrolling lag.
func BenchmarkFullView(b *testing.B) {
	pages := map[string]func() Model{
		"dashboard": benchModel,
		"runs": func() Model {
			m := benchModel()
			m.sidebar.Select(uikit.PageRuns, "")
			m.updateLayout()
			return m
		},
		"log": benchLogModel,
	}
	for name, build := range pages {
		b.Run(name, func(b *testing.B) {
			m := build()
			b.ReportAllocs()
			for b.Loop() {
				_ = m.View()
			}
		})
	}
}
