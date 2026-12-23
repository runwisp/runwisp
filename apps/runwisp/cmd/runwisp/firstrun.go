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
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/autostart"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/configedit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/cutover"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"golang.org/x/term"
)

// scaffoldIfMissing offers a starter config when f.CfgFile is absent. Without a
// terminal it does nothing and the daemon fails with noConfigError; a silent
// fallback would hide a misconfiguration such as a wrong Docker mount. installed
// means the first run also started the system service, so attach to that daemon.
func scaffoldIfMissing(f Flags) (installed bool, err error) {
	if _, err := os.Stat(f.CfgFile); err == nil {
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	// The system service already has a config. A starter here would start a second,
	// unrelated daemon.
	if systemDaemonElsewhere(f) {
		return false, configLoadError(f, os.ErrNotExist)
	}
	// Without a terminal there is nobody to ask.
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return false, &userFacingError{
			title:   fmt.Sprintf("no runwisp.toml at %s", configLocation(f.CfgFile)),
			details: "Run `runwisp` in a terminal to create one, or pass --config.",
		}
	}
	return promptAndScaffold(f, os.Stdin, os.Stderr)
}

// configLocation returns the directory when the file has the default name, to
// avoid "No runwisp.toml at runwisp.toml".
func configLocation(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	if filepath.Base(abs) == "runwisp.toml" {
		return filepath.Dir(abs)
	}
	return abs
}

func promptAndScaffold(f Flags, in io.Reader, out io.Writer) (installed bool, err error) {
	path := f.CfgFile
	loc := configLocation(path)
	fmt.Fprintf(out, "No runwisp.toml at %s.\n", loc)

	composeFile, composeAlias, hasCompose := detectAdjacentCompose(path)
	if hasCompose {
		fmt.Fprintf(out, "Detected %s alongside.\n", composeFile)
	}

	scan, hasCron := scanForCron(path)
	for _, reason := range scan.Blocked {
		fmt.Fprintf(out, "Found a cron source RunWisp can't read yet: %s\n", reason)
	}

	// Only offer the cutover alongside crontabs to read: masking cron on a box whose
	// jobs RunWisp isn't reading would stop all of them.
	var offer *firstRunCutover
	if hasCron {
		offer = offerFirstRunCutover(f, out, cronScaffoldWriter(composeFile, composeAlias, hasCompose))
	}

	question := firstRunQuestion(out, scan, offer, hasCron, hasCompose)

	// isTTY is always true: scaffoldIfMissing already checked for a terminal, and
	// tests pass a strings.Reader.
	prompter := autostart.NewStdioPrompter(in, out, true, false)
	ok, err := prompter.Confirm(question, true)
	if err != nil {
		return false, err
	}
	// A compose directory without crontabs has two starters: jobs in a stack
	// that keeps running under `docker compose up`, or RunWisp running its
	// services. Declining the first offers the second.
	composeOnly := hasCompose && !hasCron
	jobsOnly := composeOnly && ok
	if composeOnly && !ok {
		ok, err = prompter.Confirm("Create a starter that imports its services instead? (RunWisp runs them in place of `docker compose up`)", true)
		if err != nil {
			return false, err
		}
	}
	if !ok {
		return false, fmt.Errorf("no runwisp.toml at %s — create one and try again (docs: https://docs.runwisp.com/configuration/overview/)", loc)
	}

	if offer != nil {
		return offer.perform(out)
	}

	if jobsOnly {
		if err := configedit.WriteNew(path, config.ComposeJobsStarterConfig(composeFile)); err != nil {
			return false, fmt.Errorf("write starter: %w", err)
		}
		fmt.Fprintf(out, "Created %s\n", path)
		return false, nil
	}

	if err := writeScaffold(path, composeFile, composeAlias, hasCompose, scan.Globs, hasCron); err != nil {
		return false, fmt.Errorf("write starter: %w", err)
	}
	fmt.Fprintf(out, "Created %s\n", path)
	return false, nil
}

// firstRunQuestion words the prompt for what was found and prints its context.
func firstRunQuestion(out io.Writer, scan config.CronScan, offer *firstRunCutover, hasCron, hasCompose bool) string {
	switch {
	case hasCron:
		fmt.Fprintf(out, "Found %d cron job(s) on this box (%s).\n",
			scan.Jobs, strings.Join(cutover.DescribeSources(scan.Files), ", "))
		switch {
		case offer != nil:
			return cutover.DescribeOffer(offer.plan)
		case hasCompose:
			fmt.Fprint(out, heldNote())
			return "Create a starter that imports the compose services and reads these live?"
		default:
			fmt.Fprint(out, heldNote())
			return "Read them as RunWisp tasks?"
		}
	case hasCompose:
		return "Create a starter that schedules jobs in its services? (`docker compose up` keeps running the stack)"
	default:
		return "Create a starter with one example task?"
	}
}

