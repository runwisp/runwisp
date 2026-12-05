// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package uikit

import (
	"cmp"
	"fmt"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// PendingRunsSummary describes what happened when resuming pending runs.
type PendingRunsSummary struct {
	Total   int
	Resumed int
	Queued  int
	Skipped int
	Failed  int
}

// StartupInfo gathers everything needed for the startup display.
//
// Timezone and TimezoneSource render the resolved scheduler zone in the
// banner. TimezoneSource is "config" when the operator pinned [daemon]
// timezone explicitly, "system" when it was detected from the host. Empty
// values omit the line so the trim-down `runwisp tui` invocation still
// renders cleanly.
type StartupInfo struct {
	Version    string
	ConfigPath string
	DataDir    string
	DBPath     string
	LogDir     string
	Port       int
	// ListenURL is the accurate, operator-reachable base URL of the Web UI
	// ([daemon] external_url when set, else http://<bind-host>:<port> with
	// wildcard binds mapped to localhost). Empty when the Web UI is disabled.
	ListenURL string

	// Name is [daemon] name, empty when unset.
	Name        string
	Fingerprint string
	// TLSFingerprint is the SHA-256 (hex) of the served TLS certificate, shown
	// so the operator can verify it out-of-band against what a remote client
	// pins on first connect. Empty when serving plain HTTP.
	TLSFingerprint string
	Capabilities   []model.CapInfo
	Tasks          []model.Task
	Timezone       string
	TimezoneSource string

	PasswordEphemeral bool
	Password          string
	// AuthDisabled is true when the daemon runs with RUNWISP_AUTH=off — there
	// is no password to show; the Home header renders "disabled" instead.
	AuthDisabled bool

	StationEnabled bool
	// SchedulingActive is false when the local scheduler is off (a station
	// owns scheduling), so the dashboard hides next-run panels and tabs.
	SchedulingActive bool
	// ServiceManaged is true when the daemon runs under systemd / launchd.
	// The quit dialog then drops its "Shut Down" option in favour of a
	// `runwisp stop` hint, so the TUI never fights the service manager.
	ServiceManaged bool
	// ConfigStale is true when runwisp.toml (or an env_file) changed on disk
	// after the daemon loaded it. Kept current by the TUI's periodic
	// /api/daemon poll; renders as a "press R to reload" notice in the header.
	ConfigStale bool
	// CronChanged names the crontabs edited since the daemon loaded them, from
	// the same poll; the stale notice then names a crontab, not runwisp.toml.
	CronChanged []string
	// AppConfig is true when an SDK app supplies the config, so there is no
	// runwisp.toml to validate or reload from; notices point at `runwisp status`.
	AppConfig bool
	// ConfigWarnings holds the live config's non-fatal findings, chiefly crontab
	// jobs [daemon] include_cron declined to schedule. Kept current by the same
	// /api/daemon poll as ConfigStale, because a reload can add or clear one. The
	// header shows a count; a skipped job has no runs, so this is the only place
	// the TUI can mention it at all.
	ConfigWarnings []string
	// PausedTasks maps each task whose cron schedule an operator paused to when
	// it was paused. Kept current by polling /api/tasks next to /api/daemon,
	// which has no pause state of its own.
	PausedTasks map[string]time.Time
	// TaskUsage maps each task with a measured running process to its live
	// CPU and memory use. Kept current by the same /api/tasks poll.
	TaskUsage map[string]model.ResourceUsage
	// StoppedServices holds each service the daemon reports stopped (by an
	// operator, not autostarted, or every instance exited cleanly with no
	// restart coming), so its runs offer Start rather than Stop.
	// Kept current by the same /api/tasks poll.
	StoppedServices map[string]bool
	// TaskCommands maps each task to its run command, which Tasks leaves out
	// of JSON. Kept current by the same /api/tasks poll.
	TaskCommands map[string]string
	// RunUsage maps each measured running run (by ID) to its live CPU and
	// memory use. Fed by the event stream's system samples.
	RunUsage map[string]model.ResourceUsage

	// Headless is set when the daemon runs without an interactive TUI. The
	// startup banner renders one extra dim line ("Press Ctrl+C to stop.") in
	// that case.
	Headless bool

	ScheduleWarnings []string
	// InitWarnings holds non-fatal startup hiccups (notify subsystem failures,
	// crashed-run marking errors, scheduler start hiccups). Rendered inside
	// the banner with the same ⚠ prefix as schedule warnings so they appear
	// in the banner rather than fragmenting it from above.
	InitWarnings     []string
	CrashedRuns      int64
	PendingRuns      PendingRunsSummary
	CatchUpTriggered int
}

// Label is how the TUI identifies the instance: [daemon] name when set, else
// the fingerprint.
func (s *StartupInfo) Label() string {
	return cmp.Or(s.Name, s.Fingerprint)
}

// ApplyDaemonInfo adopts the daemon-reported fields of info, as read at attach
// and refreshed by the /api/daemon poll and after a reload. Tasks are left to
// the caller: adopting a new task set also means rebuilding the sidebar.
func (s *StartupInfo) ApplyDaemonInfo(info model.DaemonInfo) {
	s.Version = info.Version
	s.Name = info.Name
	s.Fingerprint = info.Fingerprint
	s.Port = info.Port
	s.StationEnabled = info.StationEnabled
	s.SchedulingActive = info.SchedulingActive
	s.ServiceManaged = info.ServiceManaged
	s.AuthDisabled = info.AuthDisabled
	s.ConfigStale = info.ConfigStale
	s.CronChanged = info.CronChanged
	s.ConfigWarnings = info.ConfigWarnings
	s.Timezone = info.ResolvedTimezone
	s.TimezoneSource = info.TimezoneSource
	s.Capabilities = info.Capabilities
}

// WebURL returns the operator-reachable base URL of the Web UI for copy and
// browser-launch actions. It prefers the resolved ListenURL ([daemon]
// external_url, or the daemon's reachable host:port for a remote connection),
// falling back to http://localhost:<port> for a local daemon. Returns "" when
// neither is known (no Web UI / not yet populated).
func (s StartupInfo) WebURL() string {
	if s.ListenURL != "" {
		return s.ListenURL
	}
	if s.Port > 0 {
		return fmt.Sprintf("http://localhost:%d", s.Port)
	}
	return ""
}
