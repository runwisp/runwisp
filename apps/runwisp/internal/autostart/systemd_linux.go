// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package autostart

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
)

const (
	systemdUserUnitDir   = ".config/systemd/user"
	systemdSystemUnitDir = "/etc/systemd/system"

	// defaultPATH is a fallback: systemd does not pass a $PATH to user units.
	defaultPATH = "/usr/local/bin:/usr/bin:/bin"

	systemctlUserFlag = "--user"

	systemctlDaemonReload = "daemon-reload"
)

// New returns the systemd installer. A missing fingerprint is fine here: only
// the user scope needs one, and requireFingerprint checks it there.
func New(deps Deps) (Installer, error) {
	if deps.Home == "" {
		return nil, errors.New("autostart: HOME is not set")
	}
	if deps.User == "" {
		return nil, errors.New("autostart: user is not set")
	}
	return &systemdInstaller{deps: deps}, nil
}

type systemdInstaller struct {
	deps Deps
}

func (s *systemdInstaller) requireFingerprint(systemWide bool) error {
	if systemWide || s.deps.Fingerprint != "" {
		return nil
	}
	return errors.New("autostart: fingerprint is required for a user-scoped unit")
}

// serviceName returns the unit basename. The system-wide unit has a fixed name
// because there is one per host; a fingerprint would make the name depend on
// the directory `service install` ran from.
func (s *systemdInstaller) serviceName(systemWide bool) string {
	if systemWide {
		return "runwisp.service"
	}
	return "runwisp-" + s.deps.Fingerprint + ".service"
}

func (s *systemdInstaller) unitPath(systemWide bool) string {
	if systemWide {
		return filepath.Join(systemdSystemUnitDir, s.serviceName(systemWide))
	}
	return filepath.Join(s.deps.Home, systemdUserUnitDir, s.serviceName(systemWide))
}

func ScopeCandidates(deps Deps) (systemPath, userPath string) {
	s := &systemdInstaller{deps: deps}
	systemPath = s.unitPath(true)
	if deps.Fingerprint != "" {
		userPath = s.unitPath(false)
	}
	return systemPath, userPath
}

// systemctlInvocation is the one place that decides how a systemctl call is
// scoped and privileged (sudo or --user). Element 0 is the program to run.
func systemctlInvocation(systemWide bool, euid int, args ...string) []string {
	if !systemWide {
		return append([]string{"systemctl", systemctlUserFlag}, args...)
	}
	if euid == 0 {
		return append([]string{"systemctl"}, args...)
	}
	return append([]string{"sudo", "systemctl"}, args...)
}

// unprivileged is the euid for which systemctlInvocation adds no sudo prefix.
const unprivileged = 0

// systemctlCommandLine renders a systemctlInvocation as text, so what the
// operator is shown can't drift from the argv that runs.
func systemctlCommandLine(systemWide bool, euid int, args ...string) string {
	return strings.Join(systemctlInvocation(systemWide, euid, args...), " ")
}

func (s *systemdInstaller) runSystemctl(ctx context.Context, systemWide bool, args ...string) ([]byte, []byte, error) {
	argv := systemctlInvocation(systemWide, s.deps.Euid, args...)
	return s.deps.Cmd.Run(ctx, argv[0], argv[1:]...)
}

// querySystemctl runs a read-only systemctl call. Any user may query the
// system manager, so it never asks for sudo.
func (s *systemdInstaller) querySystemctl(ctx context.Context, systemWide bool, args ...string) ([]byte, []byte, error) {
	argv := systemctlInvocation(systemWide, unprivileged, args...)
	return s.deps.Cmd.Run(ctx, argv[0], argv[1:]...)
}

func (s *systemdInstaller) renderUnit(opts InstallOptions) ([]byte, error) {
	// At plan time the target may not exist yet, or hold the previous version.
	binarySHA, _ := fileSHA(cmp.Or(opts.CopyBinaryFrom, opts.Binary))
	configHash := SettingsHash(opts)
	params := SystemdParams{
		Binary:         opts.Binary,
		Config:         opts.Config,
		DataDir:        opts.DataDir,
		Host:           opts.Host,
		Port:           opts.Port,
		Home:           s.deps.Home,
		Path:           envPath(),
		ConfigHash:     configHash,
		BinarySHA:      binarySHA,
		System:         opts.System,
		StopTimeout:    opts.StopTimeout,
		MaskedCronUnit: opts.maskedCronUnit,
		CronPriorState: opts.cronPriorState,
		Station:        opts.Station,
	}
	if wantsCronFailsafe(opts) {
		params.CronFailsafeUnit = cronFailsafeUnitName
	}
	return RenderSystemdUnit(params)
}

