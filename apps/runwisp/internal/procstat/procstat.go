// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package procstat samples the CPU and memory use of running shell runs. A run is
// its process group plus what its members started in groups of their own. The
// kernel's at-exit accounting can't give a run's peak memory: on Linux a child's
// ru_maxrss starts at its parent's, so every run would read at least the daemon's
// own peak.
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

type groupStat struct {
	CPU  time.Duration // cumulative user+system time
	RSS  int64         // current resident bytes
	Peak int64         // per-process high-water marks (VmHWM), or RSS where unknown
	// Held is what a memory limit counts: without file pages, which the kernel drops
	// when it needs the room, but with swap. RSS where unknown.
	Held int64
	Pids []int
}

// reader reads the requested process groups, given with their memory limits (0 is
// none). Groups with no live member are absent from the result. Only a group over
// its limit has its Held measured exactly; otherwise it may be too high, because
// memory that processes share counts for each of them.
type reader func(limits map[int]int64) map[int]groupStat

// procStat is one process's reading. Its CPU time also covers the children it has
// waited for, where known, so a group's total doesn't drop when a short-lived child
// exits.
type procStat struct {
	ppid, pgrp  int
	own, reaped time.Duration
	rss         int64
}

// groupOf returns the requested group a process belongs to: its own, or the one of
// its nearest ancestor in any. timeout(1), for one, puts its command in a new group.
func groupOf(pid int, procs map[int]procStat, limits map[int]int64) (pgid int, ok bool) {
	for range len(procs) { // a scan isn't atomic, so parents could form a loop
		p, ok := procs[pid]
		if !ok {
			break
		}
		if _, ok := limits[p.pgrp]; ok {
			return p.pgrp, true
		}
		pid = p.ppid
	}
	return 0, false
}

const (
	// youngFor is how long a run is sampled at fastInterval, so a short run still
	// gets a memory reading.
	youngFor     = 2 * time.Second
	slowInterval = time.Second
	// minCPUWindow is the shortest time CPU use is averaged over. A few ms of
	// startup work over 1ms would read as several cores.
	minCPUWindow = 50 * time.Millisecond
	// fastShare keeps slow reads, like those of a run with thousands of processes, to
	// 1/20 of a core. Up to maxFast, because a busy machine, where reads take long, is
	// also where a run over its memory limit has to be found soon. One that is about to
	// hit it may take urgentShare, 1/5.
	fastShare   = 20
	maxFast     = 250 * time.Millisecond
	urgentShare = 5
	// minGap is the shortest time between two readings of a run near its memory limit.
	minGap = time.Millisecond
	// firstGap is the wait for the first one, when its growth isn't known yet.
	firstGap = 5 * time.Millisecond
)

// Sampler samples every tracked run from one goroutine, which runs only while there
// is one. All methods are safe for concurrent use.
type Sampler struct {
	read  reader
	now   func() time.Time
	fast  time.Duration
	cores int // machine CPU capacity as a share: 100% = all cores busy

	mu      sync.Mutex
	flush   func([]model.UsageChunk)
	runs    map[string]*tracked // by run ID
	tasks   map[string]Reading  // what each task used since TaskReadings; RSS unset
	urgent  bool
	running bool
	cost    time.Duration // of the last read
	wake    chan struct{} // see nudge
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

	cpu    time.Duration // sampled so far
	kibSec float64       // memory held × seconds, up to memAt
	memAt  time.Time

	limit  int64 // bytes; 0 is none
	over   func(pids []int)
	held   int64 // at heldAt
	heldAt time.Time
	gap    time.Duration // until the next reading
}

// aim sets when to look at a limited run again: halfway to when it hits its limit, at
// the rate it grew since the last reading. So the readings close in on the limit, and
// a run is found at most a few ms after it is over. While it doesn't grow, each gap is
// twice the last one, up to longest.
func (t *tracked) aim(now time.Time, held int64, longest time.Duration) {
	if t.limit <= 0 {
		return
	}
	next := 2 * t.gap
	if grown, room := held-t.held, t.limit-held; grown > 0 && room > 0 {
		next = min(next, time.Duration(float64(now.Sub(t.heldAt))*float64(room)/float64(grown)/2))
	}
	t.held, t.heldAt = held, now
	t.gap = min(max(next, minGap), longest)
}

