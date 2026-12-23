// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package cutover

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/autostart"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/configedit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
)

// Compute answers what a cutover would do to this box and what stops it, without
// touching anything. It only errors when a probe failed; every operator-facing
// "no" is a Blocker, and all of them are collected.
func (c *Cutover) Compute(ctx context.Context) (Plan, error) {
	// Without systemd as PID 1 the install would only fail at daemon-reload,
	// after writing files. Checked before root, because root can't fix it.
	if c.deps.GOOS == "linux" && !c.deps.SystemdBooted() {
		return Plan{Opts: c.deps.Opts, Blockers: []Blocker{noSystemdBlocker()}}, nil
	}
	// Without root we would see another config and miss /etc/cron.d, so any
	// other finding would be wrong.
	if c.deps.GOOS == "linux" && c.deps.Euid != 0 {
		return Plan{Opts: c.deps.Opts, Blockers: []Blocker{c.needsRootBlocker()}}, nil
	}

	ev, err := c.gatherEvidence(ctx)
	if err != nil {
		return Plan{}, err
	}

	p := Plan{
		Evidence:      ev,
		Opts:          c.deps.Opts,
		ReloadCommand: c.deps.ReloadCommand,
		MasksCron:     ev.CronUnit != "",
		Blockers:      c.blockers(ev),
	}
	// Skipped on a blocked plan: it costs systemctl calls nobody needs.
	if !p.Blocked() {
		steps, err := c.installStep(ctx, p)
		if err != nil {
			return Plan{}, err
		}
		p.Steps = steps
	} else {
		p.Steps = c.configSteps(ev)
	}
	return p, nil
}

// gatherEvidence looks at the machine. Nothing here decides anything.
func (c *Cutover) gatherEvidence(ctx context.Context) (Evidence, error) {
	ev := Evidence{Patterns: config.DefaultCronPatterns(c.deps.Euid, c.deps.Username)}

	cfgPath := c.deps.Opts.Config
	ev.Scan = c.deps.Scan(ev.Patterns, cfgPath)
	ev.Sources = DescribeSources(ev.Scan.Files)
	// The globs the scan resolved mean something on this box.
	if len(ev.Scan.Globs) > 0 {
		ev.Patterns = ev.Scan.Globs
	}

	c.readConfig(&ev, cfgPath)

	if err := c.probeUnits(ctx, &ev); err != nil {
		return Evidence{}, err
	}
	ev.DaemonRunning = c.deps.DaemonRunning()
	ev.DaemonStale = ev.DaemonRunning && c.deps.DaemonStale != nil && c.deps.DaemonStale(ctx)
	ev.CrontabBinary = c.deps.HasCrontab()
	return ev, nil
}

// readConfig fills in the config half of the evidence. A config that doesn't
// load is recorded (ConfigExists true, Cfg nil), not returned as an error: it is
// a blocker. Load must come before any decision to wire include_cron, so we
// never edit a file that is already broken.
func (c *Cutover) readConfig(ev *Evidence, path string) {
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return
	case err != nil:
		// Present but unreadable is evidence for a blocker, not a crash.
		ev.ConfigExists = true
		ev.loadErr = err
		return
	}
	ev.ConfigExists = true

	// A dry run of the edit tells whether the operator owns the key.
	_, adds, err := configedit.EnsureCronInclude(raw, ev.Patterns)
	ev.CronIncludeDeclared = errors.Is(err, configedit.ErrCronIncludeAlreadySet)
	ev.CronIncludeAdds = adds

	cfg, err := config.Load(path)
	if err != nil {
		ev.loadErr = err
		return
	}
	ev.Cfg = cfg
	// Ask the loader whether this config reads crontabs.
	ev.ReadFiles = cfg.CronFiles()
	for _, f := range ev.Scan.Files {
		if !slices.Contains(ev.ReadFiles, f) {
			ev.Uncovered = append(ev.Uncovered, f)
		}
	}
}

// probeUnits asks the init system about cron and RunWisp's own service. Skipped
// on a host that can't do a take-over.
func (c *Cutover) probeUnits(ctx context.Context, ev *Evidence) error {
	if c.deps.GOOS != "linux" {
		return nil
	}
	unit, active, err := c.deps.Installer.CronStatus(ctx)
	if err != nil {
		return fmt.Errorf("probe the system cron unit: %w", err)
	}
	ev.CronUnit, ev.CronActive = unit, active
	ev.StrayCron = !active && c.deps.StrayCron()

	st, err := c.deps.Installer.Status(ctx, c.deps.Opts)
	if err != nil {
		return fmt.Errorf("probe the runwisp service: %w", err)
	}
	// The file alone isn't enough: an install that failed at daemon-reload
	// leaves a unit systemd never loaded.
	ev.UnitEnabled, ev.ServiceRunning = st.Installed && st.Autostart, st.Running
	ev.CronMasked = st.CronMasked
	return nil
}

