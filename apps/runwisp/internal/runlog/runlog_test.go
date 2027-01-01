// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runlog

import (
	"bytes"
	"log/slog"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
)

// captureSlog points the default logger at a buffer at debug level for the
// duration of the test, restoring the previous logger on cleanup.
func captureSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf := &bytes.Buffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

func sampleRun(reason model.EndReason, exit int) *model.Run {
	start := time.Unix(1700000000, 0)
	end := start.Add(1500 * time.Millisecond)
	return &model.Run{
		ID:        "01HABCRUNID",
		TaskName:  "backup",
		Exit:      new(exit),
		EndReason: new(reason),
		StartedAt: &start,
		EndedAt:   &end,
		IsFailure: reason == model.ReasonFailed,
	}
}

func TestSubscribe_LogsRunLifecycle(t *testing.T) {
	bus := events.NewEventBus()
	buf := captureSlog(t)
	defer Subscribe(bus)()

	bus.Publish(events.EventRunStarted, events.RunEvent{Run: sampleRun(model.ReasonSuccess, 0)})
	bus.Publish(events.EventRunCompleted, events.RunEvent{Run: sampleRun(model.ReasonSuccess, 0)})
	bus.Publish(events.EventRunFailed, events.RunEvent{Run: sampleRun(model.ReasonFailed, 2)})

	out := buf.String()
	assert.Contains(t, out, "run started")
	assert.Contains(t, out, "run succeeded")
	assert.Contains(t, out, "run failed")
	assert.Contains(t, out, "task=backup")
	assert.Contains(t, out, "run=01HABCRUNID")
	assert.Contains(t, out, "exit=2")
	assert.Contains(t, out, "reason=failed")
	assert.Contains(t, out, "dur=1.5s")
}

func TestSubscribe_DiskPressure(t *testing.T) {
	bus := events.NewEventBus()
	buf := captureSlog(t)
	defer Subscribe(bus)()

	bus.Publish(events.EventLogDiskPressure, events.LogDiskPressureEvent{
		TaskName: "noisy", RunID: "01HDISK", FreeBytes: 100, MinFreeBytes: 500, KilledTask: true,
	})

	out := buf.String()
	assert.Contains(t, out, "log disk pressure")
	assert.Contains(t, out, "task=noisy")
	assert.Contains(t, out, "killed_task=true")
}

// TestSubscribe_IgnoresNoise locks the deliberate exclusions: per-line log
// events and run churn (created/updated/deleted) must not produce daemon log
// lines — they would bury the signal.
func TestSubscribe_IgnoresNoise(t *testing.T) {
	bus := events.NewEventBus()
	buf := captureSlog(t)
	defer Subscribe(bus)()

	bus.Publish(events.EventLogLine, events.LogLineEvent{TaskName: "backup", Text: "noise"})
	bus.Publish(events.EventRunCreated, events.RunEvent{Run: sampleRun(model.ReasonSuccess, 0)})
	bus.Publish(events.EventRunUpdated, events.RunEvent{Run: sampleRun(model.ReasonSuccess, 0)})

	assert.Empty(t, buf.String(), "log lines and run churn must be ignored")
}

func TestSubscribe_Unsubscribe(t *testing.T) {
	bus := events.NewEventBus()
	buf := captureSlog(t)

	unsub := Subscribe(bus)
	unsub()

	bus.Publish(events.EventRunStarted, events.RunEvent{Run: sampleRun(model.ReasonSuccess, 0)})
	assert.Empty(t, buf.String(), "no lines after unsubscribe")
}

func TestSubscribe_NilRunIgnored(t *testing.T) {
	bus := events.NewEventBus()
	buf := captureSlog(t)
	defer Subscribe(bus)()

	bus.Publish(events.EventRunStarted, events.RunEvent{Run: nil})
	assert.Empty(t, buf.String(), "a malformed event must not panic or log")
}