// New returns a sampler for the current platform. Where it can't measure, every run
// reads as unsampled.
func New() *Sampler {
	return newSampler(platformReader(), time.Now, fastInterval, runtime.NumCPU())
}

func newSampler(read reader, now func() time.Time, fast time.Duration, cores int) *Sampler {
	return &Sampler{read: read, now: now, fast: fast, cores: max(1, cores), runs: make(map[string]*tracked), tasks: make(map[string]Reading), wake: make(chan struct{}, 1)}
}

// OnFlush sets where run histories go to be stored. Once per sample, fn gets every
// chunk that has grown by flushEvery buckets, is full, or whose run ended. Set it
// before the first Track. fn is called with the sampler locked, so versions arrive
// in order; it must hand the chunks off, not store them.
func (s *Sampler) OnFlush(fn func([]model.UsageChunk)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.flush = fn
}

// RunTotals is what the samples of a run add up to. Sampled is false when it exited
// before the first one.
type RunTotals struct {
	PeakBytes  int64
	KiBSeconds int64 // memory held × time
	Sampled    bool
}

// Track starts sampling a run's process group. Call stop after the process has been
// reaped, with the CPU time the kernel says it used (0 if unknown): what it used
// between samples is added to its task.
func (s *Sampler) Track(taskName, runID string, pgid int) (stop func(cpu time.Duration) RunTotals) {
	s.mu.Lock()
	now := s.now()
	s.runs[runID] = &tracked{task: taskName, pgid: pgid, started: now, prevAt: now, memAt: now, series: newSeries(runID, now, s.cores)}
	if !s.running {
		s.running = true
		go s.loop()
	} else {
		s.nudge()
	}
	s.mu.Unlock()

	return func(cpu time.Duration) RunTotals {
		s.mu.Lock()
		defer s.mu.Unlock()
		t := s.runs[runID]
		delete(s.runs, runID)
		if t == nil {
			return RunTotals{}
		}
		now := s.now()
		used := s.tasks[t.task]
		used.Runs++
		used.LateCPU += max(0, cpu-t.cpu)
		used.KiBSeconds += t.hold(now)
		if now.Sub(t.started) < time.Minute {
			used.Peak = max(used.Peak, t.peak) // may have come between samples
		}
		s.tasks[t.task] = used
		if !t.sampled {
			return RunTotals{}
		}
		var due []model.UsageChunk
		t.series.end(func(c model.UsageChunk) { due = append(due, c) })
		s.store(due)
		return RunTotals{PeakBytes: t.peak, KiBSeconds: int64(t.kibSec), Sampled: true}
	}
}

// hold counts the memory held since the last call and returns it in KiB × seconds.
func (t *tracked) hold(now time.Time) float64 {
	held := float64(t.rss) / 1024 * max(0, now.Sub(t.memAt).Seconds())
	t.kibSec += held
	t.memAt = now
	return held
}

// nudge has the loop work out its next deadline again.
func (s *Sampler) nudge() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// LimitMemory calls over with a tracked run's processes each time a sample finds
// them holding more than limit bytes. The run is sampled at least at the fast interval
// for as long as it lives, and more often while it is about to hit the limit.
func (s *Sampler) LimitMemory(runID string, limit int64, over func(pids []int)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.runs[runID]; t != nil {
		t.limit, t.over, t.gap, t.heldAt = limit, over, min(firstGap, s.fast), t.started
		s.nudge()
	}
}

// SetUrgent stores every run's history each time a bucket closes: while the machine
// is short of memory, so what led up to an OOM kill is kept.
func (s *Sampler) SetUrgent(urgent bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.urgent = urgent
}