func (s *systemdInstaller) Render(opts InstallOptions) ([]byte, error) {
	if err := s.requireFingerprint(opts.System); err != nil {
		return nil, err
	}
	var err error
	opts.maskedCronUnit, opts.cronPriorState, err = s.resolveMaskedCronUnit(context.Background(), opts)
	if err != nil {
		return nil, err
	}
	return s.renderUnit(opts)
}

func (s *systemdInstaller) ComputePlan(ctx context.Context, opts InstallOptions) (Plan, error) {
	if err := s.requireFingerprint(opts.System); err != nil {
		return Plan{}, err
	}
	var err error
	opts.maskedCronUnit, opts.cronPriorState, err = s.resolveMaskedCronUnit(ctx, opts)
	if err != nil {
		return Plan{}, err
	}
	desired, err := s.renderUnit(opts)
	if err != nil {
		return Plan{}, err
	}
	unitPath := s.unitPath(opts.System)
	plan, err := ClassifyExisting(s.deps.FS, unitPath, desired, opts.Force)
	if err != nil {
		return Plan{}, err
	}

	// A system-wide unit starts under PID 1, so linger doesn't apply.
	var lingerOn bool
	if !opts.System {
		lingerOn, _ = s.checkLinger(ctx)
	}
	plan.UnitPath = unitPath
	plan.Binary = opts.Binary
	plan.Config = opts.Config
	plan.DataDir = opts.DataDir
	plan.Host = opts.Host
	plan.Port = opts.Port
	plan.LingerOn = lingerOn
	plan.CronUnit = opts.maskedCronUnit
	if wantsCronFailsafe(opts) {
		failsafe, err := RenderCronFailsafeUnit(CronFailsafeParams{Service: s.serviceName(true), CronUnit: handBackUnits(opts.maskedCronUnit, opts.cronPriorState)})
		if err != nil {
			return Plan{}, err
		}
		plan.CronFailsafe = string(failsafe)
	}
	plan.Steps = s.planSteps(plan, opts)
	return plan, nil
}

func (s *systemdInstaller) planSteps(plan Plan, opts InstallOptions) []Step {
	if plan.Kind == PlanNoop || plan.Kind == PlanConflict {
		return nil
	}
	var steps []Step
	if binaryCopyNeeded(opts) {
		steps = append(steps, Step{
			Description: fmt.Sprintf("Copy the binary to a root-owned path, so only root can change what the service runs\n       %s → %s",
				opts.CopyBinaryFrom, opts.Binary),
		})
	}
	steps = append(steps, Step{
		Description: "Write unit file\n       " + plan.UnitPath,
	})
	if plan.CronFailsafe != "" {
		steps = append(steps, Step{
			Description: fmt.Sprintf("Write failsafe unit (starts %s again if RunWisp keeps failing)\n       %s",
				textutil.JoinAnd(strings.Fields(plan.CronUnit)), cronFailsafePath()),
		})
	}
	steps = append(steps, Step{
		Description: s.daemonReloadCmd(opts.System),
	})
	if !opts.System && !plan.LingerOn {
		steps = append(steps, Step{
			Description: fmt.Sprintf("Run:  loginctl enable-linger %s         ← needs sudo", s.deps.User),
		})
	}
	if opts.TakeOverCron && plan.CronUnit != "" {
		steps = append(steps,
			Step{Description: "Run:  " + systemctlCommandLine(true, s.deps.Euid, "stop", plan.CronUnit)},
			Step{Description: "Run:  " + systemctlCommandLine(true, s.deps.Euid, "mask", plan.CronUnit)},
		)
	}
	steps = append(steps, Step{
		Description: s.enableNowCmd(opts.System),
	})
	if s.deps.WSL {
		steps = append(steps, Step{
			Description: "Print Windows Task Scheduler PowerShell snippet (Windows-side autostart)",
		})
	}
	return steps
}

func (s *systemdInstaller) daemonReloadCmd(systemWide bool) string {
	return "Run:  " + systemctlCommandLine(systemWide, s.deps.Euid, systemctlDaemonReload)
}

func (s *systemdInstaller) enableNowCmd(systemWide bool) string {
	return "Run:  " + systemctlCommandLine(systemWide, s.deps.Euid, "enable", "--now", s.serviceName(systemWide))
}