// heldNote is for a host that can't retire cron itself: RunWisp reads the jobs but
// cron keeps running them, so the prompt has to say so.
func heldNote() string {
	return "cron keeps running them for now, so RunWisp holds those jobs — nothing fires twice.\n" +
		"Run 'runwisp takeover' when you want RunWisp to own them (needs root and systemd).\n"
}

// firstRunCutover pairs a take-over with the plan shown to the operator. Writing
// the config is the plan's own first step, so nothing is scaffolded before the
// answer is in.
type firstRunCutover struct {
	c    *cutover.Cutover
	plan cutover.Plan
}

// A var so tests can substitute the host.
var offerFirstRunCutover = probeFirstRunCutover

// probeFirstRunCutover returns nil when this box can't or needn't take over cron.
// The blockers aren't printed: nobody asked for a take-over, and heldNote already
// names `runwisp takeover`. writeConfig makes the plan's config step write the
// right scaffold.
func probeFirstRunCutover(f Flags, out io.Writer, writeConfig func(path string, patterns []string) error) *firstRunCutover {
	deps, err := autostart.DefaultDeps(out, os.Stdin, false)
	if err != nil {
		return nil
	}
	// No terminal, no question — and a take-over is not something to assume.
	if !deps.StdinIsTTY {
		return nil
	}
	installer, err := autostart.New(deps)
	if err != nil {
		return nil
	}
	binary, err := resolveUnitBinary(out, deps, "")
	if err != nil {
		return nil
	}

	// Root's path defaults are what a system install would pick, and first run has no
	// cobra command to give resolveServiceOptions.
	opts := unitOptions(f, binary, true)
	useRootOwnedBinary(&opts)
	c := newCutover(f, deps, installer, opts, func(d *cutover.Deps) { d.WriteConfig = writeConfig })

	// Scans the crontabs again on purpose: the prompt then describes exactly what
	// Execute will act on.
	plan, err := c.Compute(context.Background())
	if err != nil {
		return nil
	}
	// An inactive cron is nothing to retire, and a blocked plan can't be done here.
	if plan.Blocked() || !plan.MasksCron || !plan.Evidence.CronActive {
		return nil
	}
	return &firstRunCutover{c: c, plan: plan}
}

// perform runs the offered cutover and reports whether a service was installed
// and started. Declining the installer's prompt is not an error: the config is
// written, cron is untouched, and first run goes on with its own daemon.
func (o *firstRunCutover) perform(out io.Writer) (installed bool, err error) {
	res, err := o.c.Execute(context.Background(), o.plan, out)
	if err != nil {
		if res.ConfigWritten != "" {
			fmt.Fprintf(out, "\n%s was created and cron is untouched — fix the above, then run "+
				"'runwisp takeover'.\n", res.ConfigWritten)
		}
		return false, asUserFacing(err)
	}
	return res.ServiceInstalled, nil
}

// cronScaffoldWriter adapts writeScaffold to cutover's WriteConfig seam. It is
// only used where crontabs were found.
func cronScaffoldWriter(composeFile, composeAlias string, hasCompose bool) func(string, []string) error {
	return func(path string, patterns []string) error {
		if err := writeScaffold(path, composeFile, composeAlias, hasCompose, patterns, true); err != nil {
			return fmt.Errorf("write starter: %w", err)
		}
		return nil
	}
}

// writeScaffold covers all four combinations, since a directory can have both a
// compose file and readable crontabs.
func writeScaffold(path, composeFile, composeAlias string, hasCompose bool, cronPatterns []string, hasCron bool) error {
	contents := config.StarterConfig
	switch {
	case hasCompose && hasCron:
		contents = config.ComposeAndCronStarterConfig(composeFile, composeAlias, cronPatterns)
	case hasCron:
		contents = config.CronStarterConfig(cronPatterns)
	case hasCompose:
		contents = config.ComposeStarterConfig(composeFile, composeAlias)
	}
	return configedit.WriteNew(path, contents)
}

func detectAdjacentCompose(path string) (filename, alias string, ok bool) {
	dir := filepath.Dir(path)
	for _, name := range config.ComposeAutoDiscoveryFilenames {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return name, composeAliasFromDir(dir), true
		}
	}
	return "", "", false
}

// composeAliasFromDir falls back to "myapp" so the scaffold always loads.
func composeAliasFromDir(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = dir
	}
	alias := strings.Trim(model.SanitizeTaskName(filepath.Base(abs)), "-_")
	if alias == "" {
		return "myapp"
	}
	return alias
}

// scanForCron looks for crontabs this account can read. ok is false when none was
// found or any was blocked, as an include_cron that starts out refused is worse
// than none; scan.Blocked says why. A var so tests don't depend on the host's
// crontabs.
var scanForCron = func(cfgPath string) (scan config.CronScan, ok bool) {
	patterns := config.DefaultCronPatterns(os.Geteuid(), cutover.CurrentUsername())
	scan = config.ScanCronSources(patterns, cfgPath)
	return scan, scan.Jobs > 0 && len(scan.Blocked) == 0
}
