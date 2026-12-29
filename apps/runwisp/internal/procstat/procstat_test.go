// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package procstat

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil/fakeclock"
)

// fakeReader serves whatever the test last put in stats.
// The sampler's background loop reads concurrently with the test, hence the lock.
type fakeReader struct {
	mu    sync.Mutex
	stats map[int]groupStat
}

func (f *fakeReader) read(map[int]int64) map[int]groupStat {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stats
}

func (f *fakeReader) set(m map[int]groupStat) {
	f.mu.Lock()
	f.stats = m
	f.mu.Unlock()
}

// newTestSampler parks the background loop on a long sleep so the test drives
// every sample by hand.
func newTestSampler(clk *fakeclock.Clock) (*Sampler, *fakeReader) {
	fr := &fakeReader{}
	return newSampler(fr.read, clk.Now, time.Hour, 1), fr
}

func TestSamplerCPUIsAShareOfTheWholeMachine(t *testing.T) {
	clk := fakeclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	fr := &fakeReader{}
	s := newSampler(fr.read, clk.Now, time.Hour, 4)
	rec := newRecorder(t)
	s.OnFlush(rec.flush)
	stop := s.Track("backup", "run1", 100)

	// One core busy for 2s on a four-core machine.
	clk.Advance(2 * time.Second)
	fr.set(map[int]groupStat{100: {CPU: time.Second, RSS: 50 << 20}})
	require.True(t, s.sampleOnce())
	assert.Equal(t, 12.5, s.TaskUsage()["backup"].CPUPercent)

	// The same run now uses two cores for the next 2s.
	clk.Advance(2 * time.Second)
	fr.set(map[int]groupStat{100: {CPU: 5 * time.Second, RSS: 50 << 20}})
	s.sampleOnce()
	assert.Equal(t, 50.0, s.TaskUsage()["backup"].CPUPercent)

	stop(0)
	chunks, err := s.Chunks(t.Context(), "run1", rec.stored)
	require.NoError(t, err)
	points := decodeAll(t, chunks)
	require.NotEmpty(t, points)
	assert.Equal(t, 12.5, points[0].CPUPercent)
}

func TestSamplerCPUPercentAndPeak(t *testing.T) {
	clk := fakeclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	s, fr := newTestSampler(clk)
	stop := s.Track("backup", "run1", 100)

	clk.Advance(2 * time.Second)
	fr.set(map[int]groupStat{100: {CPU: time.Second, RSS: 50 << 20, Peak: 80 << 20}})
	require.True(t, s.sampleOnce())
	// The first reading covers the time since the run started.
	assert.Equal(t, map[string]model.ResourceUsage{"backup": {CPUPercent: 50, MemoryBytes: 50 << 20}}, s.TaskUsage())

	clk.Advance(2 * time.Second)
	fr.set(map[int]groupStat{100: {CPU: 3 * time.Second, RSS: 10 << 20, Peak: 10 << 20}})
	s.sampleOnce()
	assert.Equal(t, map[string]model.ResourceUsage{"backup": {CPUPercent: 100, MemoryBytes: 10 << 20}}, s.TaskUsage())

	totals := stop(0)
	assert.True(t, totals.Sampled)
	assert.Equal(t, int64(80<<20), totals.PeakBytes, "peak survives usage dropping")
	assert.Empty(t, s.TaskUsage())
	assert.False(t, s.sampleOnce(), "loop exits once nothing is tracked")
}

func TestSamplerSumsRunsPerTask(t *testing.T) {
	clk := fakeclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	s, fr := newTestSampler(clk)
	s.Track("web", "a", 1)
	s.Track("web", "b", 2)
	s.Track("idle", "c", 3)
	fr.set(map[int]groupStat{1: {RSS: 1}, 2: {RSS: 2}})
	s.sampleOnce()
	assert.Equal(t, map[string]model.ResourceUsage{"web": {MemoryBytes: 3}}, s.TaskUsage(),
		"a run with no live process is left out")
	assert.Equal(t, map[string]model.ResourceUsage{"a": {MemoryBytes: 1}, "b": {MemoryBytes: 2}}, s.RunUsage())
}

func TestSamplerUnsampledRunHasNoPeak(t *testing.T) {
	clk := fakeclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	s, _ := newTestSampler(clk)
	totals := s.Track("t", "r", 1)(0)
	assert.False(t, totals.Sampled)
}

func TestSamplerIntervalIsFastForYoungRuns(t *testing.T) {
	clk := fakeclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	s := newSampler(func(map[int]int64) map[int]groupStat { return nil }, clk.Now, 100*time.Millisecond, 1)
	s.Track("t", "r", 1)
	assert.Equal(t, 100*time.Millisecond, s.interval())
	clk.Advance(youngFor)
	assert.Equal(t, slowInterval, s.interval())
}

func TestSamplerFastIntervalGrowsWithItsCost(t *testing.T) {
	clk := fakeclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	cost := 7 * time.Millisecond
	s := newSampler(func(map[int]int64) map[int]groupStat { clk.Advance(cost); return nil }, clk.Now, 100*time.Millisecond, 1)
	s.running = true // no background loop
	s.Track("t", "r", 1)
	s.sampleOnce()
	assert.Equal(t, 140*time.Millisecond, s.interval())
	cost = time.Second / 2
	s.sampleOnce()
	assert.Equal(t, maxFast, s.interval())
}

