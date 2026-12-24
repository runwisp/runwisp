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
	"path/filepath"
	"slices"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/importer"
)

// ErrNoCronUnit means systemd knows no cron unit on this host (Docker,
// sysvinit, openrc, or cron not installed).
var ErrNoCronUnit = errors.New("autostart: no cron systemd unit found (looked for " + strings.Join(importer.CronUnits(), ", ") + ")")

// cronUnitState is one unit as systemd sees it.
type cronUnitState struct {
	id     string // the unit's own name, when it was asked for by an alias
	load   string // "not-found" (or empty, on older systemd) when there is no such unit
	active string
	file   string // UnitFileState: "enabled", "masked", ...
}

func (st cronUnitState) exists() bool { return st.load != "" && st.load != "not-found" }

// cronUnitProps are the properties probeCronUnit asks for. systemctl answers in
// its own order whatever the order here; this is that order.
const cronUnitProps = "Id,LoadState,ActiveState,UnitFileState"

// probeCronUnit reads a candidate unit's state in one call.
func (s *systemdInstaller) probeCronUnit(ctx context.Context, unit string) (cronUnitState, error) {
	stdout, _, err := s.querySystemctl(ctx, true, "show", "-p", cronUnitProps, "--value", unit)
	if err != nil {
		return cronUnitState{}, err
	}
	lines := strings.Split(string(stdout), "\n")
	for len(lines) < 4 {
		lines = append(lines, "")
	}
	return cronUnitState{
		id:     cmp.Or(strings.TrimSpace(lines[0]), unit),
		load:   strings.TrimSpace(lines[1]),
		active: strings.TrimSpace(lines[2]),
		file:   strings.TrimSpace(lines[3]),
	}, nil
}

// discoverCronUnits finds the units a take-over retires: every known cron unit
// on this host (a second one left behind would run the same crontabs) plus
// anacron's, since RunWisp reads /etc/anacrontab itself. An alias counts once.
//
// units and priors are space-separated lists paired by position, the form the
// unit's markers record. active is about cron units, not anacron's.
func (s *systemdInstaller) discoverCronUnits(ctx context.Context) (units, priors string, active bool, err error) {
	var names, states []string
	probe := func(candidates []string) (anyActive bool) {
		for _, name := range candidates {
			st, err := s.probeCronUnit(ctx, name)
			if err != nil || !st.exists() || slices.Contains(names, st.id) {
				continue
			}
			names = append(names, st.id)
			states = append(states, cronPriorState(st))
			anyActive = anyActive || st.active == "active"
		}
		return anyActive
	}
	active = probe(importer.CronUnits())
	if len(names) == 0 {
		return "", "", false, ErrNoCronUnit
	}
	probe(importer.AnacronUnits())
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
func cronPriorState(st cronUnitState) string {
	switch {
	case strings.HasPrefix(st.file, "masked"): // "masked" or "masked-runtime"
		return cronPriorMasked
	case st.active == "active":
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
// priors is the state each unit was in beforehand, for a rollback; recorded, the
// plan's own list, decides for a masked unit, as the mask may be RunWisp's own.
// touched false means nothing was stopped, so the caller must not roll back.
func (s *systemdInstaller) stopAndMaskCron(ctx context.Context, units, recorded string, out io.Writer) (priors string, touched bool, err error) {
	names, planned := strings.Fields(units), strings.Fields(recorded)
	states := make([]string, 0, len(names))
	for i, unit := range names {
		st, err := s.probeCronUnit(ctx, unit)
		if err != nil {
			return "", false, fmt.Errorf("systemctl show %s: %w", unit, err)
		}
		prior := cronPriorState(st)
		if prior == cronPriorMasked && i < len(planned) {
			prior = planned[i]
		}
		states = append(states, prior)
	}
	priors = strings.Join(states, " ")

	fmt.Fprintf(out, "Stopping %s\n", units)
	// Cron is always a system unit, whichever manager RunWisp runs under.
	if _, stderr, err := s.runSystemctl(ctx, true, append([]string{"stop"}, names...)...); err != nil {
		// systemctl stops the units it can before it fails on another.
		return priors, true, fmt.Errorf("systemctl stop %s: %w: %s", units, err, string(stderr))
	}

	fmt.Fprintf(out, "Masking %s\n", units)
	if _, stderr, err := s.runSystemctl(ctx, true, append([]string{"mask"}, names...)...); err != nil {
		return priors, true, fmt.Errorf("systemctl mask %s: %w: %s", units, err, string(stderr))
	}
	return priors, true, nil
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
	var unmaskErr error
	if _, stderr, err := s.runSystemctl(ctx, true, append([]string{"unmask"}, unmask...)...); err != nil {
		unmaskErr = fmt.Errorf("systemctl unmask %s: %w: %s", strings.Join(unmask, " "), err, string(stderr))
	}
	if len(start) == 0 {
		return unmaskErr
	}
	// Also after a failed unmask: one broken unit must not keep the others down.
	fmt.Fprintf(out, "Starting %s\n", strings.Join(start, " "))
	if _, stderr, err := s.runSystemctl(ctx, true, append([]string{"start"}, start...)...); err != nil {
		return errors.Join(unmaskErr, fmt.Errorf("systemctl start %s: %w: %s", strings.Join(start, " "), err, string(stderr)))
	}
	return unmaskErr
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
		st, err := s.probeCronUnit(ctx, unit)
		if err != nil {
			return fmt.Errorf("systemctl show %s: %w", unit, err)
		}
		retired = retired && st.active != "active" && st.file == "masked"
	}
	if retired {
		// The unit may still be stopped, and with cron retired nothing would run
		// the jobs. `enable --now` is a no-op when it is up.
		return s.startService(ctx, opts, plan, plan.cronPrior, out)
	}
	fmt.Fprintf(out, "%s is back since the take-over, so RunWisp retires it again.\n", plan.CronUnit)
	cronPrior, touched, err := s.stopAndMaskCron(ctx, plan.CronUnit, plan.cronPrior, out)
	if err != nil {
		if touched {
			s.rollbackCronTakeover(ctx, opts, plan, cronPrior, out)
		}
		return fmt.Errorf("take over cron: %w", err)
	}
	// Masking cron while RunWisp is down would leave the box with no
	// scheduler, so start it first, as a real install does.
	return s.startService(ctx, opts, plan, cronPrior, out)
}

// failsafeStartUnits is what the failsafe starts again: the units that ran before
// the take-over, or all of them if none is on record.
func failsafeStartUnits(units, priors string) string {
	states := strings.Fields(priors)
	var out []string
	for i, unit := range strings.Fields(units) {
		if i < len(states) && states[i] == cronPriorActive {
			out = append(out, unit)
		}
	}
	return cmp.Or(strings.Join(out, " "), handBackUnits(units, priors))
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
