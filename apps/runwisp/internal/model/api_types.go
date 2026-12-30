// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package model

import (
	"strings"
	"time"
)

// CronChangedNotice words DaemonInfo.CronChanged for the bell and the CLI. sudo
// says the daemon runs as root, so a reload has to go through sudo.
func CronChangedNotice(files []string, sudo bool) string {
	reload := "runwisp reload"
	if sudo {
		reload = "sudo runwisp reload"
	}
	what, it := "A crontab changed", "it"
	if len(files) > 1 {
		what, it = "Crontabs changed", "them"
	}
	return what + ": " + strings.Join(files, ", ") + ". Run `" + reload + "` to apply " + it + "."
}

// TaskResponse is a Task with its live state and newest runs. RunCommand is the
// run command, which Task keeps out of JSON.
type TaskResponse struct {
	Task
	NextRunAt      *time.Time     `json:"nextRunAt,omitempty"`
	PausedAt       *time.Time     `json:"pausedAt,omitempty" doc:"When an operator paused this task's cron schedule (POST /api/tasks/{taskName}/pause); absent when not paused. A paused task has no nextRunAt."`
	ServiceStopped bool           `json:"serviceStopped,omitempty" doc:"For services: true while the service is stopped (by an operator, never started because autostart = false, or every instance exited cleanly under a restart policy that won't respawn it) and the daemon will not respawn it until it is started. Absent for running or restarting services and for tasks."`
	Usage          *ResourceUsage `json:"usage,omitempty" doc:"Live CPU and memory use of the task's running shell runs; absent when none is running or measured."`
	LastRun        *Run           `json:"lastRun,omitempty" doc:"The newest run of this task that started (pending, skipped and missed runs don't count); absent when none has."`
	LastEndedRun   *Run           `json:"lastEndedRun,omitempty" doc:"The newest run of this task that ended, counted as lastRun is: the same run as lastRun unless that one is still in progress. Absent when none has ended."`
	Service        *ServiceStatus `json:"service,omitempty" doc:"For services: the supervisor's view of each instance. Absent for tasks."`
	RunCommand     string         `json:"run,omitempty" doc:"The run command as written in runwisp.toml; absent for tasks without one (container and compose tasks)."`
}

type ServiceStatus struct {
	State            string                  `json:"state" enum:"running,degraded,stopped,fatal" doc:"stopped: an operator stopped it, autostart = false and it was never started, or every instance exited cleanly and its restart policy won't respawn it; fatal: no instance is running or respawning, and at least one gave up or exited on a failure; degraded: some instances are down"`
	DesiredInstances int                     `json:"desiredInstances"`
	RunningInstances int                     `json:"runningInstances"`
	Instances        []ServiceInstanceStatus `json:"instances"`
}

// ServiceInstanceStatus is one instance slot. Pid, StartedAt and LastExitCode
// are zero unless the daemon has a live or just-exited run for it.
type ServiceInstanceStatus struct {
	Index        int        `json:"index" doc:"0-based slot, as RUNWISP_INSTANCE_INDEX"`
	State        string     `json:"state" enum:"running,restarting,stopped,fatal" doc:"restarting: between an exit and the next respawn; stopped: down until started, because the service was stopped or its restart policy (never, or on_failure after a clean exit) won't respawn it; fatal: gave up after too many failed starts and won't respawn until started"`
	Pid          int        `json:"-"`
	StartedAt    *time.Time `json:"startedAt,omitempty" doc:"When the instance's current run started; absent unless running"`
	RestartCount int        `json:"restartCount" doc:"Exits since the instance last ran healthy"`
	StartFails   int        `json:"startFails" doc:"Failed starts in a row since the instance last ran healthy; it gives up once this passes restartAttempts"`
	LastExitCode *int       `json:"lastExitCode,omitempty" doc:"Exit code of the instance's latest run; absent until one has exited since the daemon started"`
	// LastSignal killed the instance's latest run, 0 for none. Station only.
	LastSignal int `json:"-"`
	// RunID is the current run, else the latest ended one, "" when there was none
	// since the daemon started. Station only.
	RunID string `json:"-"`
}

// ResourceUsage is a task's live CPU and memory use, summed over its runs.
type ResourceUsage struct {
	CPUPercent  float64 `json:"cpuPercent" doc:"CPU use as a percentage of the whole machine (0-100; 100 = every core busy)"`
	MemoryBytes int64   `json:"memoryBytes" doc:"Resident memory in bytes"`
}

// UsagePoint covers one stretch of a run. Neighbours touch unless nothing was
// measured in between.
type UsagePoint struct {
	StartAt     int64   `json:"startAt" doc:"Unix milliseconds"`
	EndAt       int64   `json:"endAt" doc:"Unix milliseconds"`
	CPUPercent  float64 `json:"cpuPercent" doc:"Average CPU use as a percentage of the whole machine over its stretch of time (0-100; 100 = every core busy). 0 only when the run used no CPU"`
	MemoryBytes int64   `json:"memoryBytes" doc:"Highest resident memory in bytes"`
}

// UsageChunk is one stored piece of a usage history, encoded as in
// internal/procstat/series.go. For a run, Series is its ID and Seq counts from
// 0. For the machine history Series names the series and Seq is the start of the
// daemon that wrote it (Unix ms), so chunks from both sides of a restart keep.
// Data only grows: a later version starts with the earlier one's bytes.
type UsageChunk struct {
	Series  string
	Seq     int
	StartMs int64 // Unix milliseconds of the chunk's first bucket
	Data    []byte
}

// UsageHistoryWrite is one write of the machine history. Expire maps a bucket
// length (seconds) to the start before which its chunks have expired.
type UsageHistoryWrite struct {
	Chunks []UsageChunk
	Expire map[int64]int64
}

