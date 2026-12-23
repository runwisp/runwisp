// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package cutover works out what it takes for RunWisp to become this box's only
// scheduler, and whether anything rules that out. The answer is a Plan, which
// `runwisp takeover`, `runwisp service install` and the first run render or
// execute. It lives here because internal/autostart never imports internal/config.
package cutover

import (
	"cmp"
	"context"
	"os/exec"
	"os/user"

	"github.com/runwisp/runwisp/apps/runwisp/internal/autostart"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/configedit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/cronprobe"
)

// Deps is every seam a cutover needs, so it can be tested off Linux.
type Deps struct {
	Installer autostart.Installer
	// Prompter already encodes --yes and the non-TTY refusal (ErrNeedsYes), so
	// this package never checks either.
	Prompter autostart.Prompter

	// Opts is built by cmd/runwisp, since resolving it needs cobra's
	// Flag().Changed to tell an explicit --data from a default.
	Opts autostart.InstallOptions
	// BinaryProblem is why Opts.Binary can't go into a unit (a path under /tmp,
	// say), nil when it can. It becomes a blocker rather than an error, so a
	// --dry-run still prints the whole plan.
	BinaryProblem error

	GOOS string
	// Defaults to cronprobe.SystemdBooted.
	SystemdBooted func() bool
	Euid          int
	// Username is the account running the process, for the unprivileged default
	// cron patterns. "" offers no per-user spool pattern.
	Username string
	// RootCommand re-runs this as root, for the needs-root blocker. "" means
	// "sudo runwisp takeover".
	RootCommand string
	// ReloadCommand is the command line that reloads the installed service, named
	// the way sudo finds it. "" falls back to "sudo runwisp reload".
	ReloadCommand string
	// StrayCron reports a cron daemon running outside the units autostart can
	// mask. Defaults to cronprobe.StrayCron.
	StrayCron func() bool

	// Scan reports the crontabs on this machine without needing a config.
	// Defaults to config.ScanCronSources.
	Scan func(patterns []string, cfgPath string) config.CronScan
	// Trusted checks that an existing config is safe to bake into a root-run
	// unit. Defaults to a config.AssertFileTrusted wrapper.
	Trusted func(path string) error
	// HasCrontab reports a `crontab` binary on PATH. Without one and without a
	// cron unit, this box has no cron at all. Defaults to exec.LookPath.
	HasCrontab func() bool
	// WriteConfig scaffolds a new config at path. Defaults to writing
	// config.CronStarterConfig; the first run overrides it to fold in a
	// docker-compose import.
	WriteConfig func(path string, patterns []string) error
	// WireCron inserts include_cron into an existing config. Defaults to
	// configedit.WireCronInclude.
	WireCron func(path string, patterns []string) error

	// Preflight (required) is the port and data-dir conflict check. stale means
	// our own service holds the port and the settings in its unit will change.
	Preflight func(ctx context.Context) (stale bool, err error)
	// DaemonRunning (required) is sampled once, by Compute, before the install.
	// Afterwards it would find the daemon systemd just started and reload into
	// a socket that isn't accepting connections yet.
	DaemonRunning func() bool
	// DaemonStale (optional) reports that the running daemon's config or crontabs
	// changed since it loaded them.
	DaemonStale func(ctx context.Context) bool
	// Reload hands the held jobs to a daemon that was already running.
	Reload func(ctx context.Context) error
	// MarkBootRan (optional) records that the config's cron-sourced
	// run_on_start = "boot" tasks already ran this boot. Execute calls it when
	// cron was running, before RunWisp first starts: cron ran the @reboot lines
	// at boot, and a take-over is not a reboot.
	MarkBootRan func(cfgPath string) error

	// AllowSkippedCronJobs proceeds even though some cron sources won't load.
	// Those jobs stay stopped.
	AllowSkippedCronJobs bool
}

// Cutover computes and executes plans. Plan itself is a pure value.
type Cutover struct {
	deps Deps
}

// New fills in the production default of every optional seam left nil.
func New(deps Deps) *Cutover {
	if deps.SystemdBooted == nil {
		deps.SystemdBooted = cronprobe.SystemdBooted
	}
	if deps.StrayCron == nil {
		deps.StrayCron = cronprobe.StrayCron
	}
	deps.ReloadCommand = cmp.Or(deps.ReloadCommand, "sudo runwisp reload")
	if deps.Scan == nil {
		deps.Scan = config.ScanCronSources
	}
	if deps.Trusted == nil {
		deps.Trusted = func(path string) error {
			return config.AssertFileTrusted(path, "the config file")
		}
	}
	if deps.HasCrontab == nil {
		deps.HasCrontab = func() bool {
			_, err := exec.LookPath("crontab")
			return err == nil
		}
	}
	if deps.WriteConfig == nil {
		deps.WriteConfig = func(path string, patterns []string) error {
			return configedit.WriteNew(path, config.CronStarterConfig(patterns))
		}
	}
	if deps.WireCron == nil {
		deps.WireCron = configedit.WireCronInclude
	}
	return &Cutover{deps: deps}
}

// CurrentUsername is the account running this process, or "" when it can't be
// looked up. Guessing would scaffold a config that reads no spool file.
func CurrentUsername() string {
	u, err := user.Current()
	if err != nil {
		return ""
	}
	return u.Username
}