// blockers lists every reason not to proceed: the machine first, then the
// config, then its contents.
func (c *Cutover) blockers(ev Evidence) []Blocker {
	var out []Blocker

	if c.deps.GOOS != "linux" {
		// Nothing below matters where cron can't be masked.
		return []Blocker{unsupportedOSBlocker(c.deps.GOOS)}
	}

	if c.deps.BinaryProblem != nil {
		out = append(out, Blocker{
			Kind:    BlockerBinaryNotDurable,
			Title:   "binary path is not durable",
			Details: c.deps.BinaryProblem.Error(),
		})
	}
	if ev.Scan.Jobs == 0 && len(ev.ReadFiles) == 0 {
		out = append(out, noCronJobsBlocker(ev))
	}
	if ev.StrayCron {
		out = append(out, strayCronBlocker())
	}
	out = append(out, c.configBlockers(ev)...)
	out = append(out, c.cronSourceBlockers(ev)...)
	return out
}

// needsRootBlocker: only root can read every crontab, run other accounts' jobs
// and mask cron.
func (c *Cutover) needsRootBlocker() Blocker {
	cmd := c.deps.RootCommand
	if cmd == "" {
		cmd = "sudo runwisp takeover"
	}
	return Blocker{
		Kind:  BlockerNeedsRoot,
		Title: "taking over cron needs root",
		Details: "Only root can read every crontab on this box, run each job as its owner, " +
			"and retire cron.\n\n  " + cmd,
	}
}

func unsupportedOSBlocker(goos string) Blocker {
	details := fmt.Sprintf(
		"RunWisp retires cron by stopping and masking its systemd unit, and this host runs %s.\n", goos)
	if goos == "darwin" {
		details += "macOS's cron lives under SIP-protected /System/Library/LaunchDaemons, so nothing " +
			"running as you can mask it — and RunWisp has no system-wide install there to mask it from.\n"
	}
	return Blocker{
		Kind:  BlockerNotLinux,
		Title: "taking over cron needs Linux with systemd",
		Details: details + "\nConvert the jobs and retire the crontab by hand instead:\n" +
			"  1. runwisp import cron --write   (the jobs become RunWisp tasks)\n" +
			"  2. crontab -r                    (once you've seen them run under RunWisp)\n\n" +
			"Docs: https://docs.runwisp.com/coming-from/cron/#convert-by-hand",
	}
}

func noSystemdBlocker() Blocker {
	return Blocker{
		Kind:  BlockerNoSystemd,
		Title: "taking over cron needs systemd, and it is not running here",
		Details: "RunWisp retires cron by masking its systemd unit, and systemd is not PID 1 on this " +
			"box (no /run/systemd/system), as in most containers. Nothing was written.\n\n" +
			"Set it up by hand instead:\n" +
			"  1. Read the crontabs with [daemon] include_cron, or convert them with\n" +
			"     runwisp import cron, in /etc/runwisp/runwisp.toml\n" +
			"  2. Stop cron: in a container, drop `cron -f` or `crond` from the CMD or entrypoint;\n" +
			"     with OpenRC, run rc-service crond stop and rc-update del crond\n" +
			"  3. Start runwisp daemon (the container's CMD)\n\n" +
			"Docs: https://docs.runwisp.com/coming-from/cron/#in-a-container",
	}
}

// strayCronBlocker: cron runs but no unit RunWisp can mask starts it.
func strayCronBlocker() Blocker {
	return Blocker{
		Kind:  BlockerStrayCron,
		Title: "cron is running, but not from a systemd unit RunWisp knows",
		Details: "RunWisp retires cron by masking its unit, and it can't do that here. If it went\n" +
			"ahead, cron and RunWisp would both run your jobs.\n\n" +
			"See what started it with `systemctl status $(pidof -s cron crond)`, stop it there\n" +
			"so it doesn't come back at boot, then run takeover again.",
	}
}

