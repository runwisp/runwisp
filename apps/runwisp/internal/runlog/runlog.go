// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package runlog emits one concise slog line per run lifecycle transition for
// the headless daemon. Without it a `docker logs` / journald operator sees a
// black box once the startup banner scrolls past, on the one surface with no
// TUI/UI in front of the user. The interactive TUI already visualizes runs, so Subscribe
// is wired only on the daemon boot path; LogEnded lets the CLI (`runwisp logs`)
// report a run's outcome in the same words.
package runlog

import (
	"context"
	"log/slog"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// Subscribe wires the run-lifecycle logger onto bus and returns an unsubscribe
// func to call at shutdown. It listens only to start/complete/fail and log disk
// pressure — never EventLogLine (per-output-line, far too noisy) and not the
// created/updated/deleted churn events, which carry no operator-facing signal.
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
		"exit", run.ExitCode, "dur", runDuration(run))
}

func logFailed(e events.Event) {
	run, ok := runFrom(e)
	if !ok {
		return
	}
	// Shutdown-triggered terminations (operator Ctrl+C, daemon stop) fire one
	// "run failed" event per in-flight run and would otherwise spam WARN
	// during the very narrative the "received signal, shutting down" line
	// already framed. Downgrade to DEBUG; genuine failures stay at WARN.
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
	args := []any{"task", run.TaskName, "run", run.ID, "exit", run.ExitCode}
	// The shell's own "not found" usually goes to a crontab's >/dev/null 2>&1,
	// so the exit code is all that's left to say why.
	if run.ExitCode == exitCommandNotFound {
		args = append(args, "hint", "command not found")
	}
	args = append(args, "reason", reasonString(run), "dur", runDuration(run))
	slog.Log(context.Background(), level, msg, args...)
}

// exitCommandNotFound is the status a POSIX shell exits with when it can't find
// the program it was asked to run.
const exitCommandNotFound = 127

// LogEnded emits the line the daemon logs when run ends, for a caller holding
// the ended run rather than its bus event. Unlike the daemon's handler it keeps
// an operator stop at INFO: someone reading this run's log asked to see how it
// ended. Only runs the task's `failures` policy classifies as failures warn and
// read "run failed"; any other end (an operator stop, by default) "run ended".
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

// elapsedSince is how long a still-running run has been going at now, rounded
// like runDuration; 0 when it has no start time.
func elapsedSince(run *model.Run, now time.Time) time.Duration {
	if run.StartedAt == nil {
		return 0
	}
	return now.Sub(*run.StartedAt).Round(time.Millisecond)
}

// runDuration returns the wall-clock run duration rounded to a readable
// precision, or 0 when the run never started (e.g. skipped by a concurrency
// policy) so the line still parses cleanly.
func runDuration(run *model.Run) time.Duration {
	d, _ := run.Duration()
	return d.Round(time.Millisecond)
}
