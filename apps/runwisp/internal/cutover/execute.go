// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package cutover

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/autostart"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/configedit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
)

// Result is what Execute actually did, as opposed to what was planned.
type Result struct {
	// ConfigWritten is the path a scaffold created, or "".
	ConfigWritten    string
	IncludeWired     bool
	ServiceInstalled bool
	Reloaded         bool
	// Aborted: the operator declined at the installer's own prompt. Not an
	// error; nothing was masked.
	Aborted bool
	// SettingsStale: our live service holds the port and its unit's settings
	// changed. systemd keeps a running unit on its old settings, so it still
	// serves the old port until a restart.
	SettingsStale bool
}

func (c *Cutover) Confirm(p Plan) (bool, error) {
	return c.deps.Prompter.Confirm(PromptQuestion(p), true)
}

// Execute performs the plan's unsatisfied steps, in order. The config comes
// first: masking cron before RunWisp can read the crontabs would stop every job.
//
// It doesn't re-run Compute, so what runs is what the operator approved.
func (c *Cutover) Execute(ctx context.Context, p Plan, out io.Writer) (Result, error) {
	var res Result
	if p.Blocked() {
		// Executing a blocked plan could mask cron on a box RunWisp can't schedule
		// for.
		b, _ := p.FirstBlocker()
		return res, fmt.Errorf("cannot take over cron: %s", b.Title)
	}

	if err := c.applyConfig(p, &res, out); err != nil {
		return res, err
	}
	if p.Evidence.CronActive && c.deps.MarkBootRan != nil {
		// Best-effort: failing here costs one extra @reboot run, not the take-over.
		if err := c.deps.MarkBootRan(p.Opts.Config); err != nil {
			fmt.Fprintf(out, "Note: could not record that cron already ran the @reboot jobs this boot (%v); RunWisp runs them once now.\n", err)
		}
	}

	if p.pending(StepInstallService) {
		if err := c.checkReload(ctx, p, out); err != nil {
			return res, err
		}
		installed, stale, err := c.install(ctx, p, out)
		if err != nil {
			return res, err
		}
		res.ServiceInstalled, res.SettingsStale = installed, stale
		if !installed {
			res.Aborted = true
			return res, nil
		}
	}

	if p.pending(StepReloadRunningDaemon) {
		fmt.Fprintln(out, "Reloading the running daemon...")
		if err := c.deps.Reload(ctx); err != nil {
			return res, err
		}
		res.Reloaded = true
	}
	return res, nil
}

// checkReload has a running daemon load the new config before cron is masked: if
// it refuses, cron must still run the jobs. The daemon holds them until then.
func (c *Cutover) checkReload(ctx context.Context, p Plan, out io.Writer) error {
	if !p.pending(StepReloadRunningDaemon) {
		return nil
	}
	fmt.Fprintln(out, "Checking that the running daemon accepts the config...")
	if err := c.deps.Reload(ctx); err != nil {
		title, jobs := "the running daemon did not take the config, so cron was not retired", "Cron still runs its jobs."
		if p.Evidence.CronMasked {
			title, jobs = "the running daemon did not take the config", "Cron stays retired, and the daemon keeps the config it has."
		}
		return &UserError{
			Title: title,
			Details: err.Error() + "\n\n" + jobs + " Fix the cause, or restart RunWisp " +
				"if the change needs that, then run takeover again.",
		}
	}
	return nil
}

