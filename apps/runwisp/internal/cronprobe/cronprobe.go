// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package cronprobe answers whether a system cron daemon is live, and in what
// sense. internal/config asks at load, to decide which crontab tasks to stand
// down for; internal/runtime asks again on a timer, so a hold ends when cron
// retires. Both must get the same answer.
package cronprobe

import (
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/datadir"
	"github.com/runwisp/runwisp/apps/runwisp/internal/importer"
)

// State is the answer. State.State is prose for the sense in which cron is live
// ("is running", "is enabled and will start on the next boot"), empty when it
// isn't.
type State struct {
	Live  bool
	State string
	// The same for anacron, which owns the jobs in /etc/anacrontab. AnacronState
	// is worded to follow "a system cron daemon".
	AnacronLive  bool
	AnacronState string
}

// PidFiles are where common cron implementations write their pid. These are vars
// so tests can describe another machine; never assigned outside tests.
var PidFiles = []string{"/run/crond.pid", "/run/cron.pid", "/var/run/crond.pid", "/var/run/cron.pid"}

// hourlyAnacronPath is the script that starts anacron from cron on RHEL, Fedora
// and Arch.
var hourlyAnacronPath = importer.HourlyAnacronPath

// SystemdBootedDir exists when systemd is PID 1, the check sd_booted(3) makes.
var SystemdBootedDir = "/run/systemd/system"

// SystemdBooted reports whether systemd is PID 1. False in most containers and
// on WSL without systemd, even with systemctl installed.
func SystemdBooted() bool {
	fi, err := os.Stat(SystemdBootedDir)
	return err == nil && fi.IsDir()
}

// ServiceProbe asks the init system whether any of units is active or enabled.
// ok is false when it couldn't ask, and the caller falls back to pid files.
var ServiceProbe = systemctlState

// Probe reports whether a system crond looks live. It asks the init system
// first: a stopped but enabled service will double-fire after the next boot and
// has no pid file.
func Probe() State {
	cron, ok := serviceState(importer.CronUnits())
	if !ok {
		if len(livePids()) > 0 {
			cron = State{Live: true, State: "looks like it's running (a live pidfile was found)"}
		}
		// Without systemd, anacron only runs from cron's own schedule
		// (/etc/cron.d/anacron).
		cron.AnacronLive, cron.AnacronState = cron.Live, cron.State
		return cron
	}
	if !cron.Live && StrayCron() {
		cron = State{Live: true, State: "is running, though not as a systemd unit RunWisp knows"}
	}
	if anacron, _ := serviceState(importer.AnacronUnits()); anacron.Live {
		cron.AnacronLive, cron.AnacronState = true, "(anacron) "+anacron.State
	} else if _, err := os.Stat(hourlyAnacronPath); err == nil && cron.Live {
		cron.AnacronLive, cron.AnacronState = true, "(anacron) "+cron.State
	}
	return cron
}

// StrayCron reports a running cron that the init system doesn't know. It checks
// the name, as a stale pidfile's pid may now belong to another process.
func StrayCron() bool {
	return slices.ContainsFunc(livePids(), func(pid int) bool {
		comm, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/comm")
		name := strings.TrimSpace(string(comm))
		return err == nil && (name == "cron" || name == "crond")
	})
}

// serviceState has ok false when the init system couldn't answer.
func serviceState(units []string) (state State, ok bool) {
	active, enabled, ok := ServiceProbe(units)
	switch {
	case !ok:
		return State{}, false
	case active:
		return State{Live: true, State: "is running"}, true
	case enabled:
		return State{Live: true, State: "is enabled and will start on the next boot"}, true
	}
	return State{}, true
}

// systemctlState asks `is-active` and `is-enabled`: enabled covers a cron that is
// stopped now but starts on the next boot. One exec per question, because this
// runs on a timer.
//
// It only trusts systemctl when systemd is PID 1. WSL and most images ship the
// binary without it, and there it calls a running crond "inactive", which would
// release the hold and fire every job twice.
func systemctlState(units []string) (active, enabled, ok bool) {
	if !SystemdBooted() {
		return false, false, false
	}
	systemctlPath, err := exec.LookPath("systemctl")
	if err != nil {
		return false, false, false
	}
	return anyStateIs(systemctlPath, "is-active", units, "active"),
		anyStateIs(systemctlPath, "is-enabled", units, "enabled"),
		true
}

// anyStateIs ignores the exit code on purpose: `systemctl is-active a b c` exits
// 0 only when every unit is active, but always prints one state per unit.
func anyStateIs(systemctlPath, query string, units []string, want string) bool {
	out, _ := exec.Command(systemctlPath, append([]string{query}, units...)...).Output()
	// Every state is a single word, so Fields splits the lines.
	return slices.Contains(strings.Fields(string(out)), want)
}

// livePids returns the pids in the pid files that are live processes: a crashed
// crond or an image build leaves stale files behind.
func livePids() []int {
	var pids []int
	for _, path := range PidFiles {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil {
			continue
		}
		if datadir.ProcessAlive(pid) {
			pids = append(pids, pid)
		}
	}
	return pids
}
