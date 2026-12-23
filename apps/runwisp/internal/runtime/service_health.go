// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"log/slog"
	"time"

	cron "github.com/netresearch/go-cron"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/cronspec"
	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime/health"
)

// watchRun is the executor's RunWatcher. For a service with a health_check it
// probes until the instance exits, marks the slot healthy on the first pass and
// stops an instance the check gave up on. Other runs return at once.
//
// The executor joins this before it returns the result, so MarkHealthy always
// lands before RecordExit.
func (m *defaultTaskManager) watchRun(ctx context.Context, task *model.Task, run *model.Run, ctl executor.RunControl) {
	probe := task.HealthCheck
	if !task.Kind.IsService() || probe == nil || run.StartedAt == nil {
		return
	}
	spec, _ := cronspec.Resolve(probe.Cron, probe.Timezone, nil)
	schedule, err := cronspec.NewParser().Parse(spec)
	if err != nil {
		// Load validated this spec, so only a hand-built task gets here.
		slog.Error("Health check schedule does not parse; instance is not health-checked",
			"task", task.Name, "cron", probe.Cron, "err", err)
		ctl.Annotate("health check disabled: invalid cron " + probe.Cron)
		return
	}
	w := &health.Watcher{
		Probe:        probe,
		Schedule:     probeSchedule{schedule, probe.Timezone == "", m},
		Started:      *run.StartedAt,
		HealthyAfter: model.OrDefault(task.HealthyAfter, config.DefaultHealthyAfter),
		Now:          m.clock,
		Sleep:        health.Sleep,
		Check: func(ctx context.Context) executor.ProbeResult {
			return ctl.Probe(ctx, probe)
		},
		OnHealthy: func() { m.markServiceHealthy(task.Name, run) },
		Annotate:  ctl.Annotate,
	}
	if w.Watch(ctx) {
		ctl.Kill(model.ReasonUnhealthy)
	}
}

// probeSchedule evaluates a health check cron. Without a timezone of its own it
// reads the daemon's on every tick, so a timezone reload re-bases running watchers
// without touching the service.
type probeSchedule struct {
	cron.Schedule
	daemonZone bool
	m          *defaultTaskManager
}

func (s probeSchedule) Next(t time.Time) time.Time {
	if s.daemonZone {
		t = t.In(s.m.location())
	}
	return s.Schedule.Next(t)
}

func (m *defaultTaskManager) markServiceHealthy(taskName string, run *model.Run) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ts := m.taskStateFor(taskName); ts != nil && ts.supervisor != nil {
		ts.supervisor.MarkHealthy(run.InstanceIndex)
	}
}
