// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/autostart"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/datadir"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
	"github.com/spf13/cobra"
)

// installRequest is passed by value rather than read off a global, because
// takeover and the first-run cutover build one too.
type installRequest struct {
	Yes    bool
	Print  bool
	DryRun bool
	Force  bool
	Local  bool
	// Binary overrides the auto-detected path, for Ansible or Nix, where the running
	// binary is not the one that ends up on disk.
	Binary string
	// Station installs the unit as `runwisp station --no-tui`. Token and URL fall
	// back to their RUNWISP_STATION_* env vars.
	Station    bool
	StationTok string
	StationURL string
}

var serviceInstallOpts installRequest

var serviceInstallCmd = &cobra.Command{
	Use:   "install",
	Short: "Wire up systemd so the daemon starts on boot",
	Long: `Wire RunWisp into the host init system.

By default this installs the system-wide service: /etc/systemd/system/
runwisp.service, running as root, one per host. That needs root: run as anyone
else, it re-runs itself with sudo. It wires up the unit and nothing else — if cron is still running
jobs on this box, the install says so and points you at ` + "`runwisp takeover`" + `,
which is the command that retires it.

Pass --local for a per-user unit instead — ~/.config/systemd/user/
runwisp-<fingerprint>.service on Linux (with linger enabled so it survives
logout), ~/Library/LaunchAgents/com.runwisp.daemon.<fingerprint>.plist on
macOS. Several of those can coexist on one host; the system service cannot.

macOS has no system-wide install yet, so --local is required there.

Re-running is idempotent: a matching unit is a no-op, a drifted unit
prompts before overwrite, a hand-edited unit refuses without --force.

Pass --station to run the service as ` + "`runwisp station --no-tui`" + ` instead of
` + "`runwisp daemon`" + `, connected to a Station control plane. It needs --token and
--url (or RUNWISP_STATION_TOKEN and RUNWISP_STATION_URL in the shell); both are
saved to a 0600 drop-in beside the unit, never into the unit itself. systemd
only.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runServiceInstall(cmd, flags)
	},
}

func init() {
	serviceInstallCmd.Flags().BoolVarP(&serviceInstallOpts.Yes, "yes", "y", false, "skip confirmation prompts")
	serviceInstallCmd.Flags().BoolVar(&serviceInstallOpts.Print, "print", false, "print the rendered unit to stdout and exit")
	serviceInstallCmd.Flags().BoolVar(&serviceInstallOpts.DryRun, "dry-run", false, "print the plan and exit without writing")
	serviceInstallCmd.Flags().BoolVar(&serviceInstallOpts.Force, "force", false, "overwrite a hand-edited unit")
	serviceInstallCmd.Flags().BoolVar(&serviceInstallOpts.Local, "local", false, localFlagUsage)
	serviceInstallCmd.Flags().StringVar(&serviceInstallOpts.Binary, "binary", "", "override the binary path baked into the unit (default: auto-detect)")
	serviceInstallCmd.Flags().BoolVar(&serviceInstallOpts.Station, "station", false, "install station mode (runwisp station --no-tui); needs --token and --url or their RUNWISP_STATION_* env vars")
	serviceInstallCmd.Flags().StringVar(&serviceInstallOpts.StationTok, "token", "", "with --station: the station token (env: RUNWISP_STATION_TOKEN); stored in a 0600 drop-in, never in the unit")
	serviceInstallCmd.Flags().StringVar(&serviceInstallOpts.StationURL, "url", "", "with --station: the station URL (env: RUNWISP_STATION_URL)")
}

func runServiceInstall(cmd *cobra.Command, f Flags) error {
	// The system service needs root, so re-run through sudo. --print and --dry-run
	// only read, so they run as the caller.
	if !serviceInstallOpts.Local && !serviceInstallOpts.Print && !serviceInstallOpts.DryRun {
		if err := elevateOnLinux(cmd.ErrOrStderr(), "Installing the system service needs root."); err != nil {
			return err
		}
	}
	_, err := installService(cmd, f, serviceInstallOpts)
	return err
}

// installService is shared by `service install` and the first run. installed is
// true only when a unit was actually written and started. It never retires cron;
// that is decided in internal/cutover.
func installService(cmd *cobra.Command, f Flags, req installRequest) (installed bool, err error) {
	deps, err := autostart.DefaultDeps(cmd.OutOrStdout(), os.Stdin, req.Yes)
	if err != nil {
		return false, err
	}

	systemWide, err := resolveInstallScope(req.Local, deps.Euid, req.Print || req.DryRun)
	if err != nil {
		return false, err
	}

	opts, err := resolveServiceOptions(cmd, deps, f, systemWide, req.Binary)
	if err != nil {
		return false, err
	}
	opts.Force = req.Force
	opts.Station = req.Station
	env, err := serviceEnv(req)
	if err != nil {
		return false, err
	}

	// A system unit runs whatever the config says as root, so the config must be
	// root-owned. Checked here, not in the path resolution shared with takeover,
	// which reports it as a plan blocker instead.
	if _, err := assertTrustedIfSystem(opts.Config, systemWide); err != nil {
		return false, err
	}

	installer, err := autostart.New(deps)
	if err != nil {
		return false, err
	}
	if req.Print || req.DryRun {
		return false, inspectServiceInstall(cmd, installer, opts, req, f)
	}
	opts.Password = servicePassword(installer)
	opts.Env = env

	settingsStale, err := preflightDaemon(context.Background(), installer, opts, f)
	if err != nil {
		return false, err
	}

	if err := installer.Install(context.Background(), opts, cmd.OutOrStdout()); err != nil {
		if errors.Is(err, autostart.ErrAborted) {
			fmt.Fprintln(cmd.OutOrStdout(), "Aborted.")
			return false, nil
		}
		if errors.Is(err, autostart.ErrConfigMissing) {
			return false, &userFacingError{
				title:   "runwisp.toml is missing",
				details: "Run 'runwisp' interactively in this directory once to scaffold a starter config, then re-run 'runwisp service install'.",
			}
		}
		return false, err
	}
	if settingsStale {
		fmt.Fprintln(cmd.OutOrStdout(), staleSettingsNote)
	}
	ensureServiceEnv(cmd, installer, opts, env)
	printCronStillOwnsNote(cmd, f, deps, installer, opts)
	printSystemdStillEnabledNote(cmd.OutOrStdout(), deps.Cmd, opts.Config)
	return true, nil
}

// manualPasswordHint is for when RunWisp can't save the password itself (no
// drop-in mechanism on this OS, or a failed write).
const manualPasswordHint = "Set a stable Web UI password with RUNWISP_PASSWORD; without it the daemon\n" +
	"generates a new one every boot. See https://docs.runwisp.com/operations/auth/#the-password"

// capturedServiceEnv collects the install shell's RUNWISP_* vars, which a systemd
// unit or launchd plist never inherits. RUNWISP_SERVICE_MANAGED is excluded: the
// unit sets it itself, it is never operator input.
func capturedServiceEnv() map[string]string {
	const prefix = "RUNWISP_"
	vars := map[string]string{}
	for _, kv := range os.Environ() {
		key, value, ok := strings.Cut(kv, "=")
		if !ok || !strings.HasPrefix(key, prefix) || key == autostart.ServiceManagedEnv {
			continue
		}
		vars[key] = value
	}
	return vars
}

// serviceEnv is capturedServiceEnv plus, for --station, the token and URL. A
// station service could never connect without both, so their absence is an error
// before anything is written.
func serviceEnv(req installRequest) (map[string]string, error) {
	env := capturedServiceEnv()
	if !req.Station {
		return env, nil
	}
	for _, kv := range []struct{ name, flag, value string }{
		{"RUNWISP_STATION_TOKEN", "--token", req.StationTok},
		{"RUNWISP_STATION_URL", "--url", req.StationURL},
	} {
		if v := strings.TrimSpace(kv.value); v != "" {
			env[kv.name] = v
		}
		if env[kv.name] == "" {
			return nil, &userFacingError{
				title:   "--station needs a station " + strings.ToLower(strings.TrimPrefix(kv.flag, "--")),
				details: "Pass " + kv.flag + " or export " + kv.name + " before running 'runwisp service install --station'.",
			}
		}
	}
	return env, nil
}

// ensureServiceEnv refreshes the RUNWISP_* environment into a 0600 drop-in on
// every install, so changing RUNWISP_AUTH and reinstalling takes effect. It is
// best-effort: a failure leaves a working install. The daemon is restarted once,
// only if the drop-in changed.
func ensureServiceEnv(cmd *cobra.Command, installer autostart.Installer, opts autostart.InstallOptions, env map[string]string) {
	out := cmd.OutOrStdout()
	restartNeeded := false

	envPath, change, err := installer.WriteEnvDropIn(context.Background(), opts, autostart.EnvDropInName, env)
	switch {
	case err != nil:
		fmt.Fprintf(out, "\nNote: could not carry your RUNWISP_* environment into the service (%v).\n", err)
	case change == autostart.DropInWritten:
		fmt.Fprintf(out, "\nSaved your RUNWISP_* environment to %s (0600).\n", envPath)
		restartNeeded = true
	case change == autostart.DropInRemoved:
		printEnvDropInRemovedWarning(out, envPath)
		restartNeeded = true
	}

	if !installer.SupportsPasswordDropIn() && servicePasswordNeeded() {
		fmt.Fprintf(out, "\n%s\n", manualPasswordHint)
	}

	if restartNeeded {
		if err := installer.Restart(context.Background(), opts); err != nil {
			fmt.Fprintf(out, "\nWrote service environment changes, but restarting to apply them failed (%v).\n"+
				"Run 'runwisp restart' and it takes effect.\n", err)
		}
	}
}

// printEnvDropInRemovedWarning fires when this shell had no RUNWISP_* vars, so a
// previous install's captured environment was just deleted. That can turn auth
// back on and mint a new password, hence a banner and not a plain note.
func printEnvDropInRemovedWarning(out io.Writer, path string) {
	printBanner(out, fmt.Sprintf(`  WARNING: no RUNWISP_* variables were found in this shell, so the
  environment a previous install saved to %s
  was just removed. Any setting it carried (RUNWISP_AUTH, RUNWISP_TLS,
  RUNWISP_STATION_TOKEN, ...) has reverted to its default — including auth,
  which may come back on with a freshly generated password.
  If you rely on one of these, re-export it and re-run this command.
`, path))
}

// servicePasswordNeeded: auth is on and the operator supplied no
// RUNWISP_PASSWORD, which would reach the service in the env drop-in instead.
func servicePasswordNeeded() bool {
	noAuth, err := resolveAuthMode()
	return err == nil && !noAuth && os.Getenv("RUNWISP_PASSWORD") == ""
}

// servicePassword is saved before the unit first starts. "" when none is needed
// or this init system has nowhere to save it.
func servicePassword(installer autostart.Installer) string {
	if installer == nil || !installer.SupportsPasswordDropIn() || !servicePasswordNeeded() {
		return ""
	}
	pw, err := datadir.GeneratePassword()
	if err != nil {
		return "" // the daemon then makes one up each start, and says so
	}
	return pw
}

// printCronStillOwnsNote warns that a box with cron still firing jobs RunWisp
// also reads runs them twice. It asks the take-over plan itself, so it never
// points at a `takeover` that would then refuse.
func printCronStillOwnsNote(cmd *cobra.Command, f Flags, deps autostart.Deps, installer autostart.Installer, opts autostart.InstallOptions) {
	plan, err := newCutover(f, deps, installer, opts).Compute(context.Background())
	if err != nil || plan.Blocked() || plan.NothingToDo() || !plan.MasksCron || !plan.Evidence.CronActive {
		return
	}
	fmt.Fprintf(cmd.OutOrStdout(),
		"\nNote: %s is still running, and owns %d cron job(s) on this box.\n"+
			"      Run 'runwisp takeover' to hand them to RunWisp.\n",
		plan.Evidence.CronUnit, plan.Evidence.Scan.Jobs)
}

// printSystemdStillEnabledNote is the reminder that `import systemd` copies a
// unit without disabling it, so a timer left enabled fires the job twice.
func printSystemdStillEnabledNote(out io.Writer, run autostart.Runner, configPath string) {
	if runtime.GOOS != "linux" {
		return
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		return
	}
	units := stillEnabledUnits(context.Background(), run, cfg.Tasks)
	if len(units) == 0 {
		return
	}
	fmt.Fprintf(out, "\nNote: %s %s still enabled in systemd, under the name of a task RunWisp runs.\n"+
		"      If you imported them, disable them or each job runs twice:\n"+
		"        sudo systemctl disable --now %s\n",
		strings.Join(units, ", "), textutil.Pluralize(len(units), "is", "are"), strings.Join(units, " "))
}

// stillEnabledUnits returns the systemd units enabled under a task's name:
// NAME.timer for a task, NAME.service for a service. A crontab-read task came
// from cron, not systemd, so it is left out.
//
// ponytail: matches by name and checks the system manager only, so a task
// renamed on import (backup-2) or a user unit goes unnoticed. Record each
// staged task's unit if that turns out to matter.
func stillEnabledUnits(ctx context.Context, run autostart.Runner, tasks []model.Task) []string {
	var units []string
	for _, t := range tasks {
		if t.Source == model.SourceCron {
			continue
		}
		unit := t.Name + ".timer"
		if t.Kind.IsService() {
			unit = t.Name + ".service"
		}
		stdout, _, _ := run.Run(ctx, "systemctl", "is-enabled", unit)
		if strings.TrimSpace(string(stdout)) == "enabled" {
			units = append(units, unit)
		}
	}
	return units
}

// inspectServiceInstall serves --print and --dry-run without touching disk.
// --dry-run also runs the port preflight, so it can't report a clean plan for an
// install that would stop there. --print stays byte-clean for piping.
func inspectServiceInstall(cmd *cobra.Command, installer autostart.Installer, opts autostart.InstallOptions, req installRequest, f Flags) error {
	if req.Print {
		body, err := installer.Render(opts)
		if err != nil {
			return err
		}
		_, err = cmd.OutOrStdout().Write(body)
		return err
	}
	env, err := serviceEnv(req)
	if err != nil {
		return err
	}
	plan, err := installer.ComputePlan(context.Background(), opts)
	if err != nil {
		return err
	}
	printDryRun(cmd.OutOrStdout(), plan)
	if noAuth, _ := resolveAuthMode(); !noAuth {
		if installer.SupportsPasswordDropIn() {
			action := "Generate a stable Web UI password"
			if os.Getenv("RUNWISP_PASSWORD") != "" {
				action = "Persist your RUNWISP_PASSWORD"
			}
			fmt.Fprintf(cmd.OutOrStdout(),
				"  - %s into a 0600 drop-in beside the unit (skipped if one exists)\n", action)
		} else {
			fmt.Fprintf(cmd.OutOrStdout(), "\n%s\n", manualPasswordHint)
		}
	}
	if installer.SupportsPasswordDropIn() && len(env) > 0 {
		fmt.Fprintln(cmd.OutOrStdout(),
			"  - Save your RUNWISP_* environment into a 0600 drop-in beside the unit (refreshed every install)")
	}

	settingsStale, err := preflightDaemon(context.Background(), installer, opts, f)
	if err != nil {
		return err
	}
	if settingsStale {
		fmt.Fprintln(cmd.OutOrStdout(), staleSettingsNote)
	}
	return nil
}

// resolveServiceOptions turns --config, --data and os.Executable() into absolute
// install options, prompting when a path is ambiguous. It leaves the system-scope
// trust check to the caller: `service install` errors on it, takeover reports a
// plan blocker.
func resolveServiceOptions(cmd *cobra.Command, deps autostart.Deps, f Flags, systemWide bool, binaryOverride string) (autostart.InstallOptions, error) {
	opts, _, err := resolveServiceOptionsTolerant(cmd, deps, f, systemWide, binaryOverride, false)
	return opts, err
}

func unitOptions(f Flags, binary string, systemWide bool) autostart.InstallOptions {
	return autostart.InstallOptions{
		Binary:      binary,
		Config:      f.CfgFile,
		DataDir:     f.DataDir,
		Host:        f.Host,
		Port:        f.Port,
		System:      systemWide,
		StopTimeout: stopWaitTimeout(f.CfgFile),
		Ready: func(ctx context.Context, mainPID int) bool {
			return serviceAnswers(ctx, f, mainPID)
		},
	}
}

// serviceAnswers reports whether the daemon on f's data dir is mainPID and its
// API is up; the pid tells it from another daemon on the same dir. --socket is
// tried too, as the service can inherit RUNWISP_SOCKET.
func serviceAnswers(ctx context.Context, f Flags, mainPID int) bool {
	if pid, err := datadir.ReadPidFile(f.DataDir); err != nil || pid != mainPID {
		return false
	}
	return slices.ContainsFunc([]string{datadir.SocketPath(f.DataDir), daemonSocketPath(f)}, func(path string) bool {
		return apiclient.NewUnix(path).HealthCheck(ctx) == nil
	})
}

// resolveServiceOptionsTolerant returns a refused binary path as binaryErr, next
// to options built around it, so `takeover --dry-run` can still show the rest of
// its plan.
func resolveServiceOptionsTolerant(cmd *cobra.Command, deps autostart.Deps, f Flags, systemWide bool, binaryOverride string, tolerate bool) (opts autostart.InstallOptions, binaryErr, err error) {
	binary, err := resolveUnitBinary(cmd.ErrOrStderr(), deps, binaryOverride)
	if err != nil {
		if !tolerate || binary == "" {
			return autostart.InstallOptions{}, nil, err
		}
		binaryErr = err
	}

	dataDir, err := resolveServiceDataDir(cmd, deps, f, systemWide)
	if err != nil {
		return autostart.InstallOptions{}, nil, err
	}

	configPath, err := resolveServiceConfigPath(cmd, deps, f, systemWide)
	if err != nil {
		return autostart.InstallOptions{}, nil, err
	}

	f.CfgFile, f.DataDir = configPath, dataDir
	opts = unitOptions(f, binary, systemWide)
	// An explicit --binary is the operator's call and may exist only on the deploy
	// target.
	if systemWide && binaryOverride == "" {
		useRootOwnedBinary(&opts)
	}
	return opts, binaryErr, nil
}

// systemBinaryPath is where a system install keeps its root-owned copy of the
// binary. Not every sudo looks there (see sudoFinds), so hints name it in full
// where it matters.
const systemBinaryPath = "/usr/local/bin/runwisp"

// useRootOwnedBinary points a system unit at a root-owned copy when the binary
// isn't root's: otherwise its owner would get root at the next restart. One in a
// home directory is copied regardless, as SELinux lets no service run it.
func useRootOwnedBinary(opts *autostart.InstallOptions) {
	if !inHomeDir(opts.Binary) && config.AssertFileTrusted(opts.Binary, "the runwisp binary") == nil {
		return
	}
	opts.CopyBinaryFrom, opts.Binary = opts.Binary, systemBinaryPath
}

func inHomeDir(path string) bool {
	return strings.HasPrefix(path, "/root/") || strings.HasPrefix(path, "/home/")
}

// resolveUnitBinary resolves the durable binary path to bake into the unit. A
// refused path (under /tmp, not executable) returns the error together with the
// rejected candidate. Non-fatal warnings go to stderr.
func resolveUnitBinary(stderr io.Writer, deps autostart.Deps, override string) (string, error) {
	opts := autostart.ResolveBinaryOptions{HomeDir: deps.Home}
	exe := override
	if exe == "" {
		var err error
		exe, err = os.Executable()
		if err != nil {
			return "", fmt.Errorf("locate runwisp binary: %w", err)
		}
		// An auto-detected binary exists here, so require a regular executable and never
		// bake an unresolvable path into a root ExecStart. An override skips these checks,
		// as it often exists only on the deploy target; the template's control-char
		// rejection still blocks injection.
		opts.EvalSymlinks = filepath.EvalSymlinks
		opts.Stat = os.Stat
	}
	opts.ExecutablePath = exe
	binary, warning, err := autostart.ResolveBinary(opts)
	if err != nil {
		return exe, &userFacingError{
			title:   "binary path is not durable",
			details: err.Error(),
		}
	}
	if warning != "" {
		fmt.Fprintf(stderr, "Warning: %s\n", warning)
	}
	return binary, nil
}

// resolveServiceDataDir uses the canonical /var/lib/runwisp for a system install
// without --data. The interactive resolution is for --local and would offer
// ~/.local/share/runwisp.
func resolveServiceDataDir(cmd *cobra.Command, deps autostart.Deps, f Flags, systemWide bool) (string, error) {
	dataDirFlag := cmd.Flag("data")
	dataDirExplicit := dataDirFlag != nil && dataDirFlag.Changed
	if systemWide && !dataDirExplicit {
		return f.DataDir, nil
	}

	bareDBExists := false
	if _, err := os.Stat(datadir.DBPath(".runwisp")); err == nil {
		bareDBExists = true
	}
	dataRes, err := autostart.ResolveDataDir(autostart.ResolveDataDirOptions{
		Explicit:         f.DataDir,
		ExplicitSet:      dataDirExplicit,
		HomeDir:          deps.Home,
		XDGDataHome:      deps.XDGDataHome,
		BareDefaultHasDB: bareDBExists,
	})
	if err != nil {
		return "", err
	}
	return resolveDataDirInteractive(cmd, deps, dataRes)
}

// resolveServiceConfigPath mirrors resolveServiceDataDir: a system install without
// --config uses /etc/runwisp/runwisp.toml, not the interactive resolution.
func resolveServiceConfigPath(cmd *cobra.Command, deps autostart.Deps, f Flags, systemWide bool) (string, error) {
	cfgFlag := cmd.Flag("config")
	cfgExplicit := cfgFlag != nil && cfgFlag.Changed
	if systemWide && !cfgExplicit {
		return f.CfgFile, nil
	}

	xdgCfg := autostart.XDGConfigPath(deps.Home, deps.XDGConfHome)
	xdgExists := xdgCfg != "" && fileExists(xdgCfg)
	bareCfgExists := fileExists("runwisp.toml")
	return autostart.ResolveConfigPath(autostart.ResolveConfigOptions{
		Explicit:    f.CfgFile,
		ExplicitSet: cfgExplicit,
		HomeDir:     deps.Home,
		XDGConfHome: deps.XDGConfHome,
		XDGExists:   xdgExists,
		BareExists:  bareCfgExists,
	})
}

// assertTrustedIfSystem requires a trusted owner for a system unit's config: it
// runs as root, so someone else's runwisp.toml would get root's shell. A missing
// file is left to Install, which refuses it unless the unit runs station mode.
func assertTrustedIfSystem(path string, systemWide bool) (string, error) {
	if !systemWide {
		return path, nil
	}
	if _, err := os.Stat(path); err != nil {
		return path, nil
	}
	if err := config.AssertFileTrusted(path, "the config file"); err != nil {
		return "", &userFacingError{
			title:   "config file is not trusted for a system-wide install",
			details: err.Error(),
		}
	}
	return path, nil
}

func resolveDataDirInteractive(cmd *cobra.Command, deps autostart.Deps, res autostart.ResolveDataDirResult) (string, error) {
	switch res.Action {
	case autostart.ResolveActionAccept:
		return res.Path, nil
	case autostart.ResolveActionNotice:
		fmt.Fprintln(cmd.ErrOrStderr(), res.Detail)
		return res.Path, nil
	case autostart.ResolveActionWarn:
		fmt.Fprintf(cmd.ErrOrStderr(), "Warning: %s\n", res.Detail)
		return res.Path, nil
	case autostart.ResolveActionReject:
		return "", &userFacingError{title: res.Detail}
	case autostart.ResolveActionPrompt:
		ok, err := deps.Prompter.Confirm(res.Detail, true)
		if err != nil {
			return "", err
		}
		if ok {
			return res.Path, nil
		}
		// Declined the suggested location, so offer the current directory before giving
		// up.
		return resolveDataDirCurrentDir(deps)
	}
	return res.Path, nil
}

var dataDirDeclinedError = &userFacingError{
	title: "data dir choice declined",
	details: "Choose where the daemon should store its data:\n" +
		"  - Use the current directory:  runwisp service install --data .\n" +
		"  - Or pin an absolute path:    runwisp service install --data /abs/path",
}

// resolveDataDirCurrentDir offers the current directory as the data dir. It goes
// through ResolveDataDir so the same durability guards apply (a cwd under /tmp is
// refused).
func resolveDataDirCurrentDir(deps autostart.Deps) (string, error) {
	cwdRes, err := autostart.ResolveDataDir(autostart.ResolveDataDirOptions{
		Explicit:    ".",
		ExplicitSet: true,
		HomeDir:     deps.Home,
		XDGDataHome: deps.XDGDataHome,
	})
	if err != nil || cwdRes.Action == autostart.ResolveActionReject {
		return "", dataDirDeclinedError
	}
	ok, err := deps.Prompter.Confirm(fmt.Sprintf("Use the current directory (%s) instead?", cwdRes.Path), true)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", dataDirDeclinedError
	}
	return cwdRes.Path, nil
}

func fileExists(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return !info.IsDir()
}

// preflightDaemon refuses to install while something else holds the unit's port,
// as both would fight for the port and the SQLite file. This install's own
// service, recognised by its data dir, is not a conflict. settingsStale says that
// service is running on settings, or a binary, about to change.
func preflightDaemon(ctx context.Context, installer autostart.Installer, opts autostart.InstallOptions, f Flags) (settingsStale bool, err error) {
	bindErr := probePortAvailable(f.Host, opts.Port)
	if bindErr == nil {
		return false, nil
	}

	// A daemon bound beyond loopback withholds its paths (403) and comes back nil,
	// like any other unidentifiable holder.
	info := probeRunwispInstance(f.Host, opts.Port)
	if info == nil || !samePath(info.DataDir, opts.DataDir) {
		return false, portConflictMessage(f.Host, opts.Port, bindErr, info)
	}

	// Only the init system knows whether this daemon is the service or one started
	// by hand. A failed probe counts as "not the service", since guessing the other
	// way lets the install into a port fight.
	st, statusErr := installer.Status(ctx, opts)
	if statusErr != nil || !st.Installed || !st.Running {
		return false, handStartedDaemonError(info, f.Host, opts.Port)
	}
	return st.UnitConfigHash != st.ExpectedConfigHash || st.ExpectedBinarySHA != autostart.BinarySHA(opts), nil
}

// samePath compares lexically, without resolving symlinks. An empty path is
// unknown and matches nothing.
func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return absA == absB
}

// staleSettingsNote is for a service that was already running: the unit on disk
// is current, the process is not.
const staleSettingsNote = "Note: the running daemon keeps the binary and settings it started with — " +
	"'runwisp restart' to pick up the new unit."

// handStartedDaemonError covers the operator's own hand-started daemon holding
// the service's data dir. A different port would leave two daemons on one
// database, so the advice is to stop it.
func handStartedDaemonError(info *model.InstanceInfo, host string, port int) error {
	return &userFacingError{
		title: fmt.Sprintf("a RunWisp daemon started by hand (pid %d) is holding %s:%d", info.Pid, bindHost(host), port),
		details: fmt.Sprintf(
			"It owns the data dir this service would own (%s), so the unit could not start while it runs.\n\n"+
				"  1. Stop it:  runwisp stop --data %s\n"+
				"  2. Re-run this command — the service starts the daemon back up\n\n"+
				"Nothing has been written, and cron has not been touched.",
			info.DataDir, info.DataDir),
	}
}

func printDryRun(w io.Writer, plan autostart.Plan) {
	fmt.Fprintf(w, "Plan: %s\n", plan.Kind)
	fmt.Fprintf(w, "Reason: %s\n", plan.Reason)
	fmt.Fprintln(w)
	for i, step := range plan.Steps {
		fmt.Fprintf(w, "  %d. %s\n", i+1, step.Description)
	}
	if plan.Diff != "" {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Diff:")
		fmt.Fprintln(w, plan.Diff)
	}
}