// UsageReport is what every task used in each of a few minutes in a row, the first
// being the one StartMs is in. Once closed it never changes.
type UsageReport struct {
	StartMs        int64             `json:"startMs"`
	Cores          int               `json:"cores"`
	MemoryTotalKiB int64             `json:"memoryTotalKib"`
	Seconds        []int64           `json:"seconds"` // measured of each minute; 0 is a gap
	Series         []UsageReportLine `json:"series"`
}

// UsageReportLine has a value per minute in each list; a nil list is all 0.
type UsageReportLine struct {
	Series     string  `json:"series"` // as in the machine history
	CPUMs      []int64 `json:"cpuMs,omitempty"`
	KiBSeconds []int64 `json:"kibSeconds,omitempty"`
	PeakKiB    []int64 `json:"peakKib,omitempty"`
	Runs       []int64 `json:"runs,omitempty"`
}

// UsageHistory is the machine's usage and each task's share on one grid: value i
// of a series is the bucket at Times[i]. The daemon wasn't running in a gap.
type UsageHistory struct {
	Step        int64             `json:"step" doc:"Length of each bucket in milliseconds"`
	MemoryTotal int64             `json:"memoryTotal" doc:"Memory of the machine in bytes"`
	Times       []int64           `json:"times" doc:"Start of each bucket, Unix milliseconds"`
	Host        UsageSeries       `json:"host" doc:"The whole machine"`
	RunWisp     UsageSeries       `json:"runwisp" doc:"The RunWisp daemon itself"`
	Tasks       []TaskUsageSeries `json:"tasks" doc:"Each task that used CPU or memory in the range; a task's runs summed"`
}

type UsageSeries struct {
	CPU    []float64 `json:"cpu" doc:"Average CPU per bucket as a percentage of the whole machine (0-100)"`
	Memory []int64   `json:"memory" doc:"Highest memory per bucket, bytes"`
}

type TaskUsageSeries struct {
	Name string `json:"name"`
	UsageSeries
}

// ReloadResult is what a config reload changed.
type ReloadResult struct {
	Added    []string           `json:"added" doc:"Names of tasks added by the reload"`
	Removed  []string           `json:"removed" doc:"Names of tasks removed by the reload"`
	Changed  []ReloadTaskChange `json:"changed" doc:"Tasks whose definition changed, with the reasons"`
	Settings []string           `json:"settings,omitempty" doc:"Daemon-wide settings the reload applied, as TOML keys; notifications covers [notify], [notifiers.*] and [[route]]"`
	Warnings []string           `json:"warnings,omitempty" doc:"Non-fatal findings in the newly-live config, e.g. crontab jobs that could not be scheduled"`
}

// ReloadTaskChange is a changed task and why (e.g. "schedule", "command").
type ReloadTaskChange struct {
	Name    string   `json:"name" doc:"Task name"`
	Reasons []string `json:"reasons" doc:"Why the task is considered changed"`
}

func (r ReloadResult) IsEmpty() bool {
	return len(r.Added) == 0 && len(r.Removed) == 0 && len(r.Changed) == 0 && len(r.Settings) == 0
}

type SystemStats struct {
	CPUUsage float64 `json:"cpuUsage" doc:"CPU usage as a percentage of the whole machine (0-100; 100 = every core busy)"`
	MemUsage float64 `json:"memUsage" doc:"Memory usage percentage (0-100)"`
	MemTotal uint64  `json:"memTotal" doc:"Total memory in bytes"`
	MemUsed  uint64  `json:"memUsed" doc:"Used memory in bytes"`
	Uptime   string  `json:"uptime" doc:"Human-readable uptime"`
	Version  string  `json:"version" doc:"RunWisp version"`
	Name     string  `json:"name" doc:"Application name"`
	CPUCores int     `json:"cpuCores" doc:"Number of CPU cores"`
	Host     string  `json:"host" doc:"Hostname"`
	OS       string  `json:"os" doc:"Operating system (e.g. linux, darwin, windows)"`
	Arch     string  `json:"arch" doc:"CPU architecture (e.g. amd64, arm64)"`
	WorkDir  string  `json:"workDir" doc:"Working directory of the daemon process"`
	// Load1 and HostMetrics are for agent:stats; see MetricsSample.
	Load1       float64 `json:"-"`
	HostMetrics bool    `json:"-"`
}

// MetricsSample is one resource snapshot, with SystemStats' field names.
type MetricsSample struct {
	Timestamp int64   `json:"timestamp" doc:"Unix timestamp (seconds)"`
	CPUUsage  float64 `json:"cpuUsage" doc:"CPU usage as a percentage of the whole machine (0-100; 100 = every core busy)"`
	MemUsage  float64 `json:"memUsage" doc:"Memory usage percentage (0-100)"`
	MemUsed   uint64  `json:"memUsed" doc:"Used memory in bytes"`
	MemTotal  uint64  `json:"memTotal" doc:"Total memory in bytes"`
	// HostMetrics is false where the platform has no host backend: the memory
	// fields are then the daemon's own Go heap, and Load1 is 0.
	Load1       float64 `json:"-"`
	HostMetrics bool    `json:"-"`
	// CPUBusy and CPUTotal are CPU time over all cores since boot, where the
	// platform counts them (Linux). Elsewhere CPUTotal is 0 and the collector
	// adds CPUUsage up into CPUBusy, so the machine history always has it.
	CPUBusy  time.Duration `json:"-"`
	CPUTotal time.Duration `json:"-"`
	// MemPressure is whether the kernel reports stalls on memory (Linux PSI, the
	// macOS pressure level); nil where it can't tell.
	MemPressure *bool `json:"-"`
}