func (s *systemdInstaller) Install(ctx context.Context, opts InstallOptions, out io.Writer) error {
	plan, err := s.ComputePlan(ctx, opts)
	if err != nil {
		return err
	}

	switch plan.Kind {
	case PlanConflict:
		return fmt.Errorf("%w: %s", ErrConflict, plan.UnitPath)
	case PlanNoop:
		fmt.Fprintf(out, "Already installed. ✓\n  Unit: %s\n", plan.UnitPath)
		if opts.TakeOverCron && plan.CronUnit != "" {
			return s.reassertCronTakeover(ctx, opts, plan, out)
		}
		return s.enableIfNotLoaded(ctx, opts.System)
	}

	if err := requireConfig(s.deps.FS, opts.Config); err != nil {
		return err
	}

	if !opts.PreConfirmed {
		renderInstallBanner(out, plan, opts)
		if err := confirmProceed(s.deps.Prompter); err != nil {
			return err
		}
	}

	return s.applyInstall(ctx, plan, opts, out)
}

// installBinary copies the invoking binary to where the unit runs it, then
// links the user's copy to it so both names run the same binary.
func installBinary(opts InstallOptions, out io.Writer) error {
	if binaryCopyNeeded(opts) {
		if err := copyBinary(opts.CopyBinaryFrom, opts.Binary); err != nil {
			return fmt.Errorf("copy binary: %w", err)
		}
		fmt.Fprintf(out, "Copied %s to %s\n", opts.CopyBinaryFrom, opts.Binary)
	}
	if owner, ok := sudoOwnerFromEnv(); ok && opts.CopyBinaryFrom != "" {
		if linked, err := linkUserCopy(opts.CopyBinaryFrom, opts.Binary, owner); err != nil {
			fmt.Fprintf(out, "Note: could not link %s to %s (%v). Run 'sudo runwisp upgrade' to upgrade the service.\n", opts.CopyBinaryFrom, opts.Binary, err)
		} else if linked {
			fmt.Fprintf(out, "Replaced %s with a link to %s, so `runwisp` and `sudo runwisp` run the same binary\n", opts.CopyBinaryFrom, opts.Binary)
		}
	}
	return nil
}

func (s *systemdInstaller) applyInstall(ctx context.Context, plan Plan, opts InstallOptions, out io.Writer) error {
	if err := installBinary(opts, out); err != nil {
		return err
	}
	if err := s.deps.FS.WriteFile(plan.UnitPath, []byte(plan.UnitContent), 0644); err != nil {
		return fmt.Errorf("write unit: %w", err)
	}
	fmt.Fprintf(out, "Wrote %s\n", plan.UnitPath)
	if plan.CronFailsafe != "" {
		if err := s.deps.FS.WriteFile(cronFailsafePath(), []byte(plan.CronFailsafe), 0644); err != nil {
			return fmt.Errorf("write failsafe unit: %w", err)
		}
		fmt.Fprintf(out, "Wrote %s\n", cronFailsafePath())
	}
	if err := s.savePassword(opts, out); err != nil {
		// Best-effort: without it the daemon makes up a password each start.
		fmt.Fprintf(out, "Note: could not save a Web UI password (%v). Set RUNWISP_PASSWORD for the service yourself.\n", err)
	}

	if err := s.runDaemonReload(ctx, opts.System); err != nil {
		return err
	}

	if err := s.enableLingerIfNeeded(ctx, opts, plan, out); err != nil {
		return err
	}

	cronPrior, err := s.takeOverCronIfRequested(ctx, opts, plan, out)
	if err != nil {
		return err
	}

	if err := s.runEnableNow(ctx, opts.System); err != nil {
		s.rollbackCronTakeover(ctx, opts, plan, cronPrior, out)
		return err
	}

	// `enable --now` returns once a Type=simple process is forked, so the
	// daemon may already be crash-looping. The install itself succeeded and
	// Restart=on-failure may still bring it up, so this only warns.
	if s.awaitActiveAfterInstall(ctx, opts.System, s.serviceName(opts.System)) {
		fmt.Fprintln(out, "Installed and started. `runwisp service status` to check.")
	} else {
		fmt.Fprintln(out, "Installed and enabled, but the service is not active yet.")
		fmt.Fprintln(out, "It may still be starting, or it's already crash-looping — check:")
		fmt.Fprintf(out, "  %s\n", logsHint(opts.System, s.serviceName(opts.System)))
		fmt.Fprintln(out, "  runwisp service status")
	}

	if s.deps.WSL {
		fmt.Fprint(out, "\n"+wslTaskSchedulerPostscript()+"\n")
	}
	return nil
}

