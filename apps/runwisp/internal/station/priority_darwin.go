// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build darwin

package station

import (
	"runtime"

	"golang.org/x/sys/unix"
)

// lowerThreadPriority moves the calling goroutine onto its own thread in the
// background band (less CPU, throttled disk). It never unlocks the thread, so
// the thread exits with it instead of lending the band to others. Best effort.
func lowerThreadPriority() {
	runtime.LockOSThread()
	_ = unix.Setpriority(unix.PRIO_DARWIN_THREAD, 0, unix.PRIO_DARWIN_BG)
}
