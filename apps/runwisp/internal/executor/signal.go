// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"syscall"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/bootid"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// signalFromName resolves a stop_signal name. Config has validated it, so an
// unknown one means a unit built in code, and gets SIGTERM.
func signalFromName(name string) syscall.Signal {
	canonical, _ := model.NormalizeSignalName(name)
	if sig, ok := signalsByName[canonical]; ok {
		return sig
	}
	return syscall.SIGTERM
}

var signalsByName = map[string]syscall.Signal{
	"SIGTERM": syscall.SIGTERM,
	"SIGINT":  syscall.SIGINT,
	"SIGQUIT": syscall.SIGQUIT,
	"SIGHUP":  syscall.SIGHUP,
	"SIGKILL": syscall.SIGKILL,
	"SIGUSR1": syscall.SIGUSR1,
	"SIGUSR2": syscall.SIGUSR2,
}

// StopOrphanGroup stops a process group left by a daemon that died, with task's
// stop ladder (graceful_stop capped at limit). A nil task, one removed since,
// gets SIGKILL at once. It reports whether it signalled.
//
// It acts only while the group's leader still has the start recorded at spawn
// (bootid.Process), so a stale row or reused pid never hits an unrelated
// process. A live leader's pid can't be reused, so a match means the group is
// the run's own.
func StopOrphanGroup(pgid int, start string, task *model.Task, limit time.Duration) bool {
	if pgid <= 0 || start == "" || bootid.Process(pgid) != start {
		return false
	}
	stopSig, grace := syscall.SIGTERM, time.Duration(0)
	if task != nil {
		stopSig, grace = signalFromName(task.StopSignal), min(task.GracefulStopValue(), limit)
	}
	if grace > 0 && stopSig != syscall.SIGKILL {
		_ = syscall.Kill(-pgid, stopSig)
		for deadline := time.Now().Add(grace); groupAlive(pgid) && time.Now().Before(deadline); {
			time.Sleep(orphanPollInterval)
		}
		if !groupAlive(pgid) {
			return true
		}
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	return true
}

const orphanPollInterval = 50 * time.Millisecond

func groupAlive(pgid int) bool { return syscall.Kill(-pgid, 0) == nil }
