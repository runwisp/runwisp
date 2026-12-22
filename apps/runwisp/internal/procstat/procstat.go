// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package procstat samples the CPU and memory use of running shell runs, one
// process group per run.
//
// It exists because the kernel's own at-exit accounting can't answer "how much
// memory did this run use": Linux folds the parent's RSS high-water mark into a
// child at vfork+exec, so every run's ru_maxrss is floored at the daemon's own
// peak. Per-process VmHWM is not, so the peak comes from sampling while the
// run is alive.
package procstat

import (
	"context"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/crashguard"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// groupStat is one reading of a process group, summed over its live members.
type groupStat struct {
	CPU  time.Duration // cumulative user+system time
	RSS  int64         // current resident bytes
	Peak int64         // per-process high-water marks (VmHWM), or RSS where unknown
}

// reader reads the requested process groups; groups with no live member are
// absent from the result.
type reader func(pgids map[int]struct{}) map[int]groupStat

const (
	// youngFor is how long a run is sampled at fastInterval, so short cron
	// runs still get a memory reading before they exit.
	youngFor     = 2 * time.Second
	slowInterval = time.Second
	// minCPUWindow is the shortest time CPU use is averaged over. Another run's
	// tick can land right after a run starts, and a few ms of startup work over
	// 1ms would read as several cores.
	minCPUWindow = 50 * time.Millisecond
)

// Sampler samples every tracked run from one goroutine, which runs only while
// at least one run is tracked. All methods are safe for concurrent use.
type Sampler struct {
	read  reader
	now   func() time.Time
	fast  time.Duration
	cores int // machine CPU capacity as a share: 100% = all cores busy

	mu      sync.Mutex
	flush   func([]model.UsageChunk)
	runs    map[string]*tracked      // by run ID
	taskCPU map[string]time.Duration // CPU used per task since TaskReadings
	urgent  bool
	running bool
	wake    chan struct{} // Track nudges a loop sleeping at slowInterval
}

type tracked struct {
	task    string
	pgid    int
	started time.Time

	sampled bool
	prevCPU time.Duration
	prevAt  time.Time // started until the first CPU reading
	cpuPct  float64
	rss     int64
	peak    int64
	series  series
}

// New returns a sampler for the current platform. On platforms it cannot
// measure, every run reads as unsampled.
func New() *Sampler {
	return newSampler(platformReader(), time.Now, fastInterval, runtime.NumCPU())
}

func newSampler(read reader, now func() time.Time, fast time.Duration, cores int) *Sampler {
	return &Sampler{read: read, now: now, fast: fast, cores: max(1, cores), runs: make(map[string]*tracked), taskCPU: make(map[string]time.Duration), wake: make(chan struct{}, 1)}
}

// OnFlush sets where each run's history goes to be stored: once per sample, fn
// gets every chunk that has grown by flushEvery buckets, is full, or whose run
// ended, so they can go in one write. Set it before the first Track. fn is
// called with the sampler locked, so that a chunk's versions arrive in order;
// it must hand the chunks off, not store them.
func (s *Sampler) OnFlush(fn func([]model.UsageChunk)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.flush = fn
}

// Track starts sampling the process group pgid for a run. Call stop after the
// process has been reaped; it returns the highest memory reading seen, and
// ok=false when the run was never sampled (it exited within the first tick).
func (s *Sampler) Track(taskName, runID string, pgid int) (stop func() (peakBytes int64, ok bool)) {
	s.mu.Lock()
	now := s.now()
	s.runs[runID] = &tracked{task: taskName, pgid: pgid, started: now, prevAt: now, series: newSeries(runID, now, s.cores)}
	if !s.running {
		s.running = true
		go s.loop()
	} else {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
	s.mu.Unlock()

	return func() (int64, bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		t := s.runs[runID]
		delete(s.runs, runID)
		if t == nil || !t.sampled {
			return 0, false
		}
		var due []model.UsageChunk
		t.series.end(func(c model.UsageChunk) { due = append(due, c) })
		s.store(due)
		return t.peak, true
	}
}

// SetUrgent makes every run's history be stored each time a bucket closes, not
// every flushEvery buckets: while the machine is short of memory, so what led up
// to an OOM kill is kept.
func (s *Sampler) SetUrgent(urgent bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.urgent = urgent
}

// TaskReadings returns, per task, the CPU time its runs used since the last
// call and the memory they hold now. A task appears while it has a run sampled,
// or used CPU since the last call.
func (s *Sampler) TaskReadings() map[string]Reading {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]Reading, len(s.taskCPU))
	for task, cpu := range s.taskCPU {
		out[task] = Reading{CPU: cpu}
	}
	clear(s.taskCPU)
	for _, t := range s.runs {
		if t.sampled {
			r := out[t.task]
			r.RSS += t.rss
			out[t.task] = r
		}
	}
	return out
}