// noCronJobsBlocker: nothing to take over. A missing config is no blocker,
// RunWisp writes one itself.
func noCronJobsBlocker(ev Evidence) Blocker {
	if ev.CronUnit == "" && !ev.CrontabBinary {
		return Blocker{
			Kind:    BlockerNoCronJobs,
			Title:   "no cron on this machine, nothing to take over",
			Details: "To start fresh: `runwisp`, or `runwisp service install` to run it at boot.",
		}
	}
	where := "the usual cron paths"
	if len(ev.Patterns) > 0 {
		where = strings.Join(ev.Patterns, ", ")
	}
	return Blocker{
		Kind:  BlockerNoCronJobs,
		Title: "no cron jobs on this box",
		Details: fmt.Sprintf("RunWisp looked in %s and found nothing that defines a job.\n\n", where) +
			"There is nothing to take over, and masking cron would just remove a scheduler " +
			"with no work — including any job RunWisp cannot see.\n\n" +
			"If your jobs live somewhere else, point [daemon] include_cron at them and re-run:\n" +
			"https://docs.runwisp.com/configuration/daemon/#include_cron",
	}
}

// configBlockers covers a config that won't load or isn't safe to bake into a
// root-run unit.
func (c *Cutover) configBlockers(ev Evidence) []Blocker {
	if !ev.ConfigExists {
		return nil
	}
	path := c.deps.Opts.Config

	if ev.loadErr != nil {
		return []Blocker{{
			Kind:  BlockerConfigUnloadable,
			Title: fmt.Sprintf("%s does not load", path),
			Details: ev.loadErr.Error() +
				"\n\nNothing was written, and cron is untouched. RunWisp will not mask cron while it " +
				"cannot read its own config — that would leave this box with no scheduler at all.",
		}}
	}

	var out []Blocker
	// Checked here so a --dry-run reports it with everything else.
	if c.deps.Opts.System {
		if err := c.deps.Trusted(path); err != nil {
			out = append(out, Blocker{
				Kind:  BlockerConfigUntrusted,
				Title: fmt.Sprintf("%s is not trusted for a system-wide install", path),
				Details: err.Error() +
					"\n\nThe system service runs as root and would execute whatever this file says. " +
					"Lock it down first:\n" +
					fmt.Sprintf("  sudo chown root:root %s && sudo chmod go-w %s", path, path),
			})
		}
	}
	if ev.CronIncludeDeclared && len(ev.Uncovered) > 0 {
		out = append(out, includeCronMismatchBlocker(path, ev))
	}
	return out
}

// includeCronMismatchBlocker fires when the operator's own include_cron misses a
// crontab on this box. Deliberately not overridable: masking cron would silently
// stop that file's jobs.
func includeCronMismatchBlocker(path string, ev Evidence) Blocker {
	return Blocker{
		Kind: BlockerIncludeCronMissesCrontabs,
		Title: fmt.Sprintf("%s sets its own include_cron, and %s on this box %s not in it",
			path, textutil.Count(len(ev.Uncovered), "crontab", "crontabs"), textutil.Pluralize(len(ev.Uncovered), "is", "are")),
		Details: "Not read by this config:\n" +
			Indent(strings.Join(ev.Uncovered, "\n"), "  ") +
			"\nMasking cron would stop those jobs with nothing left scheduling them. RunWisp will " +
			"not edit an include_cron you wrote — add them to it and re-run:\n\n" +
			Indent(config.CronIncludeArray(ev.Patterns), "  "),
	}
}

// cronSourceBlockers reports the cron sources that won't load, whole files and
// single jobs, as one blocker with one override.
//
// They come from the machine scan, which works without a config, plus the skips
// only the operator's own include_cron reaches. Deduplicated by reason, since
// scan and config word the same finding identically.
func (c *Cutover) cronSourceBlockers(ev Evidence) []Blocker {
	var out []Blocker

	reasons := slices.Clone(ev.Scan.Blocked)
	reasons = append(reasons, ev.Scan.Skipped...)
	if ev.Cfg != nil {
		for _, f := range ev.Cfg.CronFindings {
			if f.Skipped && !slices.Contains(reasons, f.String()) {
				reasons = append(reasons, f.String())
			}
		}
	}
	if len(reasons) > 0 && !c.deps.AllowSkippedCronJobs {
		out = append(out, Blocker{
			Kind:  BlockerCronSourcesFailed,
			Title: fmt.Sprintf("%d cron source(s) failed to load", len(reasons)),
			Details: strings.Join(reasons, "\n") +
				"\n\nFix these first, or pass --allow-skipped-cron-jobs to take over cron anyway " +
				"(those jobs stay stopped).",
		})
	}

	return out
}

