// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"syscall"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

func (res *ExecuteResult) setUsage(task *model.Task, ru *syscall.Rusage, sampledPeak int64, sampled bool) {
	res.PeakMemoryBytes, res.CPUTimeMs = runUsage(ru, sampledPeak, sampled)
	// It grew past the limit, however little of that the samples saw.
	if res.KillReason == model.ReasonOutOfMemory {
		res.PeakMemoryBytes = new(max(task.MaxMemoryValue(), model.OrDefault(res.PeakMemoryBytes, 0)))
	}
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
	cpu := (time.Duration(ru.Utime.Nano()) + time.Duration(ru.Stime.Nano())).Milliseconds()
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
