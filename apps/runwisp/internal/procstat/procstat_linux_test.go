// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package procstat

import (
	"os"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stat builds a /proc/<pid>/stat line with the given comm, ppid, pgrp, utime, stime,
// cutime and rss (pages); every other field is filler.
func stat(comm, ppid, pgrp, utime, stime, cutime, rss string) *fstest.MapFile {
	return &fstest.MapFile{Data: []byte("1 (" + comm + ") S " + ppid + " " + pgrp + " 1 0 -1 0 0 0 0 0 " + utime + " " + stime +
		" " + cutime + " 0 20 0 1 0 100 1000 " + rss + " 18446744073709551615\n")}
}

func file(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }

func noClock(int) (time.Duration, bool) { return 0, false }

func TestProcReader(t *testing.T) {
	fsys := fstest.MapFS{
		// Two members of group 100, one with a comm that would fool a naive split.
		"100/stat":   stat("sh", "1", "100", "10", "5", "30", "2"),
		"100/status": file("Name:\tsh\nVmHWM:\t    12 kB\nVmRSS:\t     8 kB\n"),
		"101/stat":   stat("my ) (prog", "100", "100", "100", "0", "0", "4"),
		"101/status": file("Name:\tprog\nVmHWM:\t  1000 kB\nRssAnon:\t 5 kB\nRssFile:\t 4 kB\nRssShmem:\t 2 kB\nVmSwap:\t 1 kB\n"),
		// Different group: ignored.
		"200/stat": stat("other", "1", "200", "999", "999", "0", "999"),
		// Zombie with no VmHWM: its RSS stands in for the peak.
		"102/stat":   stat("z", "100", "100", "0", "0", "0", "1"),
		"102/status": file("Name:\tz\nState:\tZ\n"),
		"self":       file("not a pid"),
		"103/stat":   file("garbage"),
	}
	// Only 101 has a readable clock; the others fall back to their ticks.
	clock := func(pid int) (time.Duration, bool) { return 1234567 * time.Nanosecond, pid == 101 }
	got := newProcReader(fsys, 4096, clock, time.Now).read(map[int]int64{100: 0})
	require.ElementsMatch(t, []int{100, 101, 102}, got[100].Pids)
	assert.Equal(t, map[int]groupStat{100: {
		CPU:  (10+5)*clockTick + 30*clockTick + 1234567*time.Nanosecond,
		RSS:  (2 + 4 + 1) * 4096,
		Peak: 12*1024 + 1000*1024 + 1*4096,
		Held: 2*4096 + (5+2+1)*1024 + 1*4096,
		Pids: got[100].Pids,
	}}, got)
}

// timeout(1) and its command are in a group of their own.
func TestProcReaderFollowsChildrenToOtherGroups(t *testing.T) {
	fsys := fstest.MapFS{
		"100/stat": stat("sh", "1", "100", "0", "0", "0", "1"),
		"101/stat": stat("timeout", "100", "101", "0", "0", "0", "1"),
		"102/stat": stat("hog", "101", "101", "0", "0", "0", "8"),
		"300/stat": stat("loop", "301", "300", "0", "0", "0", "1"),
		"301/stat": stat("loop", "300", "300", "0", "0", "0", "1"),
	}
	got := newProcReader(fsys, 4096, noClock, time.Now).read(map[int]int64{100: 0})
	assert.ElementsMatch(t, []int{100, 101, 102}, got[100].Pids)
	assert.Equal(t, int64(10*4096), got[100].RSS)
	assert.Len(t, got, 1)
}

func TestProcReaderSharesMemoryOnlyOverTheLimit(t *testing.T) {
	status := file("Name:\tx\nRssAnon:\t 100 kB\n")
	fsys := fstest.MapFS{
		"100/stat": stat("a", "1", "100", "0", "0", "0", "1"), "100/status": status,
		"100/smaps_rollup": file("0-1 ---p\nPss:\t 99 kB\nPss_Anon:\t 50 kB\nPss_File:\t 49 kB\nPss_Shmem:\t 1 kB\nSwapPss:\t 2 kB\n"),
		// Unreadable, as another user's process is in a container.
		"101/stat": stat("b", "100", "100", "0", "0", "0", "1"), "101/status": status,
	}
	held := func(limitKB int64) int64 {
		return newProcReader(fsys, 4096, noClock, time.Now).read(map[int]int64{100: limitKB * 1024})[100].Held / 1024
	}
	assert.Equal(t, int64(200), held(200))
	assert.Equal(t, int64(153), held(199))
}

// Finding out what is shared is slow, so it isn't done on every read.
func TestProcReaderReusesSharedMemory(t *testing.T) {
	now := time.Unix(100, 0)
	clock := func() time.Time { now = now.Add(time.Millisecond); return now }
	fsys := fstest.MapFS{"100/stat": stat("a", "1", "100", "0", "0", "0", "1")}
	set := func(anon, pss string) {
		fsys["100/status"] = file("Name:\tx\nRssAnon:\t " + anon + " kB\n")
		fsys["100/smaps_rollup"] = file("0-1 ---p\nPss_Anon:\t " + pss + " kB\n")
	}
	r := newProcReader(fsys, 4096, noClock, clock)
	held := func() int64 { return r.read(map[int]int64{100: 100 * 1024})[100].Held / 1024 }

	set("200", "50")
	require.Equal(t, int64(50), held())
	set("210", "70")
	assert.Equal(t, int64(60), held(), "grew by 10, still 150 shared")
	set("260", "90")
	assert.Equal(t, int64(90), held(), "110 would be over the limit, so it is measured again")
	set("260", "95")
	now = now.Add(time.Second)
	assert.Equal(t, int64(95), held(), "the last answer is too old")
}

func TestProcReaderBetweenFullScans(t *testing.T) {
	now := time.Unix(100, 0)
	fsys := fstest.MapFS{
		"sys/kernel/ns_last_pid": file("101\n"),
		"loadavg":                file("0.00 0.00 0.00 1/90 9999\n"), // an LXC host's
		"100/stat":               stat("sh", "1", "100", "0", "0", "0", "1"),
		"101/stat":               stat("old", "1", "101", "0", "0", "0", "1"),
	}
	r := newProcReader(fsys, 4096, noClock, func() time.Time { return now })
	pids := func(groups ...int) []int {
		limits := make(map[int]int64)
		for _, g := range groups {
			limits[g] = 0
		}
		var all []int
		for _, g := range r.read(limits) {
			all = append(all, g.Pids...)
		}
		slices.Sort(all)
		return all
	}
	require.Equal(t, []int{100}, pids(100))

	fsys["sys/kernel/ns_last_pid"] = file("103\n")
	fsys["102/stat"] = stat("child", "100", "102", "0", "0", "0", "1")
	fsys["103/stat"] = stat("thread", "100", "102", "0", "0", "0", "1")
	fsys["103/status"] = file("Name:\tx\nTgid:\t102\n")
	assert.Equal(t, []int{100, 102}, pids(100), "new pids are read, threads don't count")

	fsys["101/stat"] = stat("joined", "1", "100", "0", "0", "0", "1")
	delete(fsys, "102/stat")
	delete(fsys, "103/stat")
	assert.Equal(t, []int{100}, pids(100), "101 is neither known nor new")
	now = now.Add(fullScanEvery)
	assert.Equal(t, []int{100, 101}, pids(100), "a full scan finds it")

	fsys["50/stat"] = stat("wrapped", "100", "100", "0", "0", "0", "1")
	fsys["sys/kernel/ns_last_pid"] = file("50\n")
	assert.Equal(t, []int{50, 100, 101}, pids(100), "pids start over")
}

// A run that started since the last read has only pids from its leader's on.
func TestProcReaderNewGroupNeedsNoFullScan(t *testing.T) {
	fsys := fstest.MapFS{
		"sys/kernel/ns_last_pid": file("100\n"),
		"100/stat":               stat("old", "1", "100", "0", "0", "0", "1"),
		"10/stat":                stat("daemon", "1", "10", "0", "0", "0", "1"),
		"11/stat":                stat("shell", "1", "11", "0", "0", "0", "1"),
	}
	now := time.Unix(100, 0)
	r := newProcReader(fsys, 4096, noClock, func() time.Time { return now })
	r.read(map[int]int64{100: 0})

	fsys["101/stat"] = stat("new", "10", "101", "0", "0", "0", "1")
	fsys["102/stat"] = stat("child", "101", "101", "0", "0", "0", "1")
	fsys["9/stat"] = stat("not looked at", "1", "101", "0", "0", "0", "1")
	fsys["sys/kernel/ns_last_pid"] = file("103\n")
	assert.ElementsMatch(t, []int{101, 102}, r.read(map[int]int64{101: 0})[101].Pids)

	fsys["103/stat"] = stat("late", "101", "103", "0", "0", "0", "1")
	assert.ElementsMatch(t, []int{101, 102, 103}, r.read(map[int]int64{101: 0})[101].Pids,
		"103's pid was handed out before it showed up")
}

// loadavg can be another namespace's, so it is only trusted for a second.
func TestProcReaderWithoutExactPIDCounter(t *testing.T) {
	for loadavg, wait := range map[string]time.Duration{"0 0 0 1/90 9999\n": slowInterval, "0 0 0 0/0 0\n": 0} {
		now := time.Unix(100, 0)
		fsys := fstest.MapFS{"loadavg": file(loadavg), "100/stat": stat("sh", "1", "100", "0", "0", "0", "1")}
		r := newProcReader(fsys, 4096, noClock, func() time.Time { return now })
		r.read(map[int]int64{100: 0})
		fsys["101/stat"] = stat("child", "100", "100", "0", "0", "0", "1")
		now = now.Add(wait)
		assert.Len(t, r.read(map[int]int64{100: 0})[100].Pids, 2, loadavg)
	}
}

func TestParseStatRejectsShortLine(t *testing.T) {
	_, ok := parseStat([]byte("1 (x) S 1 2 3"), 4096)
	assert.False(t, ok)
}

// The clock must be the named process's, in finer steps than stat's ticks.
func TestProcessCPUClock(t *testing.T) {
	before, ok := processCPUClock(os.Getpid())
	require.True(t, ok)
	for end := time.Now().Add(5 * time.Millisecond); time.Now().Before(end); {
	}
	after, ok := processCPUClock(os.Getpid())
	require.True(t, ok)
	assert.Greater(t, after, before)

	_, ok = processCPUClock(1 << 22)
	assert.False(t, ok, "a pid past the kernel's limit names no process")
}
