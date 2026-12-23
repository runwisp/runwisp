// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package runlog logs one line per run start and end, so `docker logs` and
// journald show what a headless daemon does. LogEnded lets `runwisp logs` report
// an outcome in the same words.
package runlog

import (
	"context"
	"log/slog"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// Subscribe listens to start, complete, fail and log disk pressure only; the
// other events carry nothing for an operator.
func Subscribe(bus *events.Bus) func() {
	unsubs := []func(){
		bus.Subscribe(events.EventRunStarted, logStarted),
		bus.Subscribe(events.EventRunCompleted, logCompleted),
		bus.Subscribe(events.EventRunFailed, logFailed),
		bus.Subscribe(events.EventRunLongRunning, logLongRunning),
		bus.Subscribe(events.EventRunNeedsInput, logNeedsInput),
		bus.Subscribe(events.EventLogDiskPressure, logDiskPressure),
	}
	return func() {
		for _, unsub := range unsubs {
			unsub()
		}
	}
}

func logStarted(e events.Event) {
	run, ok := runFrom(e)
	if !ok {
		return
	}
	slog.Info("run started", "task", run.TaskName, "run", run.ID)
}

func logCompleted(e events.Event) {
	run, ok := runFrom(e)
	if !ok {
		return
	}
	logSucceeded(run)
}

func logSucceeded(run *model.Run) {
	slog.Info("run succeeded",
		"task", run.TaskName, "run", run.ID,
		"exit", run.ExitCode(), "dur", runDuration(run))
}

func logFailed(e events.Event) {
	run, ok := runFrom(e)
	if !ok {
		return
	}
	// A shutdown fails every run in flight, which would spam WARN right after
	// "received signal, shutting down". Those go to DEBUG.
	level := slog.LevelWarn
	if run.EndReason != nil {
		switch *run.EndReason {
		case model.ReasonStopped, model.ReasonDaemonStopped:
			level = slog.LevelDebug
		}
	}
	logEnd(level, "run failed", run)
}

func logEnd(level slog.Level, msg string, run *model.Run) {
	args := []any{"task", run.TaskName, "run", run.ID, "exit", run.ExitCode()}
	if run.ExitCode() == exitCommandNotFound {
		args = append(args, "hint", "command not found")
	}
	args = append(args, "reason", reasonString(run), "dur", runDuration(run))
	slog.Log(context.Background(), level, msg, args...)
}

const exitCommandNotFound = 127

// LogEnded logs the end of a run the caller holds. Unlike the daemon's handler it
// keeps an operator stop at INFO, since someone reading this run's log asked how
// it ended. Only runs classified as failures warn.
func LogEnded(run *model.Run) {
	switch {
	case run.EndReason != nil && *run.EndReason == model.ReasonSuccess:
		logSucceeded(run)
	case run.IsFailure:
		logEnd(slog.LevelWarn, "run failed", run)
	default:
		logEnd(slog.LevelInfo, "run ended", run)
	}
}

func logLongRunning(e events.Event) {
	run, ok := runFrom(e)
	if !ok {
		return
	}
	slog.Warn("run still running", "task", run.TaskName, "run", run.ID,
		"elapsed", elapsedSince(run, e.Timestamp))
}

func logNeedsInput(e events.Event) {
	run, ok := runFrom(e)
	if !ok {
		return
	}
	slog.Warn("agent waits for approval", "task", run.TaskName, "run", run.ID)
}

func logDiskPressure(e events.Event) {
	dp, ok := e.Data.(events.LogDiskPressureEvent)
	if !ok {
		return
	}
	slog.Warn("log disk pressure",
		"task", dp.TaskName, "run", dp.RunID,
		"free_bytes", dp.FreeBytes, "min_free_bytes", dp.MinFreeBytes,
		"killed_task", dp.KilledTask)
}

func runFrom(e events.Event) (*model.Run, bool) {
	re, ok := e.Data.(events.RunEvent)
	if !ok || re.Run == nil {
		return nil, false
	}
	return re.Run, true
}

func reasonString(run *model.Run) string {
	if run.EndReason == nil {
		return string(model.ReasonFailed)
	}
	return string(*run.EndReason)
}

func elapsedSince(run *model.Run, now time.Time) time.Duration {
	if run.StartedAt == nil {
		return 0
	}
	return now.Sub(*run.StartedAt).Round(time.Millisecond)
}

// runDuration is 0 when the run never started.
func runDuration(run *model.Run) time.Duration {
	d, _ := run.Duration()
	return d.Round(time.Millisecond)
}
