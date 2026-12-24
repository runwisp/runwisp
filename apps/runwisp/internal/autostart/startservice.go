// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package autostart

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// startPollAttempts and startPollInterval bound the wait for RunWisp to answer:
// about 30 seconds, for a slow disk or a big database. A normal start takes one
// or two polls.
const (
	startPollAttempts = 100
	startPollInterval = 300 * time.Millisecond
)

// crashLogLines is how much of the journal a failed take-over prints.
const crashLogLines = 15

// startOutcome is what became of a service systemd was told to start.
type startOutcome int

const (
	startReady startOutcome = iota
	// startPending is neither up nor crashed when the wait ran out.
	startPending
	startCrashed
)

// startService enables and starts the service, then waits to see that it stays
// up. Type=simple makes `enable --now` return as soon as the process is forked,
// so a daemon that crashes a moment later (a port taken, a data dir it can't
// write, a binary SELinux won't let it run) still counts as started there.
//
// In a take-over a crash puts cron back right here and is an error: cron is
// masked, and the failsafe that would otherwise do it takes about half a minute,
// in which no job runs, behind a message that says all went well. cronPrior is
// what to put it back to. A plain install has nothing to put back, so there it
// is a warning: the unit is in place, and systemd keeps trying.
func (s *systemdInstaller) startService(ctx context.Context, opts InstallOptions, plan Plan, cronPrior string, out io.Writer) error {
	name := s.serviceName(opts.System)
	// Crashes from before this start count toward StartLimitBurst, and at the
	// limit systemd refuses to start the unit. Best effort, like Restart.
	_, _, _ = s.runSystemctl(ctx, opts.System, "reset-failed", name)
	if err := s.runEnableNow(ctx, opts.System); err != nil {
		s.rollbackCronTakeover(ctx, opts, plan, cronPrior, out)
		return err
	}

	outcome := s.awaitStart(ctx, opts, out)
	switch {
	case outcome == startReady:
		fmt.Fprintln(out, "Installed and started. `runwisp service status` to check.")
	case outcome == startCrashed && opts.TakeOverCron:
		fmt.Fprintf(out, "%s crashed on start. Its last log lines:\n%s", name, s.recentLog(ctx, opts.System, name))
		if _, stderr, err := s.runSystemctl(ctx, opts.System, "disable", "--now", name); err != nil {
			fmt.Fprintf(out, "Warning: could not stop %s: %v %s\n", name, err, stderr)
		}
		s.rollbackCronTakeover(ctx, opts, plan, cronPrior, out)
		return ErrServiceDidNotStart
	default:
		fmt.Fprintln(out, "Installed and enabled, but the service is not up yet.")
		if outcome == startCrashed {
			fmt.Fprintln(out, "It crashed on start, and systemd keeps trying. Check:")
		} else {
			fmt.Fprintln(out, "It may still be starting. Check:")
		}
		fmt.Fprintf(out, "  %s\n", logsHint(opts.System, name))
		fmt.Fprintln(out, "  runwisp service status")
	}
	return nil
}

// awaitStart polls the unit until opts.Ready says the daemon answers, or systemd
// shows that it crashed, or the wait runs out.
func (s *systemdInstaller) awaitStart(ctx context.Context, opts InstallOptions, out io.Writer) startOutcome {
	// A unit that was crash-looping has its own `enable --now` counted as a
	// restart, so only those after the first look are crashes.
	restarts := -1
	for attempt := range startPollAttempts {
		if attempt > 0 {
			s.deps.Sleep(startPollInterval)
		}
		if ctx.Err() != nil {
			break
		}
		if attempt == 5 {
			fmt.Fprintln(out, "Waiting for RunWisp to start...")
		}
		st, err := s.probeServiceRun(ctx, opts.System)
		if err == nil && restarts < 0 {
			restarts = st.restarts
		}
		switch {
		case err != nil:
		case st.active == "active" && (opts.Ready == nil || opts.Ready(ctx, st.mainPID)):
			return startReady
		case st.crashed(restarts):
			return startCrashed
		}
	}
	return startPending
}

// serviceRunState is what systemd says about the process behind a unit.
type serviceRunState struct {
	active   string
	sub      string
	restarts int
	mainPID  int
}

// crashed reports a unit whose process ended after `enable --now` started it.
// Only meaningful for a unit that isn't ready: a healthy one may have restarted
// at some point too. restarts is how many systemd had counted at first.
func (st serviceRunState) crashed(restarts int) bool {
	return st.active == "failed" || st.active == "inactive" ||
		strings.HasPrefix(st.sub, "auto-restart") || st.restarts > restarts
}

func (s *systemdInstaller) probeServiceRun(ctx context.Context, systemWide bool) (serviceRunState, error) {
	stdout, _, err := s.querySystemctl(ctx, systemWide, "show", "-p", "ActiveState,SubState,NRestarts,MainPID", s.serviceName(systemWide))
	if err != nil {
		return serviceRunState{}, err
	}
	var st serviceRunState
	for _, line := range strings.Split(string(stdout), "\n") {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		switch key {
		case "ActiveState":
			st.active = value
		case "SubState":
			st.sub = value
		case "NRestarts": // absent before systemd 235
			st.restarts, _ = strconv.Atoi(value)
		case "MainPID":
			st.mainPID, _ = strconv.Atoi(value)
		}
	}
	return st, nil
}

// recentLog is the end of the unit's journal, indented: why it crashed.
func (s *systemdInstaller) recentLog(ctx context.Context, systemWide bool, name string) string {
	argv := []string{"journalctl", "-u", name, "-n", strconv.Itoa(crashLogLines), "--no-pager", "-o", "cat"}
	if systemWide && s.deps.Euid != 0 {
		argv = append([]string{"sudo"}, argv...)
	} else if !systemWide {
		argv = append(argv, systemctlUserFlag)
	}
	stdout, _, err := s.deps.Cmd.Run(ctx, argv[0], argv[1:]...)
	text := strings.TrimSpace(string(stdout))
	if err != nil || text == "" {
		return "  (none; see " + logsHint(systemWide, name) + ")\n"
	}
	return "  " + strings.ReplaceAll(text, "\n", "\n  ") + "\n"
}
