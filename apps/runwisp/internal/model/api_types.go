// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package model

import (
	"strings"
	"time"
)

// CronChangedNotice is the one sentence for DaemonInfo.CronChanged, shared by
// the bell and the CLI. sudo is whether the reload goes through sudo (the
// daemon runs as root, so the operator's own shell can't reach it).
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

// TaskResponse extends a Task with its live state: the next scheduled run
// time, when an operator paused the cron schedule (if they did), whether a
// service is stopped and how its instances are doing, and its newest runs.
// RunCommand is the task's run command, which Task itself keeps out of JSON.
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

// ServiceStatus is the REST shape of a service's supervisor snapshot.
type ServiceStatus struct {
	State            string                  `json:"state" enum:"running,degraded,stopped,fatal" doc:"stopped: an operator stopped it, autostart = false and it was never started, or every instance exited cleanly and its restart policy won't respawn it; fatal: no instance is running or respawning, and at least one gave up or exited on a failure; degraded: some instances are down"`
	DesiredInstances int                     `json:"desiredInstances"`
	RunningInstances int                     `json:"runningInstances"`
	Instances        []ServiceInstanceStatus `json:"instances"`
}

// ServiceInstanceStatus is one instance slot's reported state. Pid/StartedAt/
// LastExitCode are best-effort: populated when the daemon has a live or just-
// exited run for the slot, zero/nil otherwise.
type ServiceInstanceStatus struct {
	Index        int        `json:"index" doc:"0-based slot, as RUNWISP_INSTANCE_INDEX"`
	State        string     `json:"state" enum:"running,restarting,stopped,fatal" doc:"restarting: between an exit and the next respawn; stopped: down until started, because the service was stopped or its restart policy (never, or on_failure after a clean exit) won't respawn it; fatal: gave up after too many failed starts and won't respawn until started"`
	Pid          int        `json:"-"`
	StartedAt    *time.Time `json:"startedAt,omitempty" doc:"When the instance's current run started; absent unless running"`
	RestartCount int        `json:"restartCount" doc:"Exits since the instance last ran healthy"`
	// StartFails is the slot's consecutive failed starts since its last
	// healthy run; the slot goes FATAL once it passes restart_attempts.
	StartFails   int  `json:"startFails" doc:"Failed starts in a row since the instance last ran healthy; it gives up once this passes restartAttempts"`
	LastExitCode *int `json:"lastExitCode,omitempty" doc:"Exit code of the instance's latest run; absent until one has exited since the daemon started"`
	// LastSignal is the signal that killed the instance's latest run, 0 for
	// none. Reported to the station only.
	LastSignal int `json:"-"`
	// RunID is the instance's current run, else its latest ended one; "" when
	// it has had none since the daemon started. Reported to the station only.
	RunID string `json:"-"`
}

// ResourceUsage is the live CPU and memory use of a task's running processes,
// summed over its active runs.
type ResourceUsage struct {
	CPUPercent  float64 `json:"cpuPercent" doc:"CPU use as a percentage of the whole machine (0-100; 100 = every core busy)"`
	MemoryBytes int64   `json:"memoryBytes" doc:"Resident memory in bytes"`
}

// UsagePoint is the average CPU and the highest memory use a run reached within
// one stretch of its history. Neighbouring points touch (one's endAt is the
// next one's startAt) unless nothing was measured in between.
type UsagePoint struct {
	StartAt     int64   `json:"startAt" doc:"Unix milliseconds"`
	EndAt       int64   `json:"endAt" doc:"Unix milliseconds"`
	CPUPercent  float64 `json:"cpuPercent" doc:"Average CPU use as a percentage of the whole machine over its stretch of time (0-100; 100 = every core busy). 0 only when the run used no CPU"`
	MemoryBytes int64   `json:"memoryBytes" doc:"Highest resident memory in bytes"`
}

// UsageChunk is one stored piece of a CPU and memory history, encoded as
// internal/procstat/series.go describes. Series is the run ID for a run's
// history, where Seq counts its chunks from 0; for the machine history
// (internal/procstat/history.go) it names the series and Seq is the daemon
// start that wrote the chunk (Unix ms), so chunks from before and after a
// restart inside one bucket both keep. Data only ever grows: a later version of
// a chunk starts with the earlier one's bytes.
type UsageChunk struct {
	Series  string
	Seq     int
	StartMs int64 // Unix milliseconds of the chunk's first bucket
	Data    []byte
}

// UsageHistoryWrite is one write of the machine history: chunks to store, and
// per bucket length (seconds) the start before which chunks have expired.
type UsageHistoryWrite struct {
	Chunks []UsageChunk
	Expire map[int64]int64
}