// TaskUsage sums the latest reading of every sampled run per task.
func (s *Sampler) TaskUsage() map[string]model.ResourceUsage {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]model.ResourceUsage)
	for _, t := range s.runs {
		if !t.sampled {
			continue
		}
		u := out[t.task]
		u.CPUPercent = min(100, u.CPUPercent+t.cpuPct)
		u.MemoryBytes += t.rss
		out[t.task] = u
	}
	return out
}

// RunUsage is the latest reading of every sampled run, keyed by run ID.
func (s *Sampler) RunUsage() map[string]model.ResourceUsage {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]model.ResourceUsage)
	for id, t := range s.runs {
		if t.sampled {
			out[id] = model.ResourceUsage{CPUPercent: t.cpuPct, MemoryBytes: t.rss}
		}
	}
	return out
}

// Chunks returns a run's history: what stored has of it, plus what a running
// run has added since. It stops at the first chunk stored doesn't have yet (one
// on its way there), so what it returns only ever grows at the end.
func (s *Sampler) Chunks(ctx context.Context, runID string, stored func(ctx context.Context, runID string) ([]model.UsageChunk, error)) ([]model.UsageChunk, error) {
	// The live chunk first: the other way round, one that filled up in between
	// would be missed.
	s.mu.Lock()
	var live model.UsageChunk
	var isLive bool
	if t := s.runs[runID]; t != nil {
		live, isLive = t.series.chunk()
	}
	s.mu.Unlock()

	chunks, err := stored(ctx, runID)
	if err != nil {
		return nil, err
	}
	if isLive {
		chunks = slices.DeleteFunc(chunks, func(c model.UsageChunk) bool { return c.Seq == live.Seq && len(c.Data) < len(live.Data) })
		if !slices.ContainsFunc(chunks, func(c model.UsageChunk) bool { return c.Seq == live.Seq }) {
			chunks = append(chunks, live)
			slices.SortFunc(chunks, func(a, b model.UsageChunk) int { return a.Seq - b.Seq })
		}
	}
	for i, c := range chunks {
		if c.Seq != i {
			return chunks[:i], nil
		}
	}
	return chunks, nil
}

// loop samples on interval. A Track wake re-evaluates the pending sleep, so a
// new run beside an old one is sampled within fast, not after the slow sleep
// already under way; the deadline only ever moves earlier, so a stream of
// Track calls can't postpone sampling.
func (s *Sampler) loop() {
	defer crashguard.Guard()
	deadline := time.Now().Add(s.interval())
	for {
		timer := time.NewTimer(time.Until(deadline))
		select {
		case <-timer.C:
			if !s.sampleOnce() {
				return
			}
			deadline = time.Now().Add(s.interval())
		case <-s.wake:
			timer.Stop()
			if d := time.Now().Add(s.interval()); d.Before(deadline) {
				deadline = d
			}
		}
	}
}

// interval is fast while any run is young, so a short run is still caught.
func (s *Sampler) interval() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for _, t := range s.runs {
		if now.Sub(t.started) < youngFor {
			return s.fast
		}
	}
	return slowInterval
}

// sampleOnce reads every tracked group and reports whether the loop should
// keep going. The read happens outside the lock so a slow /proc scan or ps
// never blocks Track or the usage reads.
func (s *Sampler) sampleOnce() bool {
	s.mu.Lock()
	if len(s.runs) == 0 {
		s.running = false
		s.mu.Unlock()
		return false
	}
	pgids := make(map[int]struct{}, len(s.runs))
	for _, t := range s.runs {
		pgids[t.pgid] = struct{}{}
	}
	s.mu.Unlock()

	stats := s.read(pgids)
	now := s.now()

	s.mu.Lock()
	defer s.mu.Unlock()
	var due []model.UsageChunk
	collect := func(c model.UsageChunk) { due = append(due, c) }
	for _, t := range s.runs {
		g, ok := stats[t.pgid]
		if !ok {
			continue
		}
		// A process that exits outside its parent's wait takes its CPU time out
		// of the live sum, so the delta can go negative. A window too short to
		// measure is left to the next reading.
		var used time.Duration
		if dt := now.Sub(t.prevAt); dt >= minCPUWindow {
			used = max(0, g.CPU-t.prevCPU)
			t.cpuPct = min(100, float64(used)/(float64(dt)*float64(s.cores))*100)
			t.prevCPU, t.prevAt = g.CPU, now
		}
		s.taskCPU[t.task] += used
		t.sampled = true
		t.series.add(now, now.Sub(t.started), used, g.RSS/1024, collect)
		if s.urgent {
			t.series.store(collect)
		}
		t.rss = g.RSS
		t.peak = max(t.peak, g.Peak, g.RSS)
	}
	s.store(due)
	return true
}

// store hands the chunks due off to be stored; s.mu must be held.
func (s *Sampler) store(due []model.UsageChunk) {
	if len(due) > 0 && s.flush != nil {
		s.flush(due)
	}
}
