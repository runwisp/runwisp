// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package procstat

import (
	"os"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stat builds a /proc/<pid>/stat line with the given comm, pgrp, utime, stime,
// cutime and rss (pages); every other field is filler.
func stat(comm, pgrp, utime, stime, cutime, rss string) string {
	return "1 (" + comm + ") S 1 " + pgrp + " 1 0 -1 0 0 0 0 0 " + utime + " " + stime +
		" " + cutime + " 0 20 0 1 0 100 1000 " + rss + " 18446744073709551615\n"
}

func TestProcReader(t *testing.T) {
	fsys := fstest.MapFS{
		// Two members of group 100, one with a comm that would fool a naive split.
		"100/stat":   {Data: []byte(stat("sh", "100", "10", "5", "30", "2"))},
		"100/status": {Data: []byte("Name:\tsh\nVmHWM:\t    12 kB\nVmRSS:\t     8 kB\n")},
		"101/stat":   {Data: []byte(stat("my ) (prog", "100", "100", "0", "0", "4"))},
		"101/status": {Data: []byte("Name:\tprog\nVmHWM:\t  1000 kB\n")},
		// Different group: ignored.
		"200/stat": {Data: []byte(stat("other", "200", "999", "999", "0", "999"))},
		// Zombie with no VmHWM: its RSS stands in for the peak.
		"102/stat":   {Data: []byte(stat("z", "100", "0", "0", "0", "1"))},
		"102/status": {Data: []byte("Name:\tz\nState:\tZ\n")},
		"self":       {Data: []byte("not a pid")},
		"103/stat":   {Data: []byte("garbage")},
	}
	// Only 101 has a readable clock; the others fall back to their ticks.
	clock := func(pid int) (time.Duration, bool) { return 1234567 * time.Nanosecond, pid == 101 }
	got := procReader(fsys, 4096, clock)(map[int]struct{}{100: {}})
	assert.Equal(t, map[int]groupStat{100: {
		CPU:  (10+5)*clockTick + 30*clockTick + 1234567*time.Nanosecond,
		RSS:  (2 + 4 + 1) * 4096,
		Peak: 12*1024 + 1000*1024 + 1*4096,
	}}, got)
}

func TestParseStatRejectsShortLine(t *testing.T) {
	_, _, ok := parseStat([]byte("1 (x) S 1 2 3"))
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