// UsageHistory is the machine's CPU and memory over a time range, and each
// task's share of it, on one grid: value i of every series is the bucket
// starting at Times[i]. A gap in Times is a time the daemon wasn't running.
type UsageHistory struct {
	Step        int64             `json:"step" doc:"Length of each bucket in milliseconds"`
	MemoryTotal int64             `json:"memoryTotal" doc:"Memory of the machine in bytes"`
	Times       []int64           `json:"times" doc:"Start of each bucket, Unix milliseconds"`
	Host        UsageSeries       `json:"host" doc:"The whole machine"`
	RunWisp     UsageSeries       `json:"runwisp" doc:"The RunWisp daemon itself"`
	Tasks       []TaskUsageSeries `json:"tasks" doc:"Each task that used CPU or memory in the range; a task's runs summed"`
}

// UsageSeries is one series of a UsageHistory: average CPU and highest memory
// per bucket.
type UsageSeries struct {
	CPU    []float64 `json:"cpu" doc:"Average CPU per bucket as a percentage of the whole machine (0-100)"`
	Memory []int64   `json:"memory" doc:"Highest memory per bucket, bytes"`
}

// TaskUsageSeries is a task's series in a UsageHistory.
type TaskUsageSeries struct {
	Name string `json:"name"`
	UsageSeries
}

// ReloadResult is the diff produced by an explicit config reload: which tasks
// were added, removed, or changed relative to the previously-live set. It is
// the wire shape returned by POST /api/daemon/reload and by `runwisp reload`.
type ReloadResult struct {
	Added   []string           `json:"added" doc:"Names of tasks added by the reload"`
	Removed []string           `json:"removed" doc:"Names of tasks removed by the reload"`
	Changed []ReloadTaskChange `json:"changed" doc:"Tasks whose definition changed, with the reasons"`
	// Settings names the daemon-wide settings the reload applied, as TOML keys
	// (e.g. "daemon.timezone", "storage.max_size"); "notifications" covers
	// [notify], [notifiers.*] and [[route]].
	Settings []string `json:"settings,omitempty" doc:"Daemon-wide settings the reload applied, as TOML keys; notifications covers [notify], [notifiers.*] and [[route]]"`
	// Warnings carries the newly-live config's non-fatal findings — chiefly the
	// crontab jobs include_cron declined to schedule. Without it a `crontab -e`
	// followed by `runwisp reload` would report nothing about the job that didn't
	// come back, and the reload is exactly the moment the operator is watching.
	Warnings []string `json:"warnings,omitempty" doc:"Non-fatal findings in the newly-live config, e.g. crontab jobs that could not be scheduled"`
}

// ReloadTaskChange names a changed task and the human-readable reasons its
// definition differed (e.g. "schedule", "command", "env").
type ReloadTaskChange struct {
	Name    string   `json:"name" doc:"Task name"`
	Reasons []string `json:"reasons" doc:"Why the task is considered changed"`
}

// IsEmpty reports whether the reload changed nothing.
func (r ReloadResult) IsEmpty() bool {
	return len(r.Added) == 0 && len(r.Removed) == 0 && len(r.Changed) == 0 && len(r.Settings) == 0
}

// SystemStats holds live system resource and identity information.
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

// MetricsSample is a single timestamped snapshot of system resource usage.
// Field names mirror SystemStats (cpuUsage/memUsage) so the two resource shapes
// agree. Timestamp is Unix seconds (the log-line `ts` field is milliseconds —
// deliberately a different, distinctly-named field).
type MetricsSample struct {
	Timestamp int64   `json:"timestamp" doc:"Unix timestamp (seconds)"`
	CPUUsage  float64 `json:"cpuUsage" doc:"CPU usage as a percentage of the whole machine (0-100; 100 = every core busy)"`
	MemUsage  float64 `json:"memUsage" doc:"Memory usage percentage (0-100)"`
	MemUsed   uint64  `json:"memUsed" doc:"Used memory in bytes"`
	MemTotal  uint64  `json:"memTotal" doc:"Total memory in bytes"`
	// Load1 is the 1-minute load average CPUUsage is derived from.
	// HostMetrics is false where the platform has no host backend: the
	// memory fields are then the daemon's own Go heap, and Load1 is 0.
	Load1       float64 `json:"-"`
	HostMetrics bool    `json:"-"`
	// CPUBusy and CPUTotal are the host's busy and total CPU time over all
	// cores since boot, where the platform counts them (Linux); CPUUsage is then
	// measured from their change. Elsewhere CPUTotal is 0 and the collector
	// adds CPUUsage up into CPUBusy, so the machine history has a busy time
	// everywhere.
	CPUBusy  time.Duration `json:"-"`
	CPUTotal time.Duration `json:"-"`
	// MemPressure is whether the kernel reports processes stalling on memory
	// (Linux PSI, the macOS pressure level); nil where it can't tell.
	MemPressure *bool `json:"-"`
}
