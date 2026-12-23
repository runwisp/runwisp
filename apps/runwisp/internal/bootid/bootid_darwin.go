// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package bootid

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// Current uses kern.bootsessionuuid rather than kern.boottime, which shifts
// when the clock is set and would read as a new boot.
func Current() string {
	id, err := unix.Sysctl("kern.bootsessionuuid")
	if err != nil {
		return ""
	}
	return id
}

// Process returns "" when pid doesn't exist.
func Process(pid int) string {
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || k.Proc.P_pid != int32(pid) {
		return ""
	}
	t := k.Proc.P_starttime
	return qualify(Current(), fmt.Sprintf("%d.%06d", t.Sec, t.Usec))
}