// enableLingerIfNeeded lets a per-user unit survive logout.
func (s *systemdInstaller) enableLingerIfNeeded(ctx context.Context, opts InstallOptions, plan Plan, out io.Writer) error {
	if opts.System || plan.LingerOn {
		return nil
	}
	return s.enableLinger(ctx, out)
}

// takeOverCronIfRequested stops and masks cron when asked to. If the mask fails
// after the stop landed, it rolls back, or the box would have no scheduler at
// all. If the stop itself never landed, cron was not touched and must not be
// "restored".
func (s *systemdInstaller) takeOverCronIfRequested(ctx context.Context, opts InstallOptions, plan Plan, out io.Writer) (string, error) {
	if !opts.TakeOverCron {
		return "", nil
	}
	cronPrior, stopped, err := s.stopAndMaskCron(ctx, plan.CronUnit, out)
	if err != nil {
		if stopped {
			s.rollbackCronTakeover(ctx, opts, plan, cronPrior, out)
		}
		return "", fmt.Errorf("take over cron: %w", err)
	}
	return cronPrior, nil
}

// rollbackCronTakeover restores cron after a take-over step fails partway.
// Best-effort: a restore failure is a warning, so it can't hide the original
// error.
func (s *systemdInstaller) rollbackCronTakeover(ctx context.Context, opts InstallOptions, plan Plan, cronPrior string, out io.Writer) {
	if !opts.TakeOverCron {
		return
	}
	if rbErr := s.restoreCron(ctx, plan.CronUnit, cronPrior, out); rbErr != nil {
		fmt.Fprintf(out, "Warning: cron could not be restored: %v\n", rbErr)
		fmt.Fprintf(out, "Warning: run 'sudo systemctl unmask %s' by hand to bring back a scheduler.\n", plan.CronUnit)
	}
}

func (s *systemdInstaller) runDaemonReload(ctx context.Context, systemWide bool) error {
	_, stderr, err := s.runSystemctl(ctx, systemWide, systemctlDaemonReload)
	if err != nil {
		return fmt.Errorf("%s: %w: %s", systemctlCommandLine(systemWide, unprivileged, systemctlDaemonReload), err, string(stderr))
	}
	return nil
}

func (s *systemdInstaller) enableLinger(ctx context.Context, out io.Writer) error {
	fmt.Fprintf(out, "Running: sudo loginctl enable-linger %s\n", s.deps.User)
	_, stderr, err := s.deps.Cmd.Run(ctx, "sudo", "loginctl", "enable-linger", s.deps.User)
	if err != nil {
		return fmt.Errorf("loginctl enable-linger: %w: %s", err, string(stderr))
	}
	return nil
}

// enableIfNotLoaded finishes an install whose unit file is on disk but which
// systemd never enabled (e.g. it failed at daemon-reload). is-enabled exits
// non-zero for anything but enabled, so only stdout counts.
func (s *systemdInstaller) enableIfNotLoaded(ctx context.Context, systemWide bool) error {
	stdout, _, _ := s.querySystemctl(ctx, systemWide, "is-enabled", s.serviceName(systemWide))
	if strings.TrimSpace(string(stdout)) == "enabled" {
		return nil
	}
	if err := s.runDaemonReload(ctx, systemWide); err != nil {
		return err
	}
	return s.runEnableNow(ctx, systemWide)
}

func (s *systemdInstaller) runEnableNow(ctx context.Context, systemWide bool) error {
	_, stderr, err := s.runSystemctl(ctx, systemWide, "enable", "--now", s.serviceName(systemWide))
	if err != nil {
		return fmt.Errorf("%s: %w: %s", systemctlCommandLine(systemWide, unprivileged, "enable", "--now"), err, string(stderr))
	}
	return nil
}

// Long enough to catch a unit that crash-loops at once, short enough not to
// slow down a normal install.
const (
	installActivePollAttempts = 5
	installActivePollInterval = 400 * time.Millisecond
)

// awaitActiveAfterInstall polls `is-active` a bounded number of times, to tell
// a real startup from an immediate crash loop.
func (s *systemdInstaller) awaitActiveAfterInstall(ctx context.Context, systemWide bool, name string) bool {
	for attempt := 0; ; attempt++ {
		if stdout, _, err := s.querySystemctl(ctx, systemWide, "is-active", name); err == nil &&
			strings.TrimSpace(string(stdout)) == "active" {
			return true
		}
		if attempt == installActivePollAttempts-1 || ctx.Err() != nil {
			return false
		}
		s.deps.Sleep(installActivePollInterval)
	}
}