// captureSlogInfo points the default logger at a buffer at INFO level so DEBUG
// lines are filtered out — used by tests that lock the level-downgrade
// behaviour for expected shutdown events.
func captureSlogInfo(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf := &bytes.Buffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

// TestSubscribe_FailedShutdownReasonsDemoteToDebug locks the contract that
// run-fail events caused by Ctrl+C (ReasonStopped) or the daemon stopping
// (ReasonDaemonStopped) do not produce WARN spam at the default INFO level.
// Real failures still must.
func TestSubscribe_FailedShutdownReasonsDemoteToDebug(t *testing.T) {
	t.Run("ReasonStopped is DEBUG-only", func(t *testing.T) {
		bus := events.NewEventBus()
		buf := captureSlogInfo(t)
		defer Subscribe(bus)()

		bus.Publish(events.EventRunFailed, events.RunEvent{Run: sampleRun(model.ReasonStopped, -1)})
		assert.Empty(t, buf.String(), "operator-initiated stops must not WARN at default verbosity")
	})

	t.Run("ReasonDaemonStopped is DEBUG-only", func(t *testing.T) {
		bus := events.NewEventBus()
		buf := captureSlogInfo(t)
		defer Subscribe(bus)()

		bus.Publish(events.EventRunFailed, events.RunEvent{Run: sampleRun(model.ReasonDaemonStopped, -1)})
		assert.Empty(t, buf.String(), "daemon shutdown terminations must not WARN at default verbosity")
	})

	t.Run("a skip that is no failure is INFO", func(t *testing.T) {
		bus := events.NewEventBus()
		buf := captureSlogInfo(t)
		defer Subscribe(bus)()

		run := sampleRun(model.ReasonSkipped, -1)
		bus.Publish(events.EventRunFailed, events.RunEvent{Run: run})
		assert.Contains(t, buf.String(), "level=INFO msg=\"run ended\"")
		assert.NotContains(t, buf.String(), "failed")

		// `failures` can make a skip count as one.
		run.IsFailure = true
		bus.Publish(events.EventRunFailed, events.RunEvent{Run: run})
		assert.Contains(t, buf.String(), "level=WARN msg=\"run failed\"")
	})

	t.Run("ReasonFailed still WARNs", func(t *testing.T) {
		bus := events.NewEventBus()
		buf := captureSlogInfo(t)
		defer Subscribe(bus)()

		bus.Publish(events.EventRunFailed, events.RunEvent{Run: sampleRun(model.ReasonFailed, 2)})
		out := buf.String()
		assert.Contains(t, out, "run failed")
		assert.Contains(t, out, "level=WARN", "genuine failures must stay loud — the whole point of the demotion is not to hide them")
	})
}

func TestLogEnded(t *testing.T) {
	t.Run("success logs run succeeded at INFO", func(t *testing.T) {
		buf := captureSlog(t)
		LogEnded(sampleRun(model.ReasonSuccess, 0))
		assert.Contains(t, buf.String(), "level=INFO msg=\"run succeeded\"")
	})

	t.Run("a classified failure WARNs", func(t *testing.T) {
		buf := captureSlog(t)
		run := sampleRun(model.ReasonFailed, 7)
		run.IsFailure = true
		LogEnded(run)
		out := buf.String()
		assert.Contains(t, out, "level=WARN msg=\"run failed\"")
		assert.Contains(t, out, "exit=7")
	})

	t.Run("an operator stop is an INFO end, not a failure", func(t *testing.T) {
		buf := captureSlog(t)
		LogEnded(sampleRun(model.ReasonStopped, -1))
		out := buf.String()
		assert.Contains(t, out, "level=INFO msg=\"run ended\"")
		assert.Contains(t, out, "reason=stopped")
	})
}

// TestLogEnded_Exit127SaysCommandNotFound: the shell exits 127 when it can't
// find the program, and a crontab's usual >/dev/null 2>&1 hides its message.
// The run line says it.
func TestLogEnded_Exit127SaysCommandNotFound(t *testing.T) {
	buf := captureSlog(t)
	run := sampleRun(model.ReasonFailed, 127)
	run.IsFailure = true
	LogEnded(run)
	assert.Contains(t, buf.String(), `exit=127 hint="command not found"`)

	buf.Reset()
	LogEnded(sampleRun(model.ReasonFailed, 2))
	assert.NotContains(t, buf.String(), "hint=")
}

func TestSubscribe_LogsLongRunning(t *testing.T) {
	bus := events.NewEventBus()
	buf := captureSlog(t)
	defer Subscribe(bus)()

	run := sampleRun(model.ReasonSuccess, 0)
	bus.Publish(events.EventRunLongRunning, events.RunEvent{Run: run})

	out := buf.String()
	assert.Contains(t, out, "level=WARN")
	assert.Contains(t, out, "run still running")
	assert.Contains(t, out, "task=backup")
}
