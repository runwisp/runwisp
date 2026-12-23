// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/autostart"
	"github.com/runwisp/runwisp/apps/runwisp/internal/bootid"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/cutover"
	"github.com/runwisp/runwisp/apps/runwisp/internal/datadir"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
	"github.com/spf13/cobra"
)

// This file only adapts cobra to internal/cutover. Whether RunWisp can retire
// cron is decided there.

// newCutover is cobra-free because the first run has no *cobra.Command. tweaks
// adjust the deps before New fills in its defaults.
func newCutover(f Flags, deps autostart.Deps, installer autostart.Installer, opts autostart.InstallOptions, tweaks ...func(*cutover.Deps)) *cutover.Cutover {
	// Without a saved password the daemon makes up a new one on every restart,
	// signing everyone out.
	opts.Password = servicePassword(installer)
	cd := cutover.Deps{
		Installer: installer,
		Prompter:  deps.Prompter,
		Opts:      opts,
		GOOS:      runtime.GOOS,
		Euid:      deps.Euid,
		Username:  deps.User,
		Preflight: func(ctx context.Context) (bool, error) {
			return preflightDaemon(ctx, installer, opts, f)
		},
		ReloadCommand: sudoRunwispFor(opts.Binary, "reload"),
		DaemonRunning: func() bool { return isDaemonRunning(f) },
		DaemonStale: func(ctx context.Context) bool {
			info, err := apiclient.NewUnix(localAPISocketPath(f)).GetDaemonInfo(ctx)
			return err == nil && (info.ConfigStale || len(info.CronChanged) > 0)
		},
		Reload:      func(ctx context.Context) error { return reloadRunningDaemon(ctx, f, deps.Stdout) },
		MarkBootRan: func(cfgPath string) error { return markCronBootTasksRan(cfgPath, opts.DataDir) },
	}
	for _, tweak := range tweaks {
		tweak(&cd)
	}
	return cutover.New(cd)
}

// markCronBootTasksRan records that the cron-sourced run_on_start = "boot" tasks
// already ran this boot, as cron ran them. The next boot has a new boot ID, so
// they run then as usual.
func markCronBootTasksRan(cfgPath, dataDir string) error {
	boot := bootid.Current()
	if boot == "" {
		return nil // no boot identity here: such tasks run on every start anyway
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	names := cronBootTasks(cfg)
	if len(names) == 0 {
		return nil
	}
	if err := datadir.EnsureDir(dataDir); err != nil {
		return err
	}
	// A daemon may already have this database open; WAL and busy_timeout make a
	// second writer wait instead of fail.
	db, err := storage.New(datadir.DBPath(dataDir))
	if err != nil {
		return err
	}
	defer db.Close()
	for _, name := range names {
		if err := db.SetTaskBootID(context.Background(), name, boot); err != nil {
			return err
		}
	}
	return nil
}

func cronBootTasks(cfg *config.Config) []string {
	var names []string
	for _, t := range cfg.Tasks {
		if t.Source == model.SourceCron && t.RunOnStart && t.RunOnStartMode == model.RunOnStartBoot {
			names = append(names, t.Name)
		}
	}
	return names
}

// resolveCutover is always system-wide, since retiring cron masks a system unit.
// Privilege and OS problems are blockers in the plan, so `takeover --dry-run`
// still prints what it found.
func resolveCutover(cmd *cobra.Command, f Flags, req takeoverRequest) (*cutover.Cutover, error) {
	deps, err := autostart.DefaultDeps(cmd.OutOrStdout(), os.Stdin, req.Yes)
	if err != nil {
		return nil, err
	}

	const systemWide = true
	opts, binaryErr, err := resolveServiceOptionsTolerant(cmd, deps, f, systemWide, req.Binary, true)
	if err != nil {
		return nil, err
	}
	opts.Force = req.Force

	installer, err := autostart.New(deps)
	if err != nil {
		// An OS without an installer is BlockerNotLinux's job to explain. The plan never
		// touches the installer there, so nil is fine.
		if runtime.GOOS == "linux" {
			return nil, err
		}
		installer = nil
	}

	return newCutover(f, deps, installer, opts, func(d *cutover.Deps) {
		d.AllowSkippedCronJobs = req.AllowSkippedCronJobs
		d.BinaryProblem = binaryProblem(binaryErr)
		d.RootCommand = rootRunwisp(os.Args[1:]...)
	}), nil
}

// blockedCutoverError reports every blocker at once, so a migration doesn't
// reveal its reasons one attempt at a time.
func blockedCutoverError(p cutover.Plan) error {
	switch len(p.Blockers) {
	case 0:
		return nil
	case 1:
		b := p.Blockers[0]
		return &userFacingError{title: b.Title, details: b.Details}
	}

	var body strings.Builder
	for i, b := range p.Blockers {
		if i > 0 {
			body.WriteString("\n")
		}
		fmt.Fprintf(&body, "· %s\n", b.Title)
		if b.Details != "" {
			body.WriteString(cutover.Indent(b.Details, "  "))
		}
	}
	return &userFacingError{
		title:   fmt.Sprintf("%d things stop RunWisp taking over cron", len(p.Blockers)),
		details: body.String(),
	}
}

func asUserFacing(err error) error {
	if ue, ok := errors.AsType[*cutover.UserError](err); ok {
		return &userFacingError{title: ue.Title, details: ue.Details}
	}
	return err
}

func binaryProblem(err error) error {
	if err == nil {
		return nil
	}
	if ue, ok := isUserFacing(err); ok {
		return errors.New(ue.details)
	}
	return err
}