// Stop stops the unit without disabling it.
func (s *systemdInstaller) Stop(ctx context.Context, opts InstallOptions) error {
	return s.runSystemctlVerb(ctx, opts.System, "stop")
}

// Restart clears the unit's failed state first: systemd counts manual starts
// toward StartLimitBurst, so a few quick restarts would otherwise trip the
// crash-loop limit and hand the jobs back to cron.
func (s *systemdInstaller) Restart(ctx context.Context, opts InstallOptions) error {
	if err := s.requireFingerprint(opts.System); err != nil {
		return err
	}
	_, _, _ = s.runSystemctl(ctx, opts.System, "reset-failed", s.serviceName(opts.System))
	return s.runSystemctlVerb(ctx, opts.System, "restart")
}

func (s *systemdInstaller) dropInPath(systemWide bool, name string) string {
	return filepath.Join(s.unitPath(systemWide)+".d", name)
}

// ownedDropIns are the drop-ins RunWisp writes. Uninstall removes exactly these
// and leaves any file an operator put there.
var ownedDropIns = []string{PasswordDropInName, EnvDropInName}

func (s *systemdInstaller) existingOwnedDropIns(systemWide bool) []string {
	var found []string
	for _, name := range ownedDropIns {
		path := s.dropInPath(systemWide, name)
		if _, err := s.deps.FS.Stat(path); err == nil {
			found = append(found, path)
		}
	}
	return found
}

// removeOwnedDropIns deletes RunWisp's drop-ins, then the `<unit>.d/` directory
// if that leaves it empty. Otherwise it names the directory it left behind.
func (s *systemdInstaller) removeOwnedDropIns(systemWide bool, out io.Writer) {
	for _, path := range s.existingOwnedDropIns(systemWide) {
		if err := s.deps.FS.Remove(path); err != nil {
			fmt.Fprintf(out, "Warning: remove drop-in %s: %v\n", path, err)
			continue
		}
		fmt.Fprintf(out, "Removed %s\n", path)
	}
	dir := s.unitPath(systemWide) + ".d"
	switch err := s.deps.FS.Remove(dir); {
	case err == nil:
		fmt.Fprintf(out, "Removed %s\n", dir)
	case !errors.Is(err, fs.ErrNotExist):
		fmt.Fprintf(out, "Left %s in place: it holds files RunWisp did not write.\n", dir)
	}
}

func (s *systemdInstaller) SupportsPasswordDropIn() bool {
	return true
}

// savePassword writes the password drop-in before the first start; the
// daemon-reload in applyInstall picks it up. An existing drop-in is left alone,
// so a saved password is never rotated.
func (s *systemdInstaller) savePassword(opts InstallOptions, out io.Writer) error {
	if opts.Password == "" {
		return nil
	}
	path := s.dropInPath(opts.System, PasswordDropInName)
	if _, err := s.deps.FS.Stat(path); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	restart := s.restartCommand(opts.System)
	content, err := passwordDropInContent(opts.Password, restart)
	if err != nil {
		return err
	}
	if err := s.deps.FS.WriteFile(path, []byte(content), 0o600); err != nil {
		return fmt.Errorf("write password drop-in %s: %w", path, err)
	}
	fmt.Fprintf(out, "Generated a Web UI password and saved it to %s (0600):\n\n    %s\n\n", path, opts.Password)
	if opts.System {
		fmt.Fprintln(out, "Print it again with: sudo runwisp password")
	}
	fmt.Fprintf(out, "To rotate it, change RUNWISP_PASSWORD in that file and run: %s\n", restart)
	return nil
}

func (s *systemdInstaller) restartCommand(systemWide bool) string {
	if systemWide {
		return "sudo systemctl restart " + strings.TrimSuffix(s.serviceName(true), ".service")
	}
	return systemctlCommandLine(false, s.deps.Euid, "restart", s.serviceName(false))
}

// passwordDropInContent is envDropInContent plus a second header line on how to
// rotate the password. ManagedMarker must stay the first line.
func passwordDropInContent(password, restart string) (string, error) {
	content, err := envDropInContent(map[string]string{"RUNWISP_PASSWORD": password})
	if err != nil {
		return "", err
	}
	return strings.Replace(content, ManagedMarker+"\n",
		ManagedMarker+"\n# To rotate, change RUNWISP_PASSWORD below and run: "+restart+"\n", 1), nil
}

