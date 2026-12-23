// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"runtime"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPopulateFallbackSample asserts populateFallbackSampleFromMemStats sets
// MemTotal/MemUsed from the injected runtime.MemStats and leaves CPUUsage /
// MemUsage untouched (these are not observable from MemStats alone, so the
// fallback intentionally skips them).
func TestPopulateFallbackSample(t *testing.T) {
	s := model.MetricsSample{
		CPUUsage: 42.0,
		MemUsage: 17.0,
	}
	m := runtime.MemStats{Sys: 1024, Alloc: 512}
	populateFallbackSampleFromMemStats(&s, &m)

	assert.Equal(t, uint64(1024), s.MemTotal, "MemTotal must come from MemStats.Sys")
	assert.Equal(t, uint64(512), s.MemUsed, "MemUsed must come from MemStats.Alloc")
	assert.InDelta(t, 42.0, s.CPUUsage, 0.001, "CPUUsage must be left untouched by the fallback")
	assert.InDelta(t, 17.0, s.MemUsage, 0.001, "MemUsage must be left untouched by the fallback")
}

// TestPopulateFallbackSample_RealRuntime exercises the wrapper that reads
// real runtime.MemStats — values are non-deterministic, but we can still
// assert MemTotal/MemUsed end up non-zero.
func TestPopulateFallbackSample_RealRuntime(t *testing.T) {
	var s model.MetricsSample
	populateFallbackSample(&s)
	assert.Greater(t, s.MemTotal, uint64(0))
	assert.Greater(t, s.MemUsed, uint64(0))
}

// TestMetricsCollector_HistoryAfterCollect asserts collect() appends a single
// sample and History() returns a snapshot copy.
func TestMetricsCollector_HistoryAfterCollect(t *testing.T) {
	mc := NewMetricsCollector(3)
	mc.collect()
	mc.collect()

	hist := mc.History()
	assert.Len(t, hist, 2)

	// Mutating the returned slice must not affect the collector's storage.
	hist[0] = model.MetricsSample{}
	assert.NotEqual(t, model.MetricsSample{}, mc.History()[0])
}

// TestMetricsCollector_CapsAtMaxSize asserts the ring drops oldest when full.
func TestMetricsCollector_CapsAtMaxSize(t *testing.T) {
	mc := NewMetricsCollector(2)
	for range 5 {
		mc.collect()
	}
	assert.Len(t, mc.History(), 2)
}

// TestMetricsCollector_OnSampleFires asserts each collect() invokes the
// onSample hook with the freshly stored sample — the seam the server uses to
// fan samples out over the event bus.
func TestMetricsCollector_OnSampleFires(t *testing.T) {
	mc := NewMetricsCollector(4)
	var got int
	mc.onSample = func(model.MetricsSample) { got++ }
	mc.collect()
	mc.collect()
	assert.Equal(t, 2, got)
}

// TestBroadcastSample asserts the metrics callback publishes a system event for
// every sample but only emits a config.stale event when staleness flips —
// exactly the behaviour that lets the UI drop its /api/system + /api/daemon
// polling.
func TestBroadcastSample(t *testing.T) {
	bus := events.NewEventBus()
	stale := false
	srv := &Server{
		opts: Options{
			EventBus:       bus,
			ConfigStale:    func() bool { return stale },
			RunUsage:       noUsage,
			RunOutputLines: noOutputLines,
		},
		stats:      newStatsProvider(nil, time.Now()),
		runService: newRunService(nil, nil, nil, nil, bus),
	}
	srv.configStaleLast = srv.opts.ConfigStale() // seed baseline like Start()

	var systemCount, staleCount int
	var lastStale bool
	bus.Subscribe(events.EventSystemSample, func(e events.Event) {
		systemCount++
		s, ok := e.Data.(events.SystemSampleEvent)
		assert.True(t, ok, "system event carries a SystemSampleEvent payload")
		assert.NotEmpty(t, s.Uptime, "uptime is formatted server-side")
	})
	bus.Subscribe(events.EventConfigStale, func(e events.Event) {
		staleCount++
		if cs, ok := e.Data.(events.ConfigStaleEvent); ok {
			lastStale = cs.Stale
		}
	})

	srv.broadcastSample(model.MetricsSample{CPUUsage: 10})
	srv.broadcastSample(model.MetricsSample{CPUUsage: 20})
	assert.Equal(t, 2, systemCount, "every sample publishes a system event")
	assert.Equal(t, 0, staleCount, "no config event while staleness is unchanged")

	stale = true
	srv.broadcastSample(model.MetricsSample{CPUUsage: 30})
	assert.Equal(t, 1, staleCount, "a flip publishes exactly one config event")
	assert.True(t, lastStale)

	srv.broadcastSample(model.MetricsSample{CPUUsage: 40})
	assert.Equal(t, 1, staleCount, "no further event while staleness stays true")

	stale = false
	srv.broadcastSample(model.MetricsSample{CPUUsage: 50})
	assert.Equal(t, 2, staleCount, "flipping back publishes again")
	assert.False(t, lastStale)
}

