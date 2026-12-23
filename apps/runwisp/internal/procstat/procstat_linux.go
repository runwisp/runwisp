// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package procstat

import (
	"bufio"
	"bytes"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const fastInterval = 100 * time.Millisecond

// clockTick is USER_HZ, which the kernel fixes at 100 for /proc.
const clockTick = 10 * time.Millisecond

func platformReader() reader {
	return procReader(os.DirFS("/proc"), int64(os.Getpagesize()), processCPUClock)
}

// processCPUClock reads a process's CPU-time clock in nanoseconds. The 10ms ticks
// of /proc/<pid>/stat would show a process using 0.01% of a core as idle. The clock
// id is the kernel's CPUCLOCK_SCHED encoding of a pid (clock_getcpuclockid(3)).
func processCPUClock(pid int) (time.Duration, bool) {
	var ts unix.Timespec
	if err := unix.ClockGettime(int32(^pid<<3|2), &ts); err != nil {
		return 0, false
	}
	return time.Duration(ts.Nano()), true
}

// procReader scans every process in fsys (a /proc root) and sums the ones in a
// requested process group. cpuClock gives a process's precise CPU time; where it
// can't, the tick count in stat stands in.
//
// ponytail: a full /proc scan per tick; walk /proc/<pid>/task/*/children
// instead if hosts with thousands of processes make it show up.
func procReader(fsys fs.FS, pageSize int64, cpuClock func(pid int) (time.Duration, bool)) reader {
	return func(pgids map[int]struct{}) map[int]groupStat {
		out := make(map[int]groupStat)
		entries, err := fs.ReadDir(fsys, ".")
		if err != nil {
			return out
		}
		for _, e := range entries {
			pid, err := strconv.Atoi(e.Name())
			if err != nil {
				continue
			}
			p, ok := readPid(fsys, e.Name(), pageSize)
			if _, want := pgids[p.pgrp]; !ok || !want {
				continue
			}
			if own, ok := cpuClock(pid); ok {
				p.own = own
			}
			g := out[p.pgrp]
			g.CPU += p.own + p.reaped
			g.RSS += p.rss
			g.Peak += p.peak
			out[p.pgrp] = g
		}
		return out
	}
}

// procStat is one process's reading. Its CPU time also covers the children it has
// waited for, so a group's total doesn't drop when a short-lived child exits.
type procStat struct {
	pgrp        int
	own, reaped time.Duration
	rss, peak   int64
}

// readPid returns ok=false for a process that vanished mid-scan.
func readPid(fsys fs.FS, pid string, pageSize int64) (p procStat, ok bool) {
	b, err := fs.ReadFile(fsys, pid+"/stat")
	if err != nil {
		return p, false
	}
	p, rssPages, ok := parseStat(b)
	if !ok {
		return p, false
	}
	p.rss = rssPages * pageSize
	p.peak = p.rss
	if hwm, ok := readHWM(fsys, pid); ok {
		p.peak = hwm
	}
	return p, true
}

// parseStat pulls the process group, CPU times and rss out of /proc/<pid>/stat.
// Fields are counted after the last ')', because the command name may contain
// spaces and parentheses.
func parseStat(b []byte) (p procStat, rssPages int64, ok bool) {
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return p, 0, false
	}
	// f[0] is field 3 (state), so field n is f[n-3].
	f := strings.Fields(string(b[i+1:]))
	if len(f) < 22 {
		return p, 0, false
	}
	var n [6]int64
	for k, field := range [...]int{5, 14, 15, 16, 17, 24} {
		v, err := strconv.ParseInt(f[field-3], 10, 64)
		if err != nil {
			return p, 0, false
		}
		n[k] = v
	}
	p.pgrp = int(n[0])
	p.own = time.Duration(n[1]+n[2]) * clockTick
	p.reaped = time.Duration(n[3]+n[4]) * clockTick
	return p, n[5], true
}

// readHWM returns the resident high-water mark (VmHWM) in bytes. Kernel threads and
// zombies have none.
func readHWM(fsys fs.FS, pid string) (int64, bool) {
	b, err := fs.ReadFile(fsys, pid+"/status")
	if err != nil {
		return 0, false
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		rest, found := strings.CutPrefix(sc.Text(), "VmHWM:")
		if !found {
			continue
		}
		kb, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(rest), " kB"), 10, 64)
		if err != nil {
			return 0, false
		}
		return kb * 1024, true
	}
	return 0, false
}