// envDropInContent renders one systemd-escaped Environment="KEY=VALUE" line per
// entry, sorted by key so the output is deterministic.
func envDropInContent(vars map[string]string) (string, error) {
	fields := make(map[string]string, len(vars)*2)
	keys := make([]string, 0, len(vars))
	for k, v := range vars {
		keys = append(keys, k)
		fields["key "+k] = k
		fields["value of "+k] = v
	}
	if err := rejectControlChars(fields); err != nil {
		return "", err
	}
	slices.Sort(keys)

	var b strings.Builder
	b.WriteString(ManagedMarker + "\n[Service]\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "Environment=\"%s=%s\"\n", k, systemdEscape(vars[k]))
	}
	return b.String(), nil
}

func (s *systemdInstaller) WriteEnvDropIn(ctx context.Context, opts InstallOptions, name string, vars map[string]string) (string, DropInChange, error) {
	if err := s.requireFingerprint(opts.System); err != nil {
		return "", DropInUnchanged, err
	}
	path := s.dropInPath(opts.System, name)

	if len(vars) == 0 {
		return s.removeEnvDropIn(ctx, opts.System, path)
	}
	return s.rewriteEnvDropIn(ctx, opts.System, path, vars)
}

// removeEnvDropIn returns DropInUnchanged, with no systemctl call, when the
// file is already absent.
func (s *systemdInstaller) removeEnvDropIn(ctx context.Context, systemWide bool, path string) (string, DropInChange, error) {
	if _, err := s.deps.FS.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return path, DropInUnchanged, nil
		}
		return "", DropInUnchanged, err
	}
	if err := s.deps.FS.Remove(path); err != nil {
		return "", DropInUnchanged, fmt.Errorf("remove env drop-in %s: %w", path, err)
	}
	if err := s.reloadAfterDropInChange(ctx, systemWide, "removing"); err != nil {
		return "", DropInUnchanged, err
	}
	return path, DropInRemoved, nil
}

// rewriteEnvDropIn skips the write and the reload when the content already
// matches, so an unchanged re-install needs no restart.
func (s *systemdInstaller) rewriteEnvDropIn(ctx context.Context, systemWide bool, path string, vars map[string]string) (string, DropInChange, error) {
	content, err := envDropInContent(vars)
	if err != nil {
		return "", DropInUnchanged, err
	}
	if existing, readErr := s.deps.FS.ReadFile(path); readErr == nil {
		if string(existing) == content {
			return path, DropInUnchanged, nil
		}
	} else if !errors.Is(readErr, fs.ErrNotExist) {
		return "", DropInUnchanged, readErr
	}

	if err := s.deps.FS.WriteFile(path, []byte(content), 0o600); err != nil {
		return "", DropInUnchanged, fmt.Errorf("write env drop-in %s: %w", path, err)
	}
	if err := s.reloadAfterDropInChange(ctx, systemWide, "writing"); err != nil {
		return "", DropInUnchanged, err
	}
	return path, DropInWritten, nil
}

// reloadAfterDropInChange runs the daemon-reload systemd needs before a restart
// picks up a changed drop-in.
func (s *systemdInstaller) reloadAfterDropInChange(ctx context.Context, systemWide bool, action string) error {
	if _, stderr, err := s.runSystemctl(ctx, systemWide, systemctlDaemonReload); err != nil {
		return fmt.Errorf("daemon-reload after %s env drop-in: %w: %s", action, err, strings.TrimSpace(string(stderr)))
	}
	return nil
}

func (s *systemdInstaller) runSystemctlVerb(ctx context.Context, systemWide bool, verb string) error {
	if err := s.requireFingerprint(systemWide); err != nil {
		return err
	}
	_, stderr, err := s.runSystemctl(ctx, systemWide, verb, s.serviceName(systemWide))
	if err != nil {
		return fmt.Errorf("%s: %w: %s", systemctlCommandLine(systemWide, unprivileged, verb), err, string(stderr))
	}
	return nil
}

