// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"syscall"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/procstat"
)

// setUsage ends the sampling and stores the run's totals.
func (res *ExecuteResult) setUsage(task *model.Task, ru *syscall.Rusage, stopSampling func(cpu time.Duration) procstat.RunTotals) {
	totals := stopSampling(cpuTime(ru))
	res.PeakMemoryBytes, res.CPUTimeMs = runUsage(ru, totals.PeakBytes, totals.Sampled)
	if totals.Sampled {
		res.MemoryKiBSeconds = &totals.KiBSeconds
	}
	// It grew past the limit, however little of that the samples saw.
	if res.KillReason == model.ReasonOutOfMemory {
		res.PeakMemoryBytes = new(max(task.MaxMemoryValue(), model.OrDefault(res.PeakMemoryBytes, 0)))
	}
}

// cpuTime is 0 when ru is nil.
func cpuTime(ru *syscall.Rusage) time.Duration {
	if ru == nil {
		return 0
	}
	return time.Duration(ru.Utime.Nano()) + time.Duration(ru.Stime.Nano())
}

// runUsage turns rusage and the sampled peak into the run's totals; nil is
// unknown. Linux folds the daemon's own RSS peak into every child at
// vfork+exec, so a child's ru_maxrss only counts when it beats that floor.
func runUsage(ru *syscall.Rusage, sampledPeak int64, sampled bool) (peakMemoryBytes, cpuTimeMs *int64) {
	if sampled {
		peakMemoryBytes = &sampledPeak
	}
	if ru == nil {
		return peakMemoryBytes, nil
	}
	cpu := cpuTime(ru).Milliseconds()
	var self syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &self) != nil {
		return peakMemoryBytes, &cpu
	}
	return pickPeak(peakMemoryBytes, maxRSSBytes(ru), maxRSSBytes(&self)), &cpu
}

// pickPeak takes the child's ru_maxrss only when it exceeds the daemon's own,
// and never goes below the sampled peak.
func pickPeak(sampled *int64, childMaxRSS, selfMaxRSS int64) *int64 {
	if childMaxRSS <= selfMaxRSS {
		return sampled
	}
	if sampled != nil && *sampled > childMaxRSS {
		return sampled
	}
	return &childMaxRSS
}
