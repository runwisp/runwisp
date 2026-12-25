// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build darwin

package procstat

import (
	"os/exec"
	"time"
)

// macOS has no /proc, so each tick runs ps; one exec a second is the budget. ps
// counts CPU in 10ms steps and leaves out exited children, so a run that uses very
// little CPU can read as idle.
const fastInterval = time.Second

func platformReader() reader {
	return func(limits map[int]int64) map[int]groupStat {
		out, err := exec.Command("/bin/ps", "-A", "-o", "pid=,ppid=,pgid=,rss=,time=").Output()
		if err != nil {
			return nil
		}
		return parsePS(out, limits)
	}
}