// configSteps is exactly one of write, wire or already-done. Execute picks its
// action from the step kind, never from a second look at the disk.
func (c *Cutover) configSteps(ev Evidence) []Step {
	sources := "your crontabs"
	if len(ev.Sources) > 0 {
		sources = strings.Join(ev.Sources, ", ")
	}

	switch {
	case !ev.ConfigExists:
		return []Step{{Kind: StepWriteConfig, Detail: fmt.Sprintf(
			"Write %s\n       reads %s\n"+
				"       live via [daemon] include_cron, so nothing is converted or rewritten and\n"+
				"       crontab -e keeps working. After an edit, run:\n"+
				"         %s",
			c.deps.Opts.Config, sources, c.deps.ReloadCommand)}}
	case len(ev.ReadFiles) > 0 && (len(ev.Uncovered) == 0 || ev.CronIncludeDeclared):
		return []Step{{Kind: StepWireIncludeCron, Satisfied: true, Detail: fmt.Sprintf(
			"%s already reads %s", c.deps.Opts.Config, sources)}}
	case len(ev.ReadFiles) > 0:
		return []Step{{Kind: StepWireIncludeCron, Detail: fmt.Sprintf(
			"Add %s to include_cron in %s\n       so it reads %s too",
			strings.Join(ev.CronIncludeAdds, ", "), c.deps.Opts.Config, strings.Join(ev.Uncovered, ", "))}}
	default:
		return []Step{{Kind: StepWireIncludeCron, Detail: fmt.Sprintf(
			"Add include_cron to %s\n       so it reads %s.\n"+
				"       Your comments, key order and formatting stay as they are",
			c.deps.Opts.Config, sources)}}
	}
}

// installStep carries autostart's own Plan. A matching unit only counts as done
// when cron is retired (masked, not just stopped) and the service runs: a cron
// that came back fires jobs twice, and a stopped service fires none.
func (c *Cutover) installStep(ctx context.Context, p Plan) ([]Step, error) {
	opts := p.Opts
	opts.TakeOverCron = p.MasksCron

	unitPlan, err := c.deps.Installer.ComputePlan(ctx, opts)
	if err != nil {
		return nil, err
	}

	detail := "Install RunWisp as a system service, so it starts on boot"
	if p.MasksCron {
		detail = fmt.Sprintf("Install RunWisp as a system service and retire %s", unitNames(p.Evidence.CronUnit))
	}
	// With cron masked, nothing runs the jobs until RunWisp is back.
	noop := unitPlan.Kind == autostart.PlanNoop && !p.Evidence.CronActive && p.Evidence.UnitEnabled
	satisfied := noop && (!p.MasksCron || p.Evidence.ServiceRunning && p.Evidence.CronMasked)
	switch {
	case !noop || satisfied:
	case !p.Evidence.CronMasked:
		detail = fmt.Sprintf("Mask %s again: it is stopped, but would start at the next\n"+
			"       boot and run your jobs a second time", unitNames(p.Evidence.CronUnit))
	default:
		detail = fmt.Sprintf("Start RunWisp: it is installed but not running, and with %s masked\n"+
			"       nothing is running your jobs", unitNames(p.Evidence.CronUnit))
	}

	steps := append(c.configSteps(p.Evidence), Step{
		Kind:      StepInstallService,
		Detail:    detail,
		Satisfied: satisfied,
		Install:   unitPlan,
	})

	// With everything else in place and nothing edited, the running daemon already
	// has the crontabs and lifts the hold by itself once cron is gone.
	switch {
	case p.Evidence.DaemonRunning && slices.ContainsFunc(steps, func(s Step) bool { return !s.Satisfied }):
		steps = append(steps, Step{
			Kind:   StepReloadRunningDaemon,
			Detail: "Reload the running daemon, so the jobs it was holding become its own",
		})
	case p.Evidence.DaemonStale:
		steps = append(steps, Step{
			Kind:   StepReloadRunningDaemon,
			Detail: "Reload the running daemon: the config or crontabs changed since it read them",
		})
	}
	return steps, nil
}

// Indent prefixes every non-empty line with pad and ends with a newline.
func Indent(s, pad string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, ln := range lines {
		if ln != "" {
			lines[i] = pad + ln
		}
	}
	return strings.Join(lines, "\n") + "\n"
}