// applyConfig runs whichever config step the plan carries. It re-checks the disk
// because the operator may sit at the prompt for a while: a config that appeared
// meanwhile must be an error, never overwritten.
func (c *Cutover) applyConfig(p Plan, res *Result, out io.Writer) error {
	path := p.Opts.Config
	patterns := p.Evidence.Patterns

	switch {
	case p.pending(StepWriteConfig):
		if _, err := os.Stat(path); err == nil {
			return &UserError{
				Title: fmt.Sprintf("%s appeared while RunWisp was asking", path),
				Details: "The plan was built when there was no config there, so RunWisp will not " +
					"overwrite it. Nothing was written and cron is untouched — re-run to plan against " +
					"the file that is there now.",
			}
		}
		if err := c.deps.WriteConfig(path, patterns); err != nil {
			return err
		}
		// A scaffold the daemon can't load would mask cron under a service that
		// crash-loops.
		if _, err := config.Load(path); err != nil {
			_ = os.Remove(path)
			return &UserError{
				Title:   fmt.Sprintf("%s would not load, so nothing was written", path),
				Details: err.Error() + "\n\nCron is untouched.",
			}
		}
		fmt.Fprintf(out, "Wrote %s\n", path)
		res.ConfigWritten = path

	case p.pending(StepWireIncludeCron):
		if err := c.deps.WireCron(path, patterns); err != nil {
			return wireError(path, err)
		}
		if len(p.Evidence.ReadFiles) > 0 {
			fmt.Fprintf(out, "Added %s to include_cron in %s\n", strings.Join(p.Evidence.CronIncludeAdds, ", "), path)
		} else {
			fmt.Fprintf(out, "Added include_cron to %s\n", path)
		}
		res.IncludeWired = true
	}
	return nil
}

// install hands off to autostart, which owns the safe order: write the unit, mask
// cron, start RunWisp, and restore cron if that start fails. installed is false
// when the operator declined. PreConfirmed is set because the caller's plan
// already covers the installer's own banner.
func (c *Cutover) install(ctx context.Context, p Plan, out io.Writer) (installed, stale bool, err error) {
	stale, err = c.deps.Preflight(ctx)
	if err != nil {
		return false, false, err
	}

	opts := p.Opts
	opts.TakeOverCron = p.MasksCron
	opts.PreConfirmed = true

	if err := c.deps.Installer.Install(ctx, opts, out); err != nil {
		if errors.Is(err, autostart.ErrAborted) {
			fmt.Fprintf(out, "Aborted.%s\n", cronUntouched(p))
			return false, stale, nil
		}
		if errors.Is(err, autostart.ErrServiceDidNotStart) {
			return false, stale, &UserError{
				Title: "RunWisp crashed on start, so cron was put back",
				Details: "The log lines above say why. RunWisp is stopped and " + unitNames(p.Evidence.CronUnit) +
					" is as it was before.\nFix the cause, then run takeover again.",
			}
		}
		if errors.Is(err, autostart.ErrConfigMissing) {
			// Only reachable if the config was removed since the write above. The
			// generic autostart wording would say to scaffold the file we just made.
			return false, stale, &UserError{
				Title:   fmt.Sprintf("%s went missing mid-install", p.Opts.Config),
				Details: "Nothing was masked. Re-run to start over.",
			}
		}
		return false, stale, err
	}
	return true, stale, nil
}

func cronUntouched(p Plan) string {
	if p.Evidence.CronUnit == "" {
		return ""
	}
	return fmt.Sprintf(" %s %s untouched, and RunWisp holds the jobs it owns.",
		unitNames(p.Evidence.CronUnit), textutil.Pluralize(len(strings.Fields(p.Evidence.CronUnit)), "is", "are"))
}

// wireError phrases a failed include_cron insertion. Every case left the file
// unchanged, which the operator needs to hear first.
func wireError(path string, err error) error {
	if conflict, ok := errors.AsType[*configedit.ConflictError](err); ok {
		return &UserError{
			Title: fmt.Sprintf("%s would not load with include_cron added — nothing was written", path),
			Details: conflict.Err.Error() +
				"\n\nThe file was restored exactly as it was, and cron is untouched. A likely cause is a " +
				"task name that already exists: if you have run `runwisp import cron` before, those " +
				"imported copies collide with the live crontab jobs. Retire the crontab " +
				"(`crontab -r`) and keep the import, or remove the imported copies and keep the " +
				"live read — not both.",
		}
	}
	if errors.Is(err, configedit.ErrCronIncludeAlreadySet) {
		// A blocker in Compute, so the config changed under us.
		return &UserError{
			Title:   fmt.Sprintf("%s gained an include_cron while RunWisp was asking", path),
			Details: "Nothing was written. Re-run to plan against the config that is there now.",
		}
	}
	return err
}

// UserError is an operator-facing error. cmd/runwisp re-wraps it in its own type.
type UserError struct {
	Title   string
	Details string
}

func (e *UserError) Error() string {
	if e.Details == "" {
		return e.Title
	}
	return e.Title + "\n\n" + e.Details
}
