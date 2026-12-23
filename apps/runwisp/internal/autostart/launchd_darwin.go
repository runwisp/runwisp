// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build darwin

package autostart

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/datadir"
)

const (
	launchdLabelPrefix = "com.runwisp.daemon"
	launchdPlistDir    = "Library/LaunchAgents"
)

// New returns the launchd installer. macOS only ever installs a per-user
// LaunchAgent today (there is no system-wide LaunchDaemon scope yet), so
// every unit here is fingerprint-named and the fingerprint is required.
func New(deps Deps) (Installer, error) {
	if deps.Home == "" {
		return nil, errors.New("autostart: HOME is not set")
	}
	if deps.User == "" {
		return nil, errors.New("autostart: user is not set")
	}
	if deps.Fingerprint == "" {
		return nil, errors.New("autostart: fingerprint is required")
	}
	return &launchdInstaller{deps: deps}, nil
}

type launchdInstaller struct {
	deps Deps
}

// ScopeCandidates implements the per-OS half of DetectScope. macOS has no
// system-wide scope, so the system path is always empty.
func ScopeCandidates(deps Deps) (systemPath, userPath string) {
	if deps.Fingerprint == "" {
		return "", ""
	}
	l := &launchdInstaller{deps: deps}
	return "", l.plistPath()
}

// CronStatus implements Installer. macOS's cron (com.vix.cron) lives under
// SIP-protected /System/Library/LaunchDaemons, so there is never anything
// RunWisp can offer to take over here.
func (l *launchdInstaller) CronStatus(_ context.Context) (string, bool, error) {
	return "", false, nil
}

// label is the per-instance launchd label, e.g.
// "com.runwisp.daemon.bright-falcon".
func (l *launchdInstaller) label() string {
	return launchdLabelPrefix + "." + l.deps.Fingerprint
}

// domain is the launchd domain of the user's session.
func (l *launchdInstaller) domain() string { return "gui/" + strconv.Itoa(l.deps.Euid) }

// target names this instance's job for launchctl.
func (l *launchdInstaller) target() string { return l.domain() + "/" + l.label() }

func (l *launchdInstaller) plistPath() string {
	return filepath.Join(l.deps.Home, launchdPlistDir, l.label()+".plist")
}

// Render returns the rendered plist without touching disk.
func (l *launchdInstaller) Render(opts InstallOptions) ([]byte, error) {
	if opts.Station {
		return nil, ErrStationUnsupported
	}
	binarySHA, _ := fileSHA(opts.Binary)
	return RenderLaunchdPlist(LaunchdParams{
		Binary:      opts.Binary,
		Config:      opts.Config,
		DataDir:     opts.DataDir,
		Host:        opts.Host,
		Port:        opts.Port,
		Home:        l.deps.Home,
		Path:        envPathDarwin(),
		LogPath:     datadir.LogPath(opts.DataDir),
		ConfigHash:  SettingsHash(opts),
		BinarySHA:   binarySHA,
		Label:       l.label(),
		StopTimeout: opts.StopTimeout,
	})
}

func (l *launchdInstaller) ComputePlan(_ context.Context, opts InstallOptions) (Plan, error) {
	if opts.TakeOverCron {
		return Plan{}, ErrCronTakeoverUnsupported
	}
	desired, err := l.Render(opts)
	if err != nil {
		return Plan{}, err
	}
	plistPath := l.plistPath()
	plan, err := ClassifyExisting(l.deps.FS, plistPath, desired, opts.Force)
	if err != nil {
		return Plan{}, err
	}
	plan.UnitPath = plistPath
	plan.Binary = opts.Binary
	plan.Config = opts.Config
	plan.DataDir = opts.DataDir
	plan.Host = opts.Host
	plan.Port = opts.Port
	plan.Steps = l.planSteps(plan)
	return plan, nil
}

func (l *launchdInstaller) planSteps(plan Plan) []Step {
	if plan.Kind == PlanNoop || plan.Kind == PlanConflict {
		return nil
	}
	return []Step{
		{Description: "Write LaunchAgent plist\n       " + plan.UnitPath},
		{Description: "Run:  launchctl bootout " + l.target() + " (best effort)"},
		{Description: "Run:  launchctl bootstrap " + l.domain() + " " + plan.UnitPath},
		{Description: "Run:  launchctl enable " + l.target()},
	}
}

func (l *launchdInstaller) Install(ctx context.Context, opts InstallOptions, out io.Writer) error {
	plan, err := l.ComputePlan(ctx, opts)
	if err != nil {
		return err
	}
	switch plan.Kind {
	case PlanConflict:
		return fmt.Errorf("%w: %s", ErrConflict, plan.UnitPath)
	case PlanNoop:
		fmt.Fprintf(out, "Already installed. ✓\n  Plist: %s\n", plan.UnitPath)
		return nil
	}

	if err := requireConfig(l.deps.FS, opts.Config); err != nil {
		return err
	}

	renderInstallBanner(out, plan, opts)
	if err := confirmProceed(l.deps.Prompter); err != nil {
		return err
	}
	return l.applyInstall(ctx, plan, out)
}

func (l *launchdInstaller) applyInstall(ctx context.Context, plan Plan, out io.Writer) error {
	if err := l.deps.FS.WriteFile(plan.UnitPath, []byte(plan.UnitContent), 0644); err != nil {
		return fmt.Errorf("write plist: %w", err)
	}
	fmt.Fprintf(out, "Wrote %s\n", plan.UnitPath)

	// bootout is best-effort — silent on first install.
	_, _, _ = l.deps.Cmd.Run(ctx, "launchctl", "bootout", l.target())
	if _, stderr, err := l.deps.Cmd.Run(ctx, "launchctl", "bootstrap", l.domain(), plan.UnitPath); err != nil {
		return fmt.Errorf("launchctl bootstrap: %w: %s", err, string(stderr))
	}
	if _, stderr, err := l.deps.Cmd.Run(ctx, "launchctl", "enable", l.target()); err != nil {
		return fmt.Errorf("launchctl enable: %w: %s", err, string(stderr))
	}
	fmt.Fprintln(out, "Installed and started. `runwisp service status` to check.")
	return nil
}

