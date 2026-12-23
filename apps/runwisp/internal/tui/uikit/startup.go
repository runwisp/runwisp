// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package uikit

import (
	"cmp"
	"fmt"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

type PendingRunsSummary struct {
	Total   int
	Resumed int
	Queued  int
	Skipped int
	Failed  int
}

// StartupInfo gathers everything needed for the startup display. TimezoneSource
// is "config" when [daemon] timezone sets it, "system" when detected from the
// host. Empty timezone values omit the line.
type StartupInfo struct {
	Version    string
	ConfigPath string
	DataDir    string
	DBPath     string
	LogDir     string
	Port       int
	// ListenURL is the Web UI's base URL an operator can reach: [daemon] external_url
	// or http://<bind-host>:<port>, with wildcard binds mapped to localhost. Empty
	// when the Web UI is disabled.
	ListenURL string

	Name        string
	Fingerprint string
	// TLSFingerprint is the SHA-256 (hex) of the served certificate, for checking
	// against what a remote client pins on first connect. Empty on plain HTTP.
	TLSFingerprint string
	Capabilities   []model.CapInfo
	Tasks          []model.Task
	Timezone       string
	TimezoneSource string

	PasswordEphemeral bool
	Password          string
	// AuthDisabled: the daemon runs with RUNWISP_AUTH=off, so there is no password to
	// show.
	AuthDisabled bool

	StationEnabled bool
	// SchedulingActive is false when a station owns scheduling. The dashboard then
	// hides next-run panels and tabs.
	SchedulingActive bool
	// ServiceManaged: the daemon runs under systemd or launchd. The quit dialog then
	// offers a `runwisp stop` hint instead of "Shut Down", so the TUI never fights the
	// service manager.
	ServiceManaged bool
	// ConfigStale: runwisp.toml or an env_file changed on disk after the daemon
	// loaded it. Kept current by the /api/daemon poll.
	ConfigStale bool
	// CronChanged names the crontabs edited since the daemon loaded them. The stale
	// notice then names a crontab, not runwisp.toml.
	CronChanged []string
	// AppConfig: an SDK app supplies the config, so there is no runwisp.toml to
	// validate or reload from.
	AppConfig bool
	// ConfigWarnings holds the live config's non-fatal findings, chiefly crontab jobs
	// that include_cron declined to schedule. A skipped job has no runs, so this is
	// the only place the TUI can mention it.
	ConfigWarnings []string
	// PausedTasks maps each paused task to when it was paused. This and the task maps
	// below are kept current by the /api/tasks poll.
	PausedTasks map[string]time.Time
	TaskUsage   map[string]model.ResourceUsage
	// StoppedServices holds each service that is stopped (by an operator, not
	// autostarted, or every instance exited cleanly), so its runs offer Start.
	StoppedServices map[string]bool
	// TaskCommands is separate because Tasks leaves the run command out of JSON.
	TaskCommands map[string]string
	// RunUsage is live CPU and memory by run ID, fed by the event stream's samples.
	RunUsage map[string]model.ResourceUsage

	// Headless: the daemon runs without a TUI, so the banner adds "Press Ctrl+C to
	// stop."
	Headless bool

	ScheduleWarnings []string
	// InitWarnings holds non-fatal startup problems, shown inside the banner.
	InitWarnings     []string
	CrashedRuns      int64
	PendingRuns      PendingRunsSummary
	CatchUpTriggered int
}

func (s *StartupInfo) Label() string {
	return cmp.Or(s.Name, s.Fingerprint)
}

// ApplyDaemonInfo adopts the daemon-reported fields. Tasks are left to the caller,
// as a new task set also means rebuilding the sidebar.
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

// WebURL prefers ListenURL and falls back to http://localhost:<port>. It returns
// "" when neither is known.
func (s StartupInfo) WebURL() string {
	if s.ListenURL != "" {
		return s.ListenURL
	}
	if s.Port > 0 {
		return fmt.Sprintf("http://localhost:%d", s.Port)
	}
	return ""
}