// TaskReadings returns what each task used since the last call and the memory it
// holds now. A task appears while it has a sampled run, or when one ended since the
// last call.
func (s *Sampler) TaskReadings() map[string]Reading {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.tasks
	s.tasks = make(map[string]Reading, len(out))
	for _, t := range s.runs {
		if t.sampled {
			r := out[t.task]
			r.RSS += t.rss
			out[t.task] = r
		}
	}
	return out
}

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

// Chunks returns a run's history: what is stored plus what a running run has added
// since. It stops at the first chunk still on its way to storage, so the result
// only ever grows at the end.
func (s *Sampler) Chunks(ctx context.Context, runID string, stored func(ctx context.Context, runID string) ([]model.UsageChunk, error)) ([]model.UsageChunk, error) {
	// Live chunk first, or one that filled up in between would be missed.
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

// loop samples on interval. A Track wake re-evaluates the sleep, so a new run is
// sampled within the fast interval. The deadline only moves earlier, so a stream of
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

func (s *Sampler) interval() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	now, d := s.now(), slowInterval
	for _, t := range s.runs {
		if now.Sub(t.started) < youngFor {
			d = min(d, s.affordable())
		}
		if t.limit > 0 {
			d = min(d, max(t.gap, s.cost*urgentShare))
		}
	}
	return d
}

// affordable is the fast interval, longer where reads are slow; s.mu must be held.
func (s *Sampler) affordable() time.Duration {
	return max(s.fast, min(s.cost*fastShare, maxFast))
}

// sampleOnce reads every tracked group and reports whether the loop should keep
// going. It reads outside the lock, so a slow /proc scan or ps never blocks Track.
func (s *Sampler) sampleOnce() bool {
	s.mu.Lock()
	if len(s.runs) == 0 {
		s.running = false
		s.mu.Unlock()
		return false
	}
	limits := make(map[int]int64, len(s.runs))
	for _, t := range s.runs {
		limits[t.pgid] = t.limit
	}
	s.mu.Unlock()

	readAt := s.now()
	stats := s.read(limits)
	now := s.now()

	var over []func()
	defer func() {
		for _, fn := range over {
			fn()
		}
	}()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cost = now.Sub(readAt)
	var due []model.UsageChunk
	collect := func(c model.UsageChunk) { due = append(due, c) }
	held := make(map[string]int64, len(s.runs))
	for _, t := range s.runs {
		g, ok := stats[t.pgid]
		if !ok {
			continue
		}
		// The delta can go negative: a process that exits outside its parent's wait
		// takes its CPU time out of the live sum. A window too short to measure is
		// left to the next reading.
		var used time.Duration
		if dt := now.Sub(t.prevAt); dt >= minCPUWindow {
			used = max(0, g.CPU-t.prevCPU)
			t.cpuPct = min(100, float64(used)/(float64(dt)*float64(s.cores))*100)
			t.prevCPU, t.prevAt = g.CPU, now
		}
		t.sampled, t.rss = true, g.RSS
		t.cpu += used
		held[t.task] += g.RSS
		r := s.tasks[t.task]
		r.CPU += used
		r.KiBSeconds += t.hold(now)
		s.tasks[t.task] = r
		t.series.add(now, now.Sub(t.started), used, g.RSS/1024, collect)
		if s.urgent {
			t.series.store(collect)
		}
		t.peak = max(t.peak, g.Peak, g.RSS)
		t.aim(now, g.Held, s.affordable())
		if t.limit > 0 && g.Held > t.limit {
			over = append(over, func() { t.over(g.Pids) })
		}
	}
	for task, rss := range held {
		r := s.tasks[task]
		r.Peak = max(r.Peak, rss)
		s.tasks[task] = r
	}
	s.store(due)
	return true
}

// store hands off the chunks due; s.mu must be held.
func (s *Sampler) store(due []model.UsageChunk) {
	if len(due) > 0 && s.flush != nil {
		s.flush(due)
	}
}