func (l *launchdInstaller) computeUninstallPlan(_ context.Context, opts UninstallOptions) (Plan, error) {
	plistPath := l.plistPath()
	plan, err := ClassifyUninstall(l.deps.FS, plistPath, opts.Force)
	if err != nil {
		return Plan{}, err
	}
	plan.UnitPath = plistPath
	if plan.Kind == PlanUninstall {
		plan.Steps = []Step{
			{Description: "Run:  launchctl bootout " + l.target()},
			{Description: "Remove plist\n       " + plistPath},
		}
	}
	return plan, nil
}

func (l *launchdInstaller) Uninstall(ctx context.Context, opts UninstallOptions, out io.Writer) error {
	plan, err := l.computeUninstallPlan(ctx, opts)
	if err != nil {
		return err
	}
	switch plan.Kind {
	case PlanConflict:
		return fmt.Errorf("%w: %s", ErrConflict, plan.UnitPath)
	case PlanNoop:
		fmt.Fprintf(out, "Nothing to uninstall (no plist at %s). ✓\n", plan.UnitPath)
		return nil
	}

	renderUninstallBanner(out, plan, opts)
	if err := confirmUninstall(l.deps.Prompter, opts); err != nil {
		return err
	}

	if _, stderr, err := l.deps.Cmd.Run(ctx, "launchctl", "bootout", l.target()); err != nil {
		fmt.Fprintf(out, "Warning: launchctl bootout: %v %s\n", err, string(stderr))
	}
	if err := l.deps.FS.Remove(plan.UnitPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove plist: %w", err)
	}
	fmt.Fprintf(out, "Removed %s\n", plan.UnitPath)

	if opts.Purge {
		if err := purgeDataDir(out, opts.DataDir); err != nil {
			return err
		}
	}
	fmt.Fprintln(out, "Uninstalled.")
	return nil
}

// Stop implements Installer: asks launchd to SIGTERM the job. The daemon's
// graceful shutdown exits 0, and KeepAlive{SuccessfulExit:false} does not
// respawn successful exits, so the job stays down until login or Restart.
func (l *launchdInstaller) Stop(ctx context.Context, _ InstallOptions) error {
	if _, stderr, err := l.deps.Cmd.Run(ctx, "launchctl", "kill", "SIGTERM", l.target()); err != nil {
		return fmt.Errorf("launchctl kill SIGTERM: %w: %s", err, string(stderr))
	}
	return nil
}

// Restart implements Installer: kickstart -k kills the running instance (if
// any) and starts a fresh one.
func (l *launchdInstaller) Restart(ctx context.Context, _ InstallOptions) error {
	if _, stderr, err := l.deps.Cmd.Run(ctx, "launchctl", "kickstart", "-k", l.target()); err != nil {
		return fmt.Errorf("launchctl kickstart -k: %w: %s", err, string(stderr))
	}
	return nil
}

// SupportsPasswordDropIn implements Installer. launchd has no unit drop-in
// mechanism, and rewriting the plist's EnvironmentVariables to embed a secret is
// out of scope, so the caller tells the operator to set RUNWISP_PASSWORD.
func (l *launchdInstaller) SupportsPasswordDropIn() bool {
	return false
}

// WriteEnvDropIn implements Installer. launchd has no override-directory
// mechanism analogous to systemd's `<unit>.d/` — carrying RUNWISP_* into the
// plist would mean rewriting its EnvironmentVariables dict, which is out of
// scope (and would put any captured secret at the plist's 0644, not 0600).
// No-op: the caller falls back to telling the operator to set them itself.
func (l *launchdInstaller) WriteEnvDropIn(_ context.Context, _ InstallOptions, _ string, _ map[string]string) (string, DropInChange, error) {
	return "", DropInUnchanged, nil
}

func (l *launchdInstaller) Status(ctx context.Context, opts InstallOptions) (Status, error) {
	plistPath := l.plistPath()
	st := Status{
		OS:       "darwin",
		UnitPath: plistPath,
		Binary:   opts.Binary,
		DataDir:  opts.DataDir,
		Linger:   true, // N/A on macOS — LaunchAgents fire on login.
		LogsHint: "tail -f " + datadir.LogPath(opts.DataDir),
	}
	if existing, err := l.deps.FS.ReadFile(plistPath); err == nil {
		st.UnitExists = true
		parsed := extractMarkers(existing)
		st.UnitManaged = parsed.managed
		st.UnitConfigHash = parsed.configHash
		st.ExpectedBinarySHA = parsed.binarySHA
		st.Installed = parsed.managed
		st.ExpectedConfigHash = SettingsHash(opts)
	}
	st.fillBinary(opts.Binary)
	if stdout, _, err := l.deps.Cmd.Run(ctx, "launchctl", "print", l.target()); err == nil {
		body := string(stdout)
		st.Running = strings.Contains(body, "state = running")
		st.Autostart = !strings.Contains(body, "disabled = true")
	}
	st.fillDataDir(l.deps.FS, opts.DataDir)
	return st, nil
}

// envPathDarwin returns the PATH the LaunchAgent will inherit.
func envPathDarwin() string {
	return envPathOrDefault("/usr/local/bin:/usr/bin:/bin:/opt/homebrew/bin")
}