func (s *systemdInstaller) computeUninstallPlan(_ context.Context, opts UninstallOptions) (Plan, error) {
	if err := s.requireFingerprint(opts.System); err != nil {
		return Plan{}, err
	}
	unitPath := s.unitPath(opts.System)
	plan, err := ClassifyUninstall(s.deps.FS, unitPath, opts.Force)
	if err != nil {
		return Plan{}, err
	}
	plan.UnitPath = unitPath
	if plan.Kind == PlanUninstall {
		name := s.serviceName(opts.System)
		plan.Steps = []Step{
			{Description: "Run:  " + systemctlCommandLine(opts.System, s.deps.Euid, "stop", name)},
			{Description: "Run:  " + systemctlCommandLine(opts.System, s.deps.Euid, "disable", name)},
			{Description: "Remove unit file\n       " + unitPath},
			{Description: "Run:  " + systemctlCommandLine(opts.System, s.deps.Euid, systemctlDaemonReload)},
		}
		if dropIns := s.existingOwnedDropIns(opts.System); len(dropIns) > 0 {
			plan.Steps = append(plan.Steps, Step{Description: "Remove drop-ins\n       " + strings.Join(dropIns, "\n       ")})
		}
		if opts.System {
			if _, err := s.deps.FS.Stat(cronFailsafePath()); err == nil {
				plan.Steps = append(plan.Steps, Step{Description: "Remove failsafe unit\n       " + cronFailsafePath()})
			}
		}
		// Cron masked some other way (by hand, or by another instance) is not
		// ours to touch, so only this unit's own marker counts.
		unit, prior := s.cronMarkerFromUnitFile(unitPath)
		if handBack := handBackUnits(unit, prior); handBack != "" {
			plan.CronUnit, plan.cronPrior = unit, prior
			desc := "Run:  " + systemctlCommandLine(true, s.deps.Euid, "unmask", handBack)
			if restartsAny(prior) {
				desc += " (and restart it)"
			}
			plan.Steps = append(plan.Steps, Step{Description: desc})
		}
	}
	return plan, nil
}

func (s *systemdInstaller) Uninstall(ctx context.Context, opts UninstallOptions, out io.Writer) error {
	plan, err := s.computeUninstallPlan(ctx, opts)
	if err != nil {
		return err
	}

	switch plan.Kind {
	case PlanConflict:
		return fmt.Errorf("%w: %s", ErrConflict, plan.UnitPath)
	case PlanNoop:
		fmt.Fprintf(out, "Nothing to uninstall (no unit at %s). ✓\n", plan.UnitPath)
		return nil
	}

	renderUninstallBanner(out, plan, opts)
	if err := confirmUninstall(s.deps.Prompter, opts); err != nil {
		return err
	}

	return s.applyUninstall(ctx, plan, opts, out)
}

func (s *systemdInstaller) applyUninstall(ctx context.Context, plan Plan, opts UninstallOptions, out io.Writer) error {
	name := s.serviceName(opts.System)
	// Best-effort: the unit may already be stopped, and its file still has
	// to go.
	if _, stderr, err := s.runSystemctl(ctx, opts.System, "stop", name); err != nil {
		fmt.Fprintf(out, "Warning: %s: %v %s\n", systemctlCommandLine(opts.System, unprivileged, "stop"), err, string(stderr))
	}
	// RunWisp is stopped from here on, so cron goes back however the rest
	// ends, or the box has no scheduler. Best-effort, so it can't fail the
	// uninstall of a unit that may already be gone.
	cronPending := plan.CronUnit != ""
	restoreCron := func() {
		if !cronPending {
			return
		}
		cronPending = false
		if err := s.restoreCron(ctx, plan.CronUnit, plan.cronPrior, out); err != nil {
			fmt.Fprintf(out, "Warning: %v\n", err)
		}
	}
	defer restoreCron()
	if _, stderr, err := s.runSystemctl(ctx, opts.System, "disable", name); err != nil {
		fmt.Fprintf(out, "Warning: %s: %v %s\n", systemctlCommandLine(opts.System, unprivileged, "disable"), err, string(stderr))
	}
	if err := s.deps.FS.Remove(plan.UnitPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove unit: %w", err)
	}
	fmt.Fprintf(out, "Removed %s\n", plan.UnitPath)
	s.removeOwnedDropIns(opts.System, out)
	if opts.System {
		if err := s.deps.FS.Remove(cronFailsafePath()); err == nil {
			fmt.Fprintf(out, "Removed %s\n", cronFailsafePath())
		} else if !errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(out, "Warning: remove failsafe unit: %v\n", err)
		}
	}
	if _, stderr, err := s.runSystemctl(ctx, opts.System, systemctlDaemonReload); err != nil {
		fmt.Fprintf(out, "Warning: %s: %v %s\n", systemctlCommandLine(opts.System, unprivileged, systemctlDaemonReload), err, string(stderr))
	}
	restoreCron()
	if opts.Purge {
		if err := purgeDataDir(out, opts.DataDir); err != nil {
			return err
		}
	}
	fmt.Fprintln(out, "Uninstalled.")
	return nil
}

