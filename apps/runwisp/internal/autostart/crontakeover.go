// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package autostart

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/importer"
)

// ErrNoCronUnit means systemd knows no cron unit on this host (Docker,
// sysvinit, openrc, or cron not installed).
var ErrNoCronUnit = errors.New("autostart: no cron systemd unit found (looked for " + strings.Join(importer.CronUnits(), ", ") + ")")

// probeCronUnit reads a unit's state in one call. LoadState "not-found" (or
// empty, on older systemd) means the unit doesn't exist.
func (s *systemdInstaller) probeCronUnit(ctx context.Context, unit string) (loadState, activeState, unitFileState string, err error) {
	stdout, _, err := s.querySystemctl(ctx, true, "show", "-p", "LoadState,ActiveState,UnitFileState", "--value", unit)
	if err != nil {
		return "", "", "", err
	}
	lines := strings.Split(strings.TrimRight(string(stdout), "\n"), "\n")
	for len(lines) < 3 {
		lines = append(lines, "")
	}
	return strings.TrimSpace(lines[0]), strings.TrimSpace(lines[1]), strings.TrimSpace(lines[2]), nil
}

// discoverCronUnits finds the units a take-over retires: the first known cron
// unit on this host, plus anacron's when present, since anacron runs
// cron.daily/weekly/monthly on Debian, Ubuntu and Fedora and RunWisp reads
// /etc/anacrontab itself.
//
// units and priors are space-separated lists paired by position, the form the
// unit's markers record. active is about the cron unit itself.
func (s *systemdInstaller) discoverCronUnits(ctx context.Context) (units, priors string, active bool, err error) {
	var names, states []string
	probe := func(candidates []string, firstOnly bool) {
		for _, name := range candidates {
			loadState, activeState, unitFileState, err := s.probeCronUnit(ctx, name)
			if err != nil || loadState == "" || loadState == "not-found" {
				continue
			}
			names = append(names, name)
			states = append(states, cronPriorState(activeState, unitFileState))
			if firstOnly {
				active = activeState == "active"
				return
			}
		}
	}
	probe(importer.CronUnits(), true)
	if len(names) == 0 {
		return "", "", false, ErrNoCronUnit
	}
	probe(importer.AnacronUnits(), false)
	return strings.Join(names, " "), strings.Join(states, " "), active, nil
}

// CronStatus is discoverCronUnits for a caller that hasn't asked for a
// take-over yet, so a host with no cron unit is not an error.
func (s *systemdInstaller) CronStatus(ctx context.Context) (unit string, active bool, err error) {
	units, _, active, err := s.discoverCronUnits(ctx)
	if errors.Is(err, ErrNoCronUnit) {
		return "", false, nil
	}
	return units, active, err
}

// The runwisp-cron-prior-state values: what the cron unit looked like before
// RunWisp first touched it, so every undo restores exactly that.
const (
	cronPriorActive   = "active"
	cronPriorInactive = "inactive"
	// cronPriorMasked means the operator had masked cron themselves, so
	// nothing RunWisp does may lift that mask.
	cronPriorMasked = "masked"
)

// cronPriorState classifies a probe. Enablement needs no slot: mask never
// touches it, so unmask alone restores it.
func cronPriorState(activeState, unitFileState string) string {
	switch {
	case strings.HasPrefix(unitFileState, "masked"): // "masked" or "masked-runtime"
		return cronPriorMasked
	case activeState == "active":
		return cronPriorActive
	default:
		return cronPriorInactive
	}
}

// resolveMaskedCronUnit decides which cron markers the rendered unit carries.
// Without TakeOverCron it carries the existing unit's forward, so a plain
// re-install never erases the record that RunWisp masked cron.
func (s *systemdInstaller) resolveMaskedCronUnit(ctx context.Context, opts InstallOptions) (unit, prior string, err error) {
	var recorded parsedUnit
	if existing, err := s.deps.FS.ReadFile(s.unitPath(opts.System)); err == nil {
		if parsed := extractMarkers(existing); parsed.managed {
			recorded = parsed
		}
	}
	if !opts.TakeOverCron {
		return recorded.maskedCron, recorded.cronPrior, nil
	}
	unit, prior, _, err = s.discoverCronUnits(ctx)
	if err != nil {
		return "", "", err
	}
	// A re-run finds cron masked because RunWisp masked it. Recording that
	// would make uninstall leave cron masked forever, so the state from the
	// first take-over stands.
	return unit, keepRecordedPriors(unit, prior, recorded.maskedCron, recorded.cronPrior), nil
}

