// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"runtime"
	"sync"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// MetricsCollector samples resource use into a fixed-size ring. Safe for
// concurrent use.
type MetricsCollector struct {
	mu      sync.RWMutex
	samples []model.MetricsSample
	maxSize int
	stop    chan struct{}
	// prev is the last sample; only the collector goroutine touches it.
	prev   model.MetricsSample
	prevAt time.Time

	// onSample gets each sample once it is in the ring. It runs on the collector
	// goroutine, so it must not block, and must be set before Start.
	onSample func(model.MetricsSample)
	// record gets each sample after onSample, for the machine history. Same
	// rules.
	record func(model.MetricsSample)
}

func NewMetricsCollector(maxSize int) *MetricsCollector {
	return &MetricsCollector{
		samples: make([]model.MetricsSample, 0, maxSize),
		maxSize: maxSize,
		stop:    make(chan struct{}),
	}
}

// Start takes the first sample at once.
func (mc *MetricsCollector) Start(interval time.Duration) {
	mc.collect()
	go mc.loop(interval)
}

func (mc *MetricsCollector) Stop() {
	close(mc.stop)
}

// Latest's ok is false before the first sample.
func (mc *MetricsCollector) Latest() (s model.MetricsSample, ok bool) {
	mc.mu.RLock()
	defer mc.mu.RUnlock()
	if len(mc.samples) == 0 {
		return s, false
	}
	return mc.samples[len(mc.samples)-1], true
}

// History is a copy, oldest first.
func (mc *MetricsCollector) History() []model.MetricsSample {
	mc.mu.RLock()
	defer mc.mu.RUnlock()
	out := make([]model.MetricsSample, len(mc.samples))
	copy(out, mc.samples)
	return out
}

// loop samples halfway through each wall-clock interval (:02.5, :07.5 for 5s), so
// every 5-second bucket of the machine history gets exactly one sample, however
// the clock was stepped or the host slept.
func (mc *MetricsCollector) loop(interval time.Duration) {
	for {
		now := time.Now()
		next := now.Truncate(interval).Add(interval / 2)
		if !next.After(now) {
			next = next.Add(interval)
		}
		timer := time.NewTimer(time.Until(next))
		select {
		case <-timer.C:
			mc.collect()
		case <-mc.stop:
			timer.Stop()
			return
		}
	}
}

// round1 truncates x to one decimal place.
func round1(x float64) float64 {
	return float64(int(x*10)) / 10
}

func (mc *MetricsCollector) collect() {
	now := time.Now()
	s := model.MetricsSample{Timestamp: now.Unix()}
	populatePlatformSample(&s)
	mc.measureCPU(&s, now)
	s.CPUUsage = round1(s.CPUUsage)
	s.MemUsage = round1(s.MemUsage)

	mc.mu.Lock()
	mc.samples = append(mc.samples, s)
	if len(mc.samples) > mc.maxSize {
		mc.samples = mc.samples[len(mc.samples)-mc.maxSize:]
	}
	mc.mu.Unlock()

	// After releasing the lock, so a slow subscriber can't stall readers.
	if mc.onSample != nil {
		mc.onSample(s)
	}
	if mc.record != nil {
		mc.record(s)
	}
}

// measureCPU takes CPU use from the host's CPU time since the last sample, where
// the platform counts it. Elsewhere it adds the estimate up into CPUBusy.
func (mc *MetricsCollector) measureCPU(s *model.MetricsSample, now time.Time) {
	prev, prevAt := mc.prev, mc.prevAt
	switch {
	case s.CPUTotal > prev.CPUTotal && prev.CPUTotal > 0:
		s.CPUUsage = max(0, min(100, float64(s.CPUBusy-prev.CPUBusy)/float64(s.CPUTotal-prev.CPUTotal)*100))
	case s.CPUTotal == 0 && !prevAt.IsZero():
		s.CPUBusy = prev.CPUBusy + time.Duration(s.CPUUsage/100*float64(runtime.NumCPU())*float64(now.Sub(prevAt)))
	}
	mc.prev, mc.prevAt = *s, now
}

// populatePlatformStats uses the collector's newest sample, so /api/system and the
// history agree. Without one (latest is nil or empty) it reads the host now.
func populatePlatformStats(stats *model.SystemStats, latest func() (model.MetricsSample, bool)) {
	var s model.MetricsSample
	ok := false
	if latest != nil {
		s, ok = latest()
	}
	if !ok {
		populatePlatformSample(&s)
	}
	stats.MemTotal = s.MemTotal
	stats.MemUsed = s.MemUsed
	stats.MemUsage = s.MemUsage
	stats.CPUUsage = s.CPUUsage
	stats.Load1 = s.Load1
	stats.HostMetrics = s.HostMetrics
}

// HostSample reads the host once, with CPU from the load average as for a first
// sample.
func HostSample() model.MetricsSample {
	var s model.MetricsSample
	populatePlatformSample(&s)
	return s
}

// loadPercent is a 1-minute load average as a share of all cores, at most 100.
func loadPercent(load1 float64) float64 {
	return min(load1/float64(runtime.NumCPU())*100, 100)
}

func populateFallbackSample(s *model.MetricsSample) {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	populateFallbackSampleFromMemStats(s, &m)
}

// populateFallbackSampleFromMemStats is split out so tests can pass their own
// MemStats.
func populateFallbackSampleFromMemStats(s *model.MetricsSample, m *runtime.MemStats) {
	s.MemTotal = m.Sys
	s.MemUsed = m.Alloc
}
