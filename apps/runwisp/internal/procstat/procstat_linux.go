// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package procstat

import (
	"bytes"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const fastInterval = 100 * time.Millisecond

// clockTick is USER_HZ, which the kernel fixes at 100 for /proc.
const clockTick = 10 * time.Millisecond

func platformReader() reader {
	return newProcReader(os.DirFS("/proc"), int64(os.Getpagesize()), processCPUClock, time.Now).read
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

// fullScanEvery is how often all processes are read even though the pid counter shows
// which ones are new. It finds an older process that was moved into a group.
const fullScanEvery = 30 * time.Second

// procReader sums the processes of each requested group in fsys, a /proc root. Most
// reads cost only what the groups themselves have, however busy the machine is: a run
// can only grow by processes with a pid handed out since the last read.
type procReader struct {
	fsys     fs.FS
	pageSize int64
	// cpuClock gives a process's precise CPU time; where it can't, the tick count in
	// stat stands in.
	cpuClock func(pid int) (time.Duration, bool)
	now      func() time.Time

	// From the last read:
	groups  map[int]int64
	members []int // pids in any of groups
	newest  int   // newestPID before it
	next    int   // first pid the next one has to look at

	scanned time.Time // the last full scan
	total   int       // processes it found
	shared  map[int]sharing
}

// sharing is how much of a group's held memory was counted more than once.
type sharing struct {
	extra   int64
	expires time.Time
}

func newProcReader(fsys fs.FS, pageSize int64, cpuClock func(pid int) (time.Duration, bool), now func() time.Time) *procReader {
	return &procReader{fsys: fsys, pageSize: pageSize, cpuClock: cpuClock, now: now, shared: make(map[int]sharing)}
}

func (r *procReader) read(limits map[int]int64) map[int]groupStat {
	out := make(map[int]groupStat)
	procs := r.readStats(r.candidates(limits))
	r.groups, r.members = limits, r.members[:0]
	for pid, p := range procs {
		pgid, ok := groupOf(pid, procs, limits)
		if !ok {
			continue
		}
		st := readStatus(r.fsys, pid, p.rss)
		if st.thread {
			continue
		}
		if own, ok := r.cpuClock(pid); ok {
			p.own = own
		}
		g := out[pgid]
		g.CPU += p.own + p.reaped
		g.RSS += p.rss
		g.Peak += st.peak
		g.Held += st.held
		g.Pids = append(g.Pids, pid)
		out[pgid] = g
		r.members = append(r.members, pid)
	}
	maps.DeleteFunc(r.shared, func(pgid int, _ sharing) bool { _, ok := out[pgid]; return !ok })
	for pgid, g := range out {
		if limit := limits[pgid]; limit > 0 && g.Held > limit {
			g.Held -= r.sharedExtra(pgid, g, limit, procs)
			out[pgid] = g
		}
	}
	return out
}

// candidates returns the pids that can be in a requested group: the known members and
// the new pids, or every process when it can't tell which are new.
func (r *procReader) candidates(limits map[int]int64) []int {
	newest, exact := newestPID(r.fsys)
	now, maxAge := r.now(), fullScanEvery
	if !exact {
		maxAge = slowInterval
	}
	// A counter that is behind has wrapped around.
	full := newest == 0 || newest < r.newest || now.Sub(r.scanned) >= maxAge
	first := newest + 1
	for pgid := range limits {
		from := r.next
		if _, known := r.groups[pgid]; !known {
			from = pgid // all that a run starts comes after its leader
		}
		full = full || from > newest+1
		first = min(first, from)
	}
	if !full && newest-first < r.total {
		// Read twice, because a pid is handed out just before its process shows up.
		r.next = max(first, r.newest+1)
		r.newest = newest
		pids := slices.Clone(r.members)
		for pid := first; pid <= newest; pid++ {
			pids = append(pids, pid)
		}
		return pids
	}
	entries, _ := fs.ReadDir(r.fsys, ".")
	pids := make([]int, 0, len(entries))
	for _, e := range entries {
		if pid, err := strconv.Atoi(e.Name()); err == nil {
			pids = append(pids, pid)
		}
	}
	r.newest, r.next = newest, newest+1
	r.scanned, r.total = now, len(pids)
	return pids
}

// newestPID returns the last pid or thread id handed out in this pid namespace, 0
// where that isn't known (gVisor). Not every kernel has ns_last_pid. The last field of
// loadavg is the same number, but not exact: LXC can show a container its host's.
func newestPID(fsys fs.FS) (pid int, exact bool) {
	b, err := fs.ReadFile(fsys, "sys/kernel/ns_last_pid")
	if err != nil {
		b, _ = fs.ReadFile(fsys, "loadavg")
	}
	b = bytes.TrimSpace(b)
	pid, _ = strconv.Atoi(string(b[bytes.LastIndexByte(b, ' ')+1:]))
	return pid, err == nil
}

// readStats reads the given processes, without the ones that are gone.
func (r *procReader) readStats(pids []int) map[int]procStat {
	procs := make(map[int]procStat, len(pids))
	for _, pid := range pids {
		b, err := fs.ReadFile(r.fsys, strconv.Itoa(pid)+"/stat")
		if err != nil {
			continue
		}
		if p, ok := parseStat(b, r.pageSize); ok {
			procs[pid] = p
		}
	}
	return procs
}

// sharedExtra returns how much of g.Held is memory counted more than once.
// Measuring it makes the kernel walk the page tables, so the last answer is reused
// for a second or more, unless it would put the group over its limit.
func (r *procReader) sharedExtra(pgid int, g groupStat, limit int64, procs map[int]procStat) int64 {
	start := r.now()
	last, ok := r.shared[pgid]
	if ok && start.Before(last.expires) && g.Held-last.extra <= limit {
		return last.extra
	}
	extra := g.Held - heldShared(r.fsys, g.Pids, procs)
	end := r.now()
	r.shared[pgid] = sharing{extra: extra, expires: end.Add(max(slowInterval, end.Sub(start)*fastShare))}
	return extra
}

// parseStat pulls the parent, process group, CPU times and rss out of /proc/<pid>/stat.
// Fields are counted after the last ')', because the command name may contain
// spaces and parentheses.
func parseStat(b []byte, pageSize int64) (p procStat, ok bool) {
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return p, false
	}
	// f[0] is field 3 (state), so field n is f[n-3].
	f := strings.Fields(string(b[i+1:]))
	if len(f) < 22 {
		return p, false
	}
	var n [7]int64
	for k, field := range [...]int{4, 5, 14, 15, 16, 17, 24} {
		v, err := strconv.ParseInt(f[field-3], 10, 64)
		if err != nil {
			return p, false
		}
		n[k] = v
	}
	p.ppid, p.pgrp = int(n[0]), int(n[1])
	p.own = time.Duration(n[2]+n[3]) * clockTick
	p.reaped = time.Duration(n[4]+n[5]) * clockTick
	p.rss = n[6] * pageSize
	return p, true
}

type procStatus struct {
	thread bool  // the pid is a thread's, not a process's
	peak   int64 // resident high-water mark
	held   int64 // counts what the process shares in full
}

// readStatus reads what stat lacks. rss stands in for what isn't known: a zombie has
// neither, and kernels before 4.5 don't split up the RSS.
func readStatus(fsys fs.FS, pid int, rss int64) procStatus {
	b, _ := fs.ReadFile(fsys, strconv.Itoa(pid)+"/status")
	st := procStatus{peak: rss, held: rss}
	if tgid, ok := field(b, "Tgid:"); ok {
		st.thread = tgid != int64(pid)
	}
	if hwm, ok := sumKB(b, "VmHWM:"); ok {
		st.peak = hwm
	}
	if held, ok := sumKB(b, "RssAnon:", "RssShmem:", "VmSwap:"); ok {
		st.held = held
	}
	return st
}

// heldShared is the sum of readStatus's held with shared memory divided among the
// processes that share it, so a server's forked workers don't each count all of it.
// It makes the kernel walk the page tables, so it is only for a run that seems to be
// over its limit. Another user's process can't be read in a container, even by root.
func heldShared(fsys fs.FS, pids []int, procs map[int]procStat) (sum int64) {
	for _, pid := range pids {
		b, _ := fs.ReadFile(fsys, strconv.Itoa(pid)+"/smaps_rollup")
		held, ok := sumKB(b, "Pss_Anon:", "Pss_Shmem:", "SwapPss:")
		if !ok {
			held = readStatus(fsys, pid, procs[pid].rss).held
		}
		sum += held
	}
	return sum
}

// sumKB adds up the "Key:   12 kB" lines with the given keys, in bytes. ok is false
// without the first one.
func sumKB(b []byte, keys ...string) (sum int64, ok bool) {
	for i, key := range keys {
		kb, found := field(b, key)
		if i == 0 && !found {
			return 0, false
		}
		sum += kb * 1024
	}
	return sum, true
}

// field returns the number on the line that starts with key. That can't be the
// first line, which in /proc is a name or an address.
func field(b []byte, key string) (int64, bool) {
	_, rest, _ := bytes.Cut(b, []byte("\n"+key))
	line, _, _ := bytes.Cut(rest, []byte("\n"))
	n, err := strconv.ParseInt(string(bytes.TrimSpace(bytes.TrimSuffix(line, []byte("kB")))), 10, 64)
	return n, err == nil
}