// The system event carries live usage and printed lines per run, so a run's
// detail header can show its own CPU and memory rather than its task's total,
// and the TUI run list its output so far.
func TestBroadcastSample_CarriesRunUsage(t *testing.T) {
	bus := events.NewEventBus()
	runs := map[string]model.ResourceUsage{"run1": {CPUPercent: 12, MemoryBytes: 48 << 20}}
	lines := map[string]int64{"run1": 3}
	srv := &Server{
		opts: Options{
			EventBus:       bus,
			RunUsage:       func() map[string]model.ResourceUsage { return runs },
			RunOutputLines: func() map[string]int64 { return lines },
			ConfigStale:    neverStale,
		},
		stats:      newStatsProvider(nil, time.Now()),
		runService: newRunService(nil, nil, nil, nil, bus),
	}
	var got events.SystemSampleEvent
	bus.Subscribe(events.EventSystemSample, func(e events.Event) {
		if s, ok := e.Data.(events.SystemSampleEvent); ok {
			got = s
		}
	})
	srv.broadcastSample(model.MetricsSample{})
	assert.Equal(t, runs, got.Runs)
	assert.Equal(t, lines, got.OutputLines)
}

func TestMetricsCollector_MeasuresCPUBetweenSamples(t *testing.T) {
	now := time.Now()
	mc := NewMetricsCollector(4)
	s := model.MetricsSample{CPUUsage: 50, CPUBusy: 10 * time.Second, CPUTotal: 40 * time.Second}
	mc.measureCPU(&s, now)
	assert.Equal(t, 50.0, s.CPUUsage, "the first sample keeps the load estimate")
	s = model.MetricsSample{CPUUsage: 50, CPUBusy: 15 * time.Second, CPUTotal: 60 * time.Second}
	mc.measureCPU(&s, now.Add(5*time.Second))
	assert.Equal(t, 25.0, s.CPUUsage, "5s busy out of 20s of CPU time")

	s = model.MetricsSample{CPUUsage: 50, CPUBusy: 14 * time.Second, CPUTotal: 80 * time.Second}
	mc.measureCPU(&s, now.Add(10*time.Second))
	assert.Equal(t, 0.0, s.CPUUsage, "a busy counter that fell is not negative CPU")

	// No CPU counters (macOS): the estimate adds up into a busy time.
	mc = NewMetricsCollector(4)
	s = model.MetricsSample{CPUUsage: 50}
	mc.measureCPU(&s, now)
	s = model.MetricsSample{CPUUsage: 50}
	mc.measureCPU(&s, now.Add(2*time.Second))
	assert.Equal(t, time.Duration(runtime.NumCPU())*time.Second, s.CPUBusy)
}

func TestGetUsageHistoryRejectsABackwardRange(t *testing.T) {
	srv := &Server{opts: Options{UsageHistory: noUsageHistory}}
	now := time.Now()
	_, err := srv.humaGetUsageHistory(t.Context(), &UsageHistoryInput{Since: now, Until: now.Add(-time.Hour)})
	require.Error(t, err)
	_, err = srv.humaGetUsageHistory(t.Context(), &UsageHistoryInput{Since: now.Add(-40 * 24 * time.Hour), Until: now})
	require.Error(t, err)
	out, err := srv.humaGetUsageHistory(t.Context(), &UsageHistoryInput{})
	require.NoError(t, err)
	assert.NotNil(t, out.Body.Times)
}