// keepRecordedPriors replaces each unit's probed prior state with the one an
// earlier take-over recorded. A recorded unit with no recorded state (it
// predates the marker) counts as active.
func keepRecordedPriors(units, priors, recordedUnits, recordedPriors string) string {
	if units == recordedUnits {
		return recordedPriors // verbatim, so an unchanged take-over re-renders byte for byte
	}
	recorded := map[string]string{}
	recPriors := strings.Fields(recordedPriors)
	for i, u := range strings.Fields(recordedUnits) {
		recorded[u] = cronPriorActive
		if i < len(recPriors) {
			recorded[u] = recPriors[i]
		}
	}
	out := strings.Fields(priors)
	for i, u := range strings.Fields(units) {
		if p, ok := recorded[u]; ok && i < len(out) {
			out[i] = p
		}
	}
	return strings.Join(out, " ")
}

// stopAndMaskCron stops the cron units, then masks them. Masking first would
// leave a window where a running cron still fires a job.
//
// priors is the state each unit was in beforehand, for a rollback. stopped is
// false when the probe or the stop failed: cron was never touched, so the
// caller must not roll back.
func (s *systemdInstaller) stopAndMaskCron(ctx context.Context, units string, out io.Writer) (priors string, stopped bool, err error) {
	names := strings.Fields(units)
	states := make([]string, 0, len(names))
	for _, unit := range names {
		_, activeState, unitFileState, err := s.probeCronUnit(ctx, unit)
		if err != nil {
			return "", false, fmt.Errorf("systemctl show %s: %w", unit, err)
		}
		states = append(states, cronPriorState(activeState, unitFileState))
	}
	priors = strings.Join(states, " ")

	fmt.Fprintf(out, "Stopping %s\n", units)
	// Cron is always a system unit, whichever manager RunWisp runs under.
	if _, stderr, err := s.runSystemctl(ctx, true, append([]string{"stop"}, names...)...); err != nil {
		return priors, false, fmt.Errorf("systemctl stop %s: %w: %s", units, err, string(stderr))
	}
	stopped = true

	fmt.Fprintf(out, "Masking %s\n", units)
	if _, stderr, err := s.runSystemctl(ctx, true, append([]string{"mask"}, names...)...); err != nil {
		return priors, stopped, fmt.Errorf("systemctl mask %s: %w: %s", units, err, string(stderr))
	}
	return priors, stopped, nil
}

// restoreCron puts each unit back to its prior state. unmask alone restores
// enablement but doesn't start a stopped unit, so the prior decides that. A
// unit with no recorded prior is unmasked and started.
func (s *systemdInstaller) restoreCron(ctx context.Context, units, priors string, out io.Writer) error {
	states := strings.Fields(priors)
	var unmask, start []string
	for i, unit := range strings.Fields(units) {
		prior := ""
		if i < len(states) {
			prior = states[i]
		}
		switch prior {
		case cronPriorMasked:
			fmt.Fprintf(out, "Leaving %s masked, as it was before the take-over\n", unit)
			continue
		case cronPriorInactive:
		default:
			start = append(start, unit)
		}
		unmask = append(unmask, unit)
	}
	if len(unmask) == 0 {
		return nil
	}
	fmt.Fprintf(out, "Unmasking %s\n", strings.Join(unmask, " "))
	if _, stderr, err := s.runSystemctl(ctx, true, append([]string{"unmask"}, unmask...)...); err != nil {
		return fmt.Errorf("systemctl unmask %s: %w: %s", strings.Join(unmask, " "), err, string(stderr))
	}
	if len(start) == 0 {
		return nil
	}
	fmt.Fprintf(out, "Starting %s\n", strings.Join(start, " "))
	if _, stderr, err := s.runSystemctl(ctx, true, append([]string{"start"}, start...)...); err != nil {
		return fmt.Errorf("systemctl start %s: %w: %s", strings.Join(start, " "), err, string(stderr))
	}
	return nil
}

