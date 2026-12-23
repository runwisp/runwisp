// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package station

import (
	"runtime"

	"golang.org/x/sys/unix"
)

// grepNice is a log:search thread's nice value. BFQ also lowers its disk
// priority.
const grepNice = 10

// lowerThreadPriority moves the calling goroutine onto its own thread, below
// the daemon and its runs. It never unlocks the thread, so the thread exits
// with it instead of lending the priority to others. Best effort.
func lowerThreadPriority() {
	runtime.LockOSThread()
	_ = unix.Setpriority(unix.PRIO_PROCESS, unix.Gettid(), grepNice)
}