func (s *systemdInstaller) Status(ctx context.Context, opts InstallOptions) (Status, error) {
	if err := s.requireFingerprint(opts.System); err != nil {
		return Status{}, err
	}
	unitPath := s.unitPath(opts.System)
	name := s.serviceName(opts.System)
	st := Status{
		OS:       "linux",
		System:   opts.System,
		UnitPath: unitPath,
		Binary:   opts.Binary,
		DataDir:  opts.DataDir,
		LogsHint: logsHint(opts.System, name),
	}
	s.populateUnitStatus(ctx, opts, unitPath, &st)
	st.fillBinary(opts.Binary)
	s.populateRuntimeStatus(ctx, opts, name, &st)
	st.fillDataDir(s.deps.FS, opts.DataDir)
	return st, nil
}

func (s *systemdInstaller) populateUnitStatus(ctx context.Context, opts InstallOptions, unitPath string, st *Status) {
	existing, err := s.deps.FS.ReadFile(unitPath)
	if err != nil {
		return
	}
	st.UnitExists = true
	parsed := extractMarkers(existing)
	st.UnitManaged = parsed.managed
	st.UnitConfigHash = parsed.configHash
	st.ExpectedBinarySHA = parsed.binarySHA
	st.Installed = parsed.managed
	st.ExpectedConfigHash = SettingsHash(opts)
	// An install that never took over cron makes no extra systemctl calls.
	if parsed.maskedCron == "" {
		return
	}
	st.CronUnit = parsed.maskedCron
	st.CronMasked = true
	for _, unit := range strings.Fields(parsed.maskedCron) {
		_, activeState, unitFileState, err := s.probeCronUnit(ctx, unit)
		if err != nil {
			st.CronMasked = false
			continue
		}
		st.CronMasked = st.CronMasked && unitFileState == "masked"
		st.CronActive = st.CronActive || activeState == "active"
	}
}

func (s *systemdInstaller) populateRuntimeStatus(ctx context.Context, opts InstallOptions, name string, st *Status) {
	if stdout, _, err := s.querySystemctl(ctx, opts.System, "is-enabled", name); err == nil {
		st.Autostart = strings.TrimSpace(string(stdout)) == "enabled"
	}
	if stdout, _, err := s.querySystemctl(ctx, opts.System, "is-active", name); err == nil {
		st.Running = strings.TrimSpace(string(stdout)) == "active"
	}
	if stdout, _, err := s.querySystemctl(ctx, opts.System, "show", "-p", "ActiveEnterTimestamp", "--value", name); err == nil {
		st.LastStart = parseSystemdTimestamp(strings.TrimSpace(string(stdout)))
	}
	if !opts.System {
		if lingerOn, _ := s.checkLinger(ctx); lingerOn {
			st.Linger = true
		}
	}
}

// logsHint renders the journalctl command for the scope the unit was installed
// in; a system unit's journal needs sudo.
func logsHint(systemWide bool, name string) string {
	if systemWide {
		return "sudo journalctl -u " + name
	}
	return "journalctl --user -u " + name
}

func (s *systemdInstaller) checkLinger(ctx context.Context) (bool, error) {
	stdout, _, err := s.deps.Cmd.Run(ctx, "loginctl", "show-user", "--property=Linger", s.deps.User)
	if err != nil {
		return false, err
	}
	return strings.Contains(string(stdout), "Linger=yes"), nil
}

func envPath() string {
	return envPathOrDefault(defaultPATH)
}

// parseSystemdTimestamp parses `systemctl show --value` output. Empty or zero
// values return the zero time.
func parseSystemdTimestamp(s string) time.Time {
	if s == "" || s == "n/a" || strings.HasPrefix(s, "0") {
		return time.Time{}
	}
	// "Mon 2024-09-30 12:34:56 UTC"
	layouts := []string{
		"Mon 2006-01-02 15:04:05 MST",
		"2006-01-02 15:04:05 MST",
	}
	for _, l := range layouts {
		if t, err := time.Parse(l, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

func wslTaskSchedulerPostscript() string {
	distro := os.Getenv("WSL_DISTRO_NAME")
	if distro == "" {
		distro = "<distro>"
	}
	return strings.TrimSpace(`
─────────────────────────────────────────────────────────────────────────
WSL detected. The Linux-side systemd user unit is installed, but Windows
also needs a hook so the WSL distro boots on login. Run this in PowerShell:

  $Action  = New-ScheduledTaskAction -Execute 'wsl.exe' -Argument '~ -d `+distro+` -- true'
  $Trigger = New-ScheduledTaskTrigger -AtLogOn
  Register-ScheduledTask -TaskName 'RunWispBoot' -Action $Action -Trigger $Trigger

─────────────────────────────────────────────────────────────────────────
`) + "\n"
}