func TestSamplerSamplesNewRunBesideOldOneWithinFastInterval(t *testing.T) {
	clk := fakeclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	stats := map[int]groupStat{1: {RSS: 1}, 2: {RSS: 2}}
	s := newSampler(func(map[int]int64) map[int]groupStat { return stats }, clk.Now, 20*time.Millisecond, 1)
	defer s.Track("svc", "old", 1)(0)
	clk.Advance(youngFor)
	// Let the loop settle into its slow sleep now that "old" is no longer young.
	time.Sleep(100 * time.Millisecond)

	defer s.Track("cron", "new", 2)(0)
	assert.Eventually(t, func() bool { _, ok := s.RunUsage()["new"]; return ok },
		500*time.Millisecond, 5*time.Millisecond, "a new run waited out the slow interval")
}

func TestParsePS(t *testing.T) {
	out := []byte(`  100   1  100  2048  0:01.50
  101 100  101  1024  1:00:00.00
  200   1  200  4096  0:00.00
 junk line here please
`)
	got := parsePS(out, map[int]int64{100: 0})
	require.ElementsMatch(t, []int{100, 101}, got[100].Pids, "101 left the group but is still the run's")
	assert.Equal(t, map[int]groupStat{100: {
		Pids: got[100].Pids,
		Held: 3 << 20,
		CPU:  time.Hour + 1500*time.Millisecond,
		RSS:  3 << 20,
		Peak: 3 << 20,
	}}, got)
}

func TestParsePSTime(t *testing.T) {
	cases := map[string]time.Duration{
		"0:00.05":    50 * time.Millisecond,
		"12:34":      12*time.Minute + 34*time.Second,
		"01:02:03":   time.Hour + 2*time.Minute + 3*time.Second,
		"2-01:00:00": 49 * time.Hour,
		"1:02:03.50": time.Hour + 2*time.Minute + 3500*time.Millisecond,
	}
	for in, want := range cases {
		got, err := parsePSTime(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	_, err := parsePSTime("x:00")
	assert.Error(t, err)
}

func TestSamplerLimitMemory(t *testing.T) {
	clk := fakeclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	s, fr := newTestSampler(clk)
	s.Track("hog", "run1", 100)
	killed := 0
	s.LimitMemory("run1", 100, func(pids []int) {
		assert.Equal(t, []int{7}, pids)
		killed++
	})

	fr.set(map[int]groupStat{100: {RSS: 500, Held: 100, Pids: []int{7}}})
	s.sampleOnce()
	assert.Zero(t, killed, "at the limit is not over it")
	fr.set(map[int]groupStat{100: {RSS: 101, Held: 101, Pids: []int{7}}})
	s.sampleOnce()
	s.sampleOnce()
	assert.Equal(t, 2, killed, "again while it is over, for a process started meanwhile")
}

// simulate has a run grow by rate(age) bytes a second until it is over the limit. It
// returns how far over it was found, and how many samples that took.
func simulate(t *testing.T, limit float64, rate func(age time.Duration) float64) (over float64, samples int) {
	t.Helper()
	clk := fakeclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	fr := &fakeReader{}
	s := newSampler(fr.read, clk.Now, 100*time.Millisecond, 1)
	s.running = true // no background loop
	s.Track("hog", "run1", 1)
	killed := false
	s.LimitMemory("run1", int64(limit), func([]int) { killed = true })
	var held float64
	for age := time.Duration(0); !killed && age < time.Minute; samples++ {
		d := s.interval()
		for range d / time.Millisecond {
			age += time.Millisecond
			held += rate(age) / 1000
		}
		clk.Advance(d)
		fr.set(map[int]groupStat{1: {Held: int64(held)}})
		s.sampleOnce()
	}
	return held - limit, samples
}

func TestSamplerClosesInOnTheLimit(t *testing.T) {
	const mb = 1 << 20
	over, samples := simulate(t, 200*mb, func(time.Duration) float64 { return 1000 * mb })
	assert.Positive(t, over)
	assert.Less(t, over, 5.0*mb, "a fifth of a second to the limit")
	assert.Less(t, samples, 40)

	over, samples = simulate(t, 200*mb, func(time.Duration) float64 { return 10 * mb })
	assert.Positive(t, over)
	assert.Less(t, over, 1.0*mb)
	assert.Less(t, samples, 300, "20 s to the limit")

	_, samples = simulate(t, 200*mb, func(age time.Duration) float64 {
		if age < 199*time.Millisecond {
			return 1000 * mb
		}
		return 0
	})
	assert.Less(t, samples, 700, "a run that stays just under its limit is left alone for longer again")
}

// A task is charged for its runs in full: what the kernel counted past the last
// sample, and the memory held up to the end.
func TestSamplerTaskReadingsCountWholeRuns(t *testing.T) {
	clk := fakeclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	s, fr := newTestSampler(clk)
	stop := s.Track("backup", "a", 1)
	clk.Advance(2 * time.Second)
	fr.set(map[int]groupStat{1: {CPU: time.Second, RSS: 10 << 10, Peak: 30 << 10}})
	s.sampleOnce()
	clk.Advance(time.Second)
	assert.Equal(t, RunTotals{PeakBytes: 30 << 10, KiBSeconds: 30, Sampled: true}, stop(1500*time.Millisecond))
	s.Track("backup", "b", 2)(200 * time.Millisecond)

	assert.Equal(t, map[string]Reading{"backup": {
		CPU: time.Second, LateCPU: 700 * time.Millisecond, KiBSeconds: 30, Peak: 30 << 10, Runs: 2,
	}}, s.TaskReadings())
	assert.Empty(t, s.TaskReadings())
}
