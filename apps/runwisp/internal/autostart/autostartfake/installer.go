// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package autostartfake holds an in-memory autostart.Installer for tests. It
// can't live in autostarttest, which autostart's own tests import.
package autostartfake

import (
	"context"
	"io"
	"os"

	"github.com/runwisp/runwisp/apps/runwisp/internal/autostart"
)

// Installer answers from its fields and records its calls. The zero value is a
// box with no unit, no cron unit and drop-in support.
type Installer struct {
	Body       []byte // Render
	Plan       autostart.Plan
	PlanErr    error
	Stat       autostart.Status
	StatErr    error
	InstallErr error
	CronUnit   string
	CronActive bool
	CronErr    error
	// NoDropIn makes SupportsPasswordDropIn report false (the launchd case).
	NoDropIn  bool
	EnvPath   string
	EnvChange autostart.DropInChange
	EnvErr    error
	// OnInstall, when set, runs inside Install (e.g. to leave a live PID file).
	OnInstall func(autostart.InstallOptions)

	Calls       []string // "install", plus whatever a test appends
	InstallOpts autostart.InstallOptions
	// ConfigAtInstall is whether opts.Config existed when Install ran.
	ConfigAtInstall bool
	EnvCalled       bool
	EnvVars         map[string]string
	Restarts        int
}

func (f *Installer) Installs() int {
	n := 0
	for _, c := range f.Calls {
		if c == "install" {
			n++
		}
	}
	return n
}

func (f *Installer) Render(autostart.InstallOptions) ([]byte, error) { return f.Body, nil }

func (f *Installer) ComputePlan(context.Context, autostart.InstallOptions) (autostart.Plan, error) {
	return f.Plan, f.PlanErr
}

func (f *Installer) Install(_ context.Context, opts autostart.InstallOptions, _ io.Writer) error {
	f.Calls = append(f.Calls, "install")
	f.InstallOpts = opts
	_, err := os.Stat(opts.Config)
	f.ConfigAtInstall = err == nil
	if f.OnInstall != nil {
		f.OnInstall(opts)
	}
	return f.InstallErr
}

func (f *Installer) Uninstall(context.Context, autostart.UninstallOptions, io.Writer) error {
	return nil
}

func (f *Installer) Status(context.Context, autostart.InstallOptions) (autostart.Status, error) {
	return f.Stat, f.StatErr
}

func (f *Installer) Stop(context.Context, autostart.InstallOptions) error { return nil }

func (f *Installer) Restart(context.Context, autostart.InstallOptions) error {
	f.Restarts++
	return nil
}

func (f *Installer) SupportsPasswordDropIn() bool { return !f.NoDropIn }

func (f *Installer) WriteEnvDropIn(_ context.Context, _ autostart.InstallOptions, _ string, vars map[string]string) (string, autostart.DropInChange, error) {
	f.EnvCalled = true
	f.EnvVars = vars
	return f.EnvPath, f.EnvChange, f.EnvErr
}

func (f *Installer) CronStatus(context.Context) (string, bool, error) {
	return f.CronUnit, f.CronActive, f.CronErr
}
