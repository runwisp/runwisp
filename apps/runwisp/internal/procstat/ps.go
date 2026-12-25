// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package procstat

import (
	"cmp"
	"strconv"
	"strings"
	"time"
)

// parsePS sums `ps -A -o pid=,ppid=,pgid=,rss=,time=` output per requested process
// group. rss is in KiB; ps reports neither a high-water mark nor what is shared, so
// the current RSS stands in for both.
func parsePS(out []byte, limits map[int]int64) map[int]groupStat {
	procs := make(map[int]procStat)
	for line := range strings.Lines(string(out)) {
		f := strings.Fields(line)
		if len(f) != 5 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		ppid, err2 := strconv.Atoi(f[1])
		pgid, err3 := strconv.Atoi(f[2])
		kb, err4 := strconv.ParseInt(f[3], 10, 64)
		cpu, err5 := parsePSTime(f[4])
		if cmp.Or(err1, err2, err3, err4, err5) == nil {
			procs[pid] = procStat{ppid: ppid, pgrp: pgid, own: cpu, rss: kb * 1024}
		}
	}
	res := make(map[int]groupStat)
	for pid, p := range procs {
		pgid, ok := groupOf(pid, procs, limits)
		if !ok {
			continue
		}
		g := res[pgid]
		g.CPU += p.own
		g.RSS += p.rss
		g.Peak += p.rss
		g.Held += p.rss
		g.Pids = append(g.Pids, pid)
		res[pgid] = g
	}
	return res
}

// parsePSTime parses ps cumulative CPU time, "[[dd-]hh:]mm:ss[.cc]".
func parsePSTime(s string) (time.Duration, error) {
	var d time.Duration
	if days, rest, found := strings.Cut(s, "-"); found {
		n, err := strconv.Atoi(days)
		if err != nil {
			return 0, err
		}
		d = time.Duration(n) * 24 * time.Hour
		s = rest
	}
	parts := strings.Split(s, ":")
	secs, err := strconv.ParseFloat(parts[len(parts)-1], 64)
	if err != nil {
		return 0, err
	}
	d += time.Duration(secs * float64(time.Second))
	unit := time.Minute
	for i := len(parts) - 2; i >= 0; i-- {
		n, err := strconv.Atoi(parts[i])
		if err != nil {
			return 0, err
		}
		d += time.Duration(n) * unit
		unit = time.Hour
	}
	return d, nil
}