// restartsAny reports whether restoreCron would start any unit; no recorded
// state counts as running.
func restartsAny(priors string) bool {
	if priors == "" {
		return true
	}
	for _, p := range strings.Fields(priors) {
		if p != cronPriorInactive && p != cronPriorMasked {
			return true
		}
	}
	return false
}

// handBackUnits is the units RunWisp masked, minus any the operator had already
// masked themselves.
func handBackUnits(units, priors string) string {
	states := strings.Fields(priors)
	var out []string
	for i, unit := range strings.Fields(units) {
		if i < len(states) && states[i] == cronPriorMasked {
			continue
		}
		out = append(out, unit)
	}
	return strings.Join(out, " ")
}

// reassertCronTakeover re-runs the take-over when the unit file is unchanged.
// Cron can have come back since (unmasked by hand or by a package upgrade), and
// "already installed" would then hide two schedulers firing every job twice.
//
// It doesn't ask: the caller already took consent against a plan that names the
// mask.
func (s *systemdInstaller) reassertCronTakeover(ctx context.Context, opts InstallOptions, plan Plan, out io.Writer) error {
	if !opts.TakeOverCron || plan.CronUnit == "" {
		return nil
	}
	retired := true
	for _, unit := range strings.Fields(plan.CronUnit) {
		_, activeState, unitFileState, err := s.probeCronUnit(ctx, unit)
		if err != nil {
			return fmt.Errorf("systemctl show %s: %w", unit, err)
		}
		retired = retired && activeState != "active" && unitFileState == "masked"
	}
	if retired {
		// The unit may still be stopped, and with cron retired nothing would run
		// the jobs. `enable --now` is a no-op when it is up.
		return s.runEnableNow(ctx, opts.System)
	}
	fmt.Fprintf(out, "%s is back since the take-over — it and RunWisp are both running your jobs.\n", plan.CronUnit)
	cronPrior, stopped, err := s.stopAndMaskCron(ctx, plan.CronUnit, out)
	if err != nil {
		if stopped {
			s.rollbackCronTakeover(ctx, opts, plan, cronPrior, out)
		}
		return fmt.Errorf("take over cron: %w", err)
	}
	// Masking cron while RunWisp is down would leave the box with no
	// scheduler, so start it first, as a real install does.
	if err := s.runEnableNow(ctx, opts.System); err != nil {
		s.rollbackCronTakeover(ctx, opts, plan, cronPrior, out)
		return err
	}
	return nil
}

// cronMarkerFromUnitFile reads the cron markers from the unit on disk.
// Uninstall must only unmask a unit it can prove RunWisp masked, and only back
// to the state it was found in.
func (s *systemdInstaller) cronMarkerFromUnitFile(unitPath string) (unit, prior string) {
	existing, err := s.deps.FS.ReadFile(unitPath)
	if err != nil {
		return "", ""
	}
	parsed := extractMarkers(existing)
	return parsed.maskedCron, parsed.cronPrior
}

// cronFailsafeUnitName is started by runwisp.service's OnFailure= once systemd
// gives up restarting RunWisp, so cron runs the jobs again.
const cronFailsafeUnitName = "runwisp-cron-failsafe.service"

func cronFailsafePath() string {
	return filepath.Join(systemdSystemUnitDir, cronFailsafeUnitName)
}

// wantsCronFailsafe is true only for a system-wide unit (a user unit's
// OnFailure= can't reach the manager that owns cron) with a cron to hand back
// to, not one the operator had masked themselves.
func wantsCronFailsafe(opts InstallOptions) bool {
	return opts.System && handBackUnits(opts.maskedCronUnit, opts.cronPriorState) != ""
}
