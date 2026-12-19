// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"runtime"
	"sync"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// MetricsCollector periodically samples system resource usage into a
// fixed-capacity ring buffer. All methods are safe for concurrent use.
type MetricsCollector struct {
	mu      sync.RWMutex
	samples []model.MetricsSample
	maxSize int
	stop    chan struct{}
	// prev is the sample before, for CPU use between two; only the collector
	// goroutine touches it.
	prev   model.MetricsSample
	prevAt time.Time

	// onSample, when set, is invoked with each freshly collected sample after it
	// lands in the ring. It runs on the collector goroutine, so it must not
	// block; the server uses it to fan the sample out over the event bus. Set
	// before Start (no synchronization with the collector goroutine otherwise).
	onSample func(model.MetricsSample)
	// record, when set, gets each sample after onSample: the machine history.
	// Same rules as onSample.
	record func(model.MetricsSample)
}

// NewMetricsCollector creates a collector that retains up to maxSize samples.
func NewMetricsCollector(maxSize int) *MetricsCollector {
	return &MetricsCollector{
		samples: make([]model.MetricsSample, 0, maxSize),
		maxSize: maxSize,
		stop:    make(chan struct{}),
	}
}

// Start begins periodic collection at the given interval.
// It records an initial sample immediately.
func (mc *MetricsCollector) Start(interval time.Duration) {
	mc.collect()
	go mc.loop(interval)
}

// Stop terminates the collection goroutine.
func (mc *MetricsCollector) Stop() {
	close(mc.stop)
}

// Latest returns the newest sample; ok is false before the first.
func (mc *MetricsCollector) Latest() (s model.MetricsSample, ok bool) {
	mc.mu.RLock()
	defer mc.mu.RUnlock()
	if len(mc.samples) == 0 {
		return s, false
	}
	return mc.samples[len(mc.samples)-1], true
}

// History returns a copy of all collected samples (oldest first).
func (mc *MetricsCollector) History() []model.MetricsSample {
	mc.mu.RLock()
	defer mc.mu.RUnlock()
	out := make([]model.MetricsSample, len(mc.samples))
	copy(out, mc.samples)
	return out
}

// loop collects halfway through each interval of the wall clock (at :02.5,
// :07.5 and so on for 5s), so every 5-second bucket of the machine history gets
// exactly one sample, however the clock was stepped or the host slept.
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

// round1 truncates x to one decimal place, the resolution both the metrics
// ring and /api/system report CPU/memory percentages at.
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

	// Fan out after releasing the lock so a slow subscriber never stalls
	// collection or History readers.
	if mc.onSample != nil {
		mc.onSample(s)
	}
	if mc.record != nil {
		mc.record(s)
	}
}

// measureCPU sets CPU use from the change in host CPU time since the sample
// before, where the platform counts it; elsewhere it adds the estimate up into
// CPUBusy.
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

// populatePlatformStats fills a SystemStats snapshot from the collector's newest
// sample, so /api/system and the metrics history never disagree; latest may be
// nil (no collector), or have none yet, and then one is read here. Platform
// files supply populatePlatformSample.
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

// HostSample reads the host once, the way the metrics collector does (CPU from
// the load average, as for a first sample).
func HostSample() model.MetricsSample {
	var s model.MetricsSample
	populatePlatformSample(&s)
	return s
}

// loadPercent expresses a 1-minute load average as a percentage of the core
// count, capped at 100: what cpuUsage reports.
func loadPercent(load1 float64) float64 {
	return min(load1/float64(runtime.NumCPU())*100, 100)
}

func populateFallbackSample(s *model.MetricsSample) {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	populateFallbackSampleFromMemStats(s, &m)
}

// populateFallbackSampleFromMemStats is the deterministic core of
// populateFallbackSample, split out so tests can pass synthetic MemStats
// instead of racing against the live allocator.
func populateFallbackSampleFromMemStats(s *model.MetricsSample, m *runtime.MemStats) {
	s.MemTotal = m.Sys
	s.MemUsed = m.Alloc
}
