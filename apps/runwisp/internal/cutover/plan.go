// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package cutover

import (
	"github.com/runwisp/runwisp/apps/runwisp/internal/autostart"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
)

// StepKind lists every effect a cutover can have, so a rendered plan is all that
// Execute will do.
type StepKind int

const (
	StepWriteConfig StepKind = iota + 1
	// StepWireIncludeCron adds include_cron to an existing config and leaves
	// every other byte alone.
	StepWireIncludeCron
	// StepInstallService is autostart's job: write the unit, retire cron, start
	// RunWisp, and restore cron if that fails. Its sub-steps are rendered
	// verbatim, so the operator approves the exact argv that runs.
	StepInstallService
	// StepReloadRunningDaemon lifts the hold on a daemon that was up before the
	// cutover, or hands it crontabs that changed since it read them. One that systemd just started read its config after cron was
	// masked and holds nothing.
	StepReloadRunningDaemon
)

type Step struct {
	Kind   StepKind
	Detail string
	// Satisfied means the box is already in this step's end state; Execute skips
	// it. Re-running `takeover` after cron came back repairs just that half.
	Satisfied bool
	// Install is autostart's plan on StepInstallService, zero otherwise.
	Install autostart.Plan
}

// BlockerKind identifies a refusal.
type BlockerKind int

const (
	BlockerNotLinux BlockerKind = iota + 1
	BlockerNeedsRoot
	BlockerNoCronJobs
	BlockerConfigUnloadable
	BlockerConfigUntrusted
	BlockerIncludeCronMissesCrontabs
	BlockerCronSourcesFailed
	BlockerBinaryNotDurable
	BlockerNoSystemd
	BlockerStrayCron
)

// Blocker is a reason the cutover can't proceed. It is a value rather than an
// error because each caller renders it differently.
type Blocker struct {
	Kind  BlockerKind
	Title string
	// Details is the remedy, possibly several lines, naming any flag that waives
	// this blocker.
	Details string
}

// Evidence is what one machine scan and at most one config load established.
// Every blocker and step is derived from it.
type Evidence struct {
	Scan config.CronScan
	// Sources is Scan.Files as short prose ("/etc/crontab", "deploy's crontab").
	Sources []string
	// Patterns is the include_cron list a config step would write.
	Patterns []string

	// Cfg is nil when no config exists or it didn't load; ConfigExists tells
	// the two apart.
	Cfg          *config.Config
	ConfigExists bool
	loadErr      error
	// CronIncludeDeclared: the config has an include_cron the operator maintains,
	// which RunWisp won't rewrite. One RunWisp scaffolded doesn't count.
	CronIncludeDeclared bool
	// CronIncludeAdds are the patterns StepWireIncludeCron would add: all of
	// them, or the ones an older RunWisp's scaffold lacks.
	CronIncludeAdds []string
	ReadFiles       []string
	// Uncovered are crontabs on this box that the config would not read. Together
	// with CronIncludeDeclared that is a blocker.
	Uncovered []string

	// CronUnit is the system cron unit to retire and CronActive whether it was
	// running. Empty means there is nothing to mask, not a blocker.
	CronUnit   string
	CronActive bool
	// CronMasked reports that RunWisp's own mask on CronUnit still holds. Without
	// it, a stopped cron comes back at the next boot.
	CronMasked bool
	// StrayCron reports a cron daemon running that no unit accounts for.
	StrayCron bool
	// CrontabBinary reports a `crontab` command on PATH.
	CrontabBinary bool
	// UnitEnabled: RunWisp's own unit is on disk, loaded and enabled.
	UnitEnabled    bool
	ServiceRunning bool
	// DaemonRunning is sampled before anything is executed.
	DaemonRunning bool
	// DaemonStale: that daemon still runs an older version of its config or
	// crontabs.
	DaemonStale bool
}

// Plan is what a cutover would do to this box, and what stops it.
type Plan struct {
	Steps    []Step
	Blockers []Blocker
	Evidence Evidence

	Opts autostart.InstallOptions
	// ReloadCommand is what an operator runs after a crontab edit.
	ReloadCommand string
	// MasksCron is false when this host has no cron unit. The install is still
	// right, there is just nothing to retire. Execute passes it to autostart as
	// InstallOptions.TakeOverCron.
	MasksCron bool
}

func (p Plan) Blocked() bool { return len(p.Blockers) > 0 }

// NothingToDo reports that RunWisp is installed and running, has read the crontabs,
// and cron is retired.
func (p Plan) NothingToDo() bool {
	if p.Blocked() {
		return false
	}
	for _, s := range p.Steps {
		if !s.Satisfied {
			return false
		}
	}
	return true
}

// FirstBlocker returns the blocker to fail on, if any. Compute collects them all
// for a dry run, but a command exits with one reason.
func (p Plan) FirstBlocker() (Blocker, bool) {
	if len(p.Blockers) == 0 {
		return Blocker{}, false
	}
	return p.Blockers[0], true
}

func (p Plan) step(kind StepKind) (Step, bool) {
	for i := range p.Steps {
		if p.Steps[i].Kind == kind {
			return p.Steps[i], true
		}
	}
	return Step{}, false
}

func (p Plan) pending(kind StepKind) bool {
	s, ok := p.step(kind)
	return ok && !s.Satisfied
}
