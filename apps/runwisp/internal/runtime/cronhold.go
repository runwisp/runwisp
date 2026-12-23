// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"time"

	"log/slog"

	"github.com/runwisp/runwisp/apps/runwisp/internal/cronprobe"
)

// cronHoldPollInterval is a minute because cron schedules no finer, so a hold is
// never stale for longer than one tick. It costs two short systemctl processes.
const cronHoldPollInterval = time.Minute

// start keeps asking whether a system cron daemon is live, so a hold lifts when
// cron retires and returns if cron does. Otherwise stopping cron without a reload
// would leave its jobs fired by nobody. It never reads runwisp.toml: config reload
// stays explicit. w.stop ends the loop.
func (w *cronHoldWatcher) start() {
	ctx, cancel := context.WithCancel(context.Background())
	w.stop = cancel
	startTicker(ctx, cronHoldPollInterval, "Stopping cron hold watcher", func(context.Context) { w.tick() })
}

type cronHoldWatcher struct {
	probe   func() cronprobe.State
	refresh func(cronprobe.State) CronHoldChange
	last    cronprobe.State
	stop    context.CancelFunc
}

// Only Live is compared: a daemon going from active to enabled-but-stopped still
// owns the jobs, and re-deriving equal holds would churn the task set for nothing.
func (w *cronHoldWatcher) tick() {
	state := w.probe()
	if state.Live == w.last.Live {
		return
	}
	w.last = state

	change := w.refresh(state)
	if n := len(change.Released); n > 0 {
		slog.Info("System cron is gone; RunWisp now owns these tasks",
			"count", n, "tasks", change.Released)
	}
	if n := len(change.Held); n > 0 {
		slog.Warn("A system cron daemon is live again; standing down so nothing fires twice",
			"count", n, "tasks", change.Held, "cron", state.State)
	}
}
