// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"context"
	"fmt"
	"maps"
	"os"
	"runtime"
	"slices"
	"sync/atomic"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/version"
)

const AppName = "runwisp"

type statsProvider struct {
	// daemonInfo is replaced whole (never mutated) when a reload changes a
	// daemon-wide setting it reports.
	daemonInfo atomic.Pointer[model.DaemonInfo]
	startTime  time.Time
	// latest is the metrics collector's newest sample; nil in tests without one.
	latest func() (model.MetricsSample, bool)
}

func newStatsProvider(daemonInfo *model.DaemonInfo, startTime time.Time) *statsProvider {
	p := &statsProvider{startTime: startTime}
	p.daemonInfo.Store(daemonInfo)
	return p
}

func (p *statsProvider) GetSystemStats() model.SystemStats {
	stats := model.SystemStats{
		Version:  version.Version,
		Name:     AppName,
		CPUCores: runtime.NumCPU(),
		OS:       runtime.GOOS,
		Arch:     runtime.GOARCH,
	}

	if host, err := os.Hostname(); err == nil {
		stats.Host = host
	} else {
		stats.Host = "unknown"
	}

	if wd, err := os.Getwd(); err == nil {
		stats.WorkDir = wd
	}

	stats.Uptime = formatUptime(time.Since(p.startTime))

	populatePlatformStats(&stats, p.latest)

	stats.CPUUsage = round1(stats.CPUUsage)
	stats.MemUsage = round1(stats.MemUsage)

	return stats
}

// GetDaemonInfo returns the current DaemonInfo. Callers must treat it as
// read-only: it is shared with every concurrent request.
func (p *statsProvider) GetDaemonInfo() *model.DaemonInfo {
	if info := p.daemonInfo.Load(); info != nil {
		return info
	}
	return &model.DaemonInfo{}
}

// UpdateDaemonInfo applies edit to a copy of the current DaemonInfo and swaps
// the copy in, so a reload can change what /api/daemon reports without racing
// a request that is reading it. Concurrent edits (a reload and a station
// welcome) retry rather than drop one another; edit may run more than once.
func (srv *Server) UpdateDaemonInfo(edit func(*model.DaemonInfo)) {
	for {
		cur := srv.stats.daemonInfo.Load()
		info := model.DaemonInfo{}
		if cur != nil {
			info = *cur
		}
		edit(&info)
		if srv.stats.daemonInfo.CompareAndSwap(cur, &info) {
			return
		}
	}
}

func (srv *Server) humaGetInfo(ctx context.Context, input *struct{}) (*DaemonInfoOutput, error) {
	info := *srv.stats.GetDaemonInfo()
	// Staleness is probed per request — the browser can't read the daemon's
	// disk, and a cached answer would defeat the point of the indicator.
	info.ConfigStale = srv.opts.ConfigStale()
	// The detected address moves with every signed-in visit from a new URL.
	switch {
	case info.ExternalURL != "":
		info.ExternalURLSource = "config"
	case srv.opts.DetectedExternalURL != nil:
		if info.ExternalURL = srv.opts.DetectedExternalURL(); info.ExternalURL != "" {
			info.ExternalURLSource = "detected"
		}
	}
	// Same reasoning as staleness: a reload can add or clear a warning, and the
	// DaemonInfo the provider holds was built at boot.
	if srv.opts.ConfigWarnings != nil {
		info.ConfigWarnings = srv.opts.ConfigWarnings()
	}
	if srv.opts.CronChanged != nil {
		info.CronChanged = srv.opts.CronChanged()
	}
	// And the task list itself, for the same reason once more. A reload adds,
	// removes and changes tasks, and the cron hold releases itself the moment a
	// system cron daemon goes away — so the boot-time list would keep reporting a
	// job as held by cron long after RunWisp took it over, on the two surfaces that
	// read it (`runwisp status` and the TUI header). Cheap: a registry snapshot and
	// a value copy per task.
	if tasks := srv.currentTasks(); tasks != nil {
		info.Tasks = tasks
	}
	// Update availability is owned by the background checker, not the boot-time
	// DaemonInfo — it flips the first time concierge answers, well after boot.
	if srv.opts.UpdateStatus != nil {
		info.UpdateAvailable, info.LatestVersion = srv.opts.UpdateStatus()
	}
	info.StartedAt = srv.stats.startTime
	return &DaemonInfoOutput{Body: info}, nil
}

