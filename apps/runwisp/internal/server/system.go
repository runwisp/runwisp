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
	"github.com/runwisp/runwisp/apps/runwisp/internal/basepath"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/version"
)

const AppName = "runwisp"

type statsProvider struct {
	// daemonInfo is replaced whole, never mutated.
	daemonInfo atomic.Pointer[model.DaemonInfo]
	startTime  time.Time
	// latest is the newest metrics sample; nil in tests without a collector.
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

// GetDaemonInfo's result is shared between requests: treat it as read-only.
func (p *statsProvider) GetDaemonInfo() *model.DaemonInfo {
	if info := p.daemonInfo.Load(); info != nil {
		return info
	}
	return &model.DaemonInfo{}
}

// UpdateDaemonInfo applies edit to a copy and swaps it in, so it can't race a
// request. Concurrent edits retry, so edit may run more than once.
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
	info.BasePath = srv.basePath
	// Checked on every request: a cached answer would defeat the indicator.
	info.ConfigStale = srv.opts.ConfigStale()
	// The detected address moves with every sign-in from a new URL.
	switch {
	case info.ExternalURL != "":
		info.ExternalURLSource = "config"
	case srv.opts.DetectedExternalURL != nil:
		if info.ExternalURL = srv.opts.DetectedExternalURL(); info.ExternalURL != "" {
			info.ExternalURLSource = "detected"
		}
	}
	info.ExternalURL = basepath.ExternalURL(info.ExternalURL, srv.basePath)
	// A reload can change these too.
	if srv.opts.ConfigWarnings != nil {
		info.ConfigWarnings = srv.opts.ConfigWarnings()
	}
	if srv.opts.CronChanged != nil {
		info.CronChanged = srv.opts.CronChanged()
	}
	// A reload changes the tasks, and a cron hold lifts by itself, so the
	// boot-time list would go stale.
	if tasks := srv.currentTasks(); tasks != nil {
		info.Tasks = tasks
	}
	// Owned by the background checker, which answers well after boot.
	if srv.opts.UpdateStatus != nil {
		info.UpdateAvailable, info.LatestVersion = srv.opts.UpdateStatus()
	}
	info.StartedAt = srv.stats.startTime
	return &DaemonInfoOutput{Body: info}, nil
}

// currentTasks returns the live tasks in name order, or nil when there is no
// registry.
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

// broadcastSample publishes a metrics sample and, only when it flipped, the config
// staleness, so dashboards needn't poll. It runs on the metrics goroutine, the only
// one to touch configStaleLast.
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

// checkCronChanged rings the bell when the set of edited crontabs changes, so a
// `crontab -e` without a reload is noticed. An edit always makes the config stale,
// so crontabs are only read then.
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

// humaReload has no hook in modes that can't reload, such as station mode. A
// rejected reload is a 400 that says why nothing was applied.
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

// SystemStats is what /api/system serves, for the station heartbeat.
func (srv *Server) SystemStats() model.SystemStats {
	return srv.stats.GetSystemStats()
}

func (srv *Server) InstanceName() string {
	return srv.stats.GetDaemonInfo().Name
}

// Timezone is the resolved [daemon] timezone, kept current by reloads.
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
