// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package server

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// populatePlatformSample reads real host CPU and memory usage from /proc.
// Memory used is total minus MemAvailable. CPU time comes from /proc/stat, which
// the collector turns into a percentage between two readings; until there are
// two, CPU is the 1-minute load average over the core count, capped at 100.
func populatePlatformSample(s *model.MetricsSample) {
	memTotal, memAvailable := getMemInfo()
	if memTotal > 0 {
		s.HostMetrics = true
		s.MemTotal = memTotal
		s.MemUsed = memTotal - memAvailable
		s.MemUsage = float64(s.MemUsed) / float64(s.MemTotal) * 100
	}

	s.Load1 = getLoadAvg()
	s.CPUUsage = loadPercent(s.Load1)
	s.CPUBusy, s.CPUTotal = getCPUTimes()
}

// clockTick is the unit of /proc/stat: USER_HZ, 100 on every Linux build the
// daemon runs on.
const clockTick = 10 * time.Millisecond

// getCPUTimes sums the host's busy and total CPU time from the first line of
// /proc/stat: user nice system idle iowait irq softirq steal (guest time is
// already in user and nice).
func getCPUTimes() (busy, total time.Duration) {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, 0
	}
	line, _, _ := strings.Cut(string(data), "\n")
	fields := strings.Fields(line)
	if len(fields) < 9 || fields[0] != "cpu" {
		return 0, 0
	}
	var ticks [8]int64
	for i := range ticks {
		ticks[i], _ = strconv.ParseInt(fields[i+1], 10, 64)
	}
	idle := ticks[3] + ticks[4]
	all := int64(0)
	for _, t := range ticks {
		all += t
	}
	return time.Duration(all-idle) * clockTick, time.Duration(all) * clockTick
}

func getMemInfo() (uint64, uint64) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	var total, available uint64
	for scanner.Scan() {
		line := scanner.Text()
		parts := strings.Fields(line)
		if len(parts) < 2 {
			continue
		}
		val, _ := strconv.ParseUint(parts[1], 10, 64)
		if strings.HasPrefix(parts[0], "MemTotal") {
			total = val * 1024 // kB to B
		} else if strings.HasPrefix(parts[0], "MemAvailable") {
			available = val * 1024
		}
	}
	return total, available
}

func getLoadAvg() float64 {
	data, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(data))
	if len(fields) > 0 {
		val, _ := strconv.ParseFloat(fields[0], 64)
		return val
	}
	return 0
}