// currentTasks rebuilds /api/daemon's task list from the live registry, in the
// same name order the boot path used. nil when there is no registry to read, which
// leaves the boot-time list in place.
func (srv *Server) currentTasks() []model.Task {
	if srv.opts.Tasks == nil {
		return nil
	}
	snapshot := srv.opts.Tasks.Snapshot()
	tasks := make([]model.Task, 0, len(snapshot))
	for _, name := range slices.Sorted(maps.Keys(snapshot)) {
		tasks = append(tasks, *snapshot[name])
	}
	return tasks
}

func (srv *Server) humaGetSystemStats(ctx context.Context, input *struct{}) (*SystemStatsOutput, error) {
	stats := srv.stats.GetSystemStats()
	return &SystemStatsOutput{Body: stats}, nil
}

// broadcastSample fans a freshly collected metrics sample out over the event
// bus as a system event, and — only when staleness has flipped since the last
// tick — a config.stale event. It runs on the metrics collector goroutine, so
// it owns configStaleLast exclusively (no lock needed). This is the single
// server-side replacement for every dashboard polling /api/system + /api/daemon.
func (srv *Server) broadcastSample(sample model.MetricsSample) {
	srv.opts.EventBus.Publish(events.EventSystemSample, events.SystemSampleEvent{
		Sample:      sample,
		Uptime:      formatUptime(time.Since(srv.stats.startTime)),
		Tasks:       srv.runService.taskUsage(),
		Runs:        srv.opts.RunUsage(),
		OutputLines: srv.opts.RunOutputLines(),
	})

	stale := srv.opts.ConfigStale()
	if stale != srv.configStaleLast {
		srv.configStaleLast = stale
		srv.opts.EventBus.Publish(events.EventConfigStale, events.ConfigStaleEvent{Stale: stale})
	}
	srv.checkCronChanged(stale)
}

// checkCronChanged rings the bell when the set of edited crontabs changes, so
// `crontab -e` without a reload doesn't go unnoticed. A crontab edit always
// makes the config stale, so the crontabs are only read when it is. One row,
// fingerprinted by kind: a later edit updates it and marks it unread again,
// and an unchanged set never repeats it.
func (srv *Server) checkCronChanged(stale bool) {
	if srv.opts.CronChanged == nil {
		return
	}
	var changed []string
	if stale {
		changed = srv.opts.CronChanged()
	}
	if slices.Equal(changed, srv.cronChangedLast) {
		return
	}
	srv.cronChangedLast = changed
	if len(changed) > 0 {
		srv.announceCronChanged(context.Background(), changed)
	}
}

// humaReload reconciles the live task set against runwisp.toml. A nil reload
// hook means the daemon was started in a mode that can't reload (station mode has
// no local scheduler); a rejected reload (bad config or a restart-only change)
// surfaces as a 400 so the operator sees exactly why nothing was applied.
func (srv *Server) humaReload(ctx context.Context, input *struct{}) (*ReloadOutput, error) {
	if srv.opts.Reload == nil {
		return nil, huma.Error400BadRequest("reload is not available in this mode")
	}
	result, err := srv.opts.Reload()
	if err != nil {
		return nil, huma.Error400BadRequest(err.Error())
	}
	return &ReloadOutput{Body: result}, nil
}

// SystemStats returns a live host snapshot, identical to what the local
// /api/system endpoint serves. Exposed so the station client can piggyback the
// snapshot on its heartbeat without standing up the HTTP surface separately.
func (srv *Server) SystemStats() model.SystemStats {
	return srv.stats.GetSystemStats()
}

// InstanceName returns the live [daemon] name, kept current by reloads.
func (srv *Server) InstanceName() string {
	return srv.stats.GetDaemonInfo().Name
}

// Timezone returns the live resolved [daemon] timezone, kept current by reloads.
func (srv *Server) Timezone() string {
	return srv.stats.GetDaemonInfo().ResolvedTimezone
}

func (srv *Server) humaGetMetricsHistory(ctx context.Context, input *struct{}) (*MetricsHistoryOutput, error) {
	return &MetricsHistoryOutput{Body: MetricsHistoryBody{Items: srv.metrics.History()}}, nil
}

func formatUptime(duration time.Duration) string {
	days := int(duration.Hours()) / 24
	hours := int(duration.Hours()) % 24
	minutes := int(duration.Minutes()) % 60

	if days > 0 {
		return fmt.Sprintf("%dd %dh %dm", days, hours, minutes)
	}
	if hours > 0 {
		return fmt.Sprintf("%dh %dm", hours, minutes)
	}
	return fmt.Sprintf("%dm", minutes)
}
