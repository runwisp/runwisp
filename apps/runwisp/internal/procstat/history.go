// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package procstat

import (
	"cmp"
	"context"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// The machine history: CPU and memory of the whole machine, of RunWisp itself
// and of each task, in the same chunks as a run's history but with buckets of
// fixed lengths. Every series is kept at each length of tiers at once, each for
// as long as the range it is shown for, so every range has about as many
// buckets as a chart has pixels.
const (
	HostSeries = "host"
	SelfSeries = "runwisp"
	taskPrefix = "task:"

	// historyFlushEvery is how often the stored lengths are written.
	historyFlushEvery = 10 * time.Minute
	// While the machine is short of memory (Machine.Pressure, or strainMemory of
	// it in use where the kernel doesn't say), every closed bucket is written
	// right away, the in-memory length too, and for urgentFor after so a reading
	// hovering at the line doesn't flap: an OOM kill then loses seconds, not
	// minutes. A busy CPU kills nothing, and a task that pegs it every few
	// minutes would keep the writes going for good.
	strainMemory = 0.9
	urgentFor    = time.Minute
	// A task that stopped reading is forgotten once its longest bucket closed.
	forgetAfter = 31 * time.Minute
	// maxCells is about how many buckets Read returns.
	maxCells = 720
)

// tier is one bucket length: kept for keep, and a chunk never runs over a
// multiple of span, so storage knows how far back a chunk can reach.
type tier struct {
	interval, keep, span time.Duration
	memory               bool // stored only while strained
}

var tiers = []tier{
	{interval: 5 * time.Second, keep: time.Hour, span: 15 * time.Minute, memory: true},
	{interval: 15 * time.Second, keep: 24 * time.Hour, span: 4 * time.Hour},
	{interval: 30 * time.Second, keep: 72 * time.Hour, span: 8 * time.Hour},
	{interval: 15 * time.Minute, keep: 7 * 24 * time.Hour, span: 48 * time.Hour},
	{interval: 30 * time.Minute, keep: 30 * 24 * time.Hour, span: 120 * time.Hour},
}

// Reading is one reading of a series: the CPU time used since the reading
// before, and the memory held now, in bytes.
type Reading struct {
	CPU time.Duration
	RSS int64
}

// Machine is one reading of the whole machine. CPU is its busy time across all
// cores since some fixed point, so only differences count; CPUTotal, where the
// system counts it, is all of its CPU time, idle included, since that point.
type Machine struct {
	CPU         time.Duration
	CPUTotal    time.Duration
	Memory      int64
	MemoryTotal int64
	Cores       int
	// Pressure is the kernel's word on whether processes stall waiting for
	// memory; nil where it has none. A machine that sits at 95% in use
	// without stalling isn't about to kill anything.
	Pressure *bool
}

type chunkID struct {
	series  string
	startMs int64
	seq     int
	tier    int
}

// History records the machine history. Record is called on every reading;
// its writes go to the flush function given to NewHistory. All methods are safe
// for concurrent use.
type History struct {
	flush func(model.UsageHistoryWrite)

	mu       sync.Mutex
	series   map[string][]series // by series key, one per tier
	lastSeen map[string]time.Time
	recent   map[chunkID]model.UsageChunk // tiers[0]'s chunks of the last hour
	pending  map[chunkID]model.UsageChunk
	urgent   bool
	ended    bool

	started              bool
	boot                 int // Seq of every chunk this History writes
	prevHost, prevSelf   time.Duration
	prevTotal            time.Duration
	lastAt               time.Time
	nextFlush, urgentTil time.Time
	cores                int
	memoryTotal          int64
}

// NewHistory returns a History that hands what it writes to flush. flush is
// called with the History locked, so writes arrive in order; it must hand the
// write off, not store it.
func NewHistory(flush func(model.UsageHistoryWrite)) *History {
	return &History{
		flush:    flush,
		series:   make(map[string][]series),
		lastSeen: make(map[string]time.Time),
		recent:   make(map[chunkID]model.UsageChunk),
		pending:  make(map[chunkID]model.UsageChunk),
	}
}

// Record takes one reading: the machine, RunWisp's own process (its CPU is
// cumulative, like the machine's) and each task. It reports whether the machine
// is strained, so the run histories can be written right away too.
func (h *History) Record(now time.Time, m Machine, self Reading, tasks map[string]Reading) (urgent bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ended {
		return false
	}
	h.cores, h.memoryTotal = max(1, m.Cores), m.MemoryTotal
	if !h.started {
		h.started, h.boot = true, int(now.UnixMilli())
		h.prevHost, h.prevSelf, h.prevTotal, h.lastAt = m.CPU, self.CPU, m.CPUTotal, now
		h.nextFlush = now.Add(historyFlushEvery)
		return false
	}
	capacity := now.Sub(h.lastAt) * time.Duration(h.cores)
	hostUsed, selfUsed := max(0, m.CPU-h.prevHost), max(0, self.CPU-h.prevSelf)
	// Where the system counts its total CPU time, the host's share is busy over
	// total, like the dashboard's: this process may see fewer cores than the
	// machine has (a cpuset), and the host's busy time counts them all.
	if total := m.CPUTotal - h.prevTotal; total > 0 && hostUsed <= total {
		hostUsed = time.Duration(float64(hostUsed) / float64(total) * float64(capacity))
	}
	// More CPU than every core over the interval is impossible: the counter
	// was reset, or its first read failed and left prevHost at 0 (or the clock
	// stepped back). Count the interval as idle and adopt the new value, so it
	// doesn't show as a fake full-load spike.
	if capacity <= 0 || hostUsed > capacity {
		hostUsed = 0
	}
	if capacity <= 0 || selfUsed > capacity {
		selfUsed = 0
	}
	h.prevHost, h.prevSelf, h.prevTotal, h.lastAt = m.CPU, self.CPU, m.CPUTotal, now

	strained := m.MemoryTotal > 0 && float64(m.Memory) >= strainMemory*float64(m.MemoryTotal)
	if m.Pressure != nil {
		strained = *m.Pressure
	}
	if strained {
		h.urgentTil = now.Add(urgentFor)
	}
	h.urgent = now.Before(h.urgentTil)

	h.add(now, HostSeries, Reading{CPU: hostUsed, RSS: m.Memory})
	h.add(now, SelfSeries, Reading{CPU: selfUsed, RSS: self.RSS})
	for name, r := range tasks {
		h.lastSeen[taskPrefix+name] = now
		h.add(now, taskPrefix+name, r)
	}
	h.idleTasks(now)
	h.store(now)
	return h.urgent
}

// idleTasks reads 0 for each task that had no reading now, and forgets the ones
// idle for forgetAfter, so names of ad-hoc tasks don't pile up.
func (h *History) idleTasks(now time.Time) {
	for key, seen := range h.lastSeen {
		if seen.Equal(now) {
			continue
		}
		if now.Sub(seen) < forgetAfter {
			h.add(now, key, Reading{})
			continue
		}
		for i := range h.series[key] {
			h.series[key][i].end(h.collect(i))
		}
		delete(h.series, key)
		delete(h.lastSeen, key)
	}
}

// store writes the closed buckets every historyFlushEvery, along with the expiry
// of old ones, and every reading while urgent.
func (h *History) store(now time.Time) {
	var expire map[int64]int64
	if !now.Before(h.nextFlush) {
		h.nextFlush = now.Add(historyFlushEvery)
		expire = make(map[int64]int64, len(tiers))
		for _, t := range tiers {
			expire[int64(t.interval/time.Second)] = now.Add(-t.keep - t.span).UnixMilli()
		}
		h.storeAll()
	} else if h.urgent {
		h.storeAll()
	}
	h.prune(now)
	h.emit(expire)
}

// End closes every open bucket and writes what is left, on shutdown. Readings
// after it are ignored.
func (h *History) End() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ended = true
	for _, list := range h.series {
		for i := range list {
			list[i].end(h.collect(i))
		}
	}
	h.emit(nil)
}

func (h *History) add(now time.Time, key string, r Reading) {
	list := h.series[key]
	if list == nil {
		list = make([]series, len(tiers))
		for i, t := range tiers {
			list[i] = newFixedSeries(key, t.interval, t.span, h.cores, h.boot)
		}
		h.series[key] = list
	}
	for i := range list {
		list[i].add(now, 0, r.CPU, r.RSS/1024, h.collect(i))
	}
}

func (h *History) storeAll() {
	for _, list := range h.series {
		for i := range list {
			list[i].store(h.collect(i))
		}
	}
}

// collect takes a chunk of tier i that is due to be written.
func (h *History) collect(i int) func(model.UsageChunk) {
	return func(c model.UsageChunk) {
		id := chunkID{c.Series, c.StartMs, c.Seq, i}
		if tiers[i].memory {
			h.recent[id] = c
			if !h.urgent {
				return
			}
		}
		h.pending[id] = c
	}
}

func (h *History) prune(now time.Time) {
	t := tiers[0]
	cutoff := now.Add(-t.keep - t.span).UnixMilli()
	maps.DeleteFunc(h.recent, func(id chunkID, _ model.UsageChunk) bool { return id.startMs < cutoff })
}

func (h *History) emit(expire map[int64]int64) {
	if len(h.pending) == 0 && expire == nil {
		return
	}
	chunks := slices.SortedFunc(maps.Values(h.pending), func(a, b model.UsageChunk) int {
		return cmp.Or(cmp.Compare(a.StartMs, b.StartMs), strings.Compare(a.Series, b.Series))
	})
	clear(h.pending)
	if h.flush != nil {
		h.flush(model.UsageHistoryWrite{Chunks: chunks, Expire: expire})
	}
}

// StoredHistory reads the stored chunks of one bucket length (in seconds) that
// start in [fromMs, toMs).
type StoredHistory func(ctx context.Context, intervalS, fromMs, toMs int64) ([]model.UsageChunk, error)

// Read returns the machine history from since to until, at the shortest bucket
// length still kept back to since, merged into about maxCells buckets. Where that
// length has nothing (before a restart, for the in-memory one), the next one
// fills in.
func (h *History) Read(ctx context.Context, since, until time.Time, stored StoredHistory) (model.UsageHistory, error) {
	h.mu.Lock()
	total, last := h.memoryTotal, h.lastAt
	h.mu.Unlock()
	// A minute of slack: "the last hour" arrives a moment longer than that, and
	// one cell over maxCells must not double the step. A range that ended a
	// while ago needs a length kept back to its start.
	span := until.Sub(since) - time.Minute
	reach := max(span, last.Sub(since)-time.Minute)
	ti := len(tiers) - 1
	for i, t := range tiers {
		if reach <= t.keep {
			ti = i
			break
		}
	}
	interval := tiers[ti].interval
	n := max(1, int64(math.Ceil(float64(span)/float64(interval))))
	step := interval * time.Duration((n+maxCells-1)/maxCells)
	g := newGrid(since, until, step)

	for i := ti; i < len(tiers) && i <= ti+1; i++ {
		chunks, err := h.chunks(ctx, i, g.startMs-tiers[i].span.Milliseconds(), g.endMs, stored)
		if err != nil {
			return model.UsageHistory{}, err
		}
		g.fill(chunks, i == ti)
	}

	out := g.result()
	out.MemoryTotal = total
	return out, nil
}

// chunks are tier i's stored chunks from fromMs to toMs, with the ones still in
// memory over them.
func (h *History) chunks(ctx context.Context, i int, fromMs, toMs int64, stored StoredHistory) ([]model.UsageChunk, error) {
	rows, err := stored(ctx, int64(tiers[i].interval/time.Second), fromMs, toMs)
	if err != nil {
		return nil, err
	}
	byID := make(map[chunkID]model.UsageChunk, len(rows))
	keep := func(c model.UsageChunk) {
		id := chunkID{c.Series, c.StartMs, c.Seq, i}
		if c.StartMs < fromMs || c.StartMs >= toMs {
			return
		}
		if old, ok := byID[id]; !ok || len(c.Data) > len(old.Data) {
			byID[id] = c
		}
	}
	for _, c := range rows {
		keep(c)
	}
	h.mu.Lock()
	if tiers[i].memory {
		for _, c := range h.recent {
			keep(c)
		}
	}
	for _, list := range h.series {
		if c, ok := list[i].chunk(); ok && list[i].nonzero {
			keep(c)
		}
	}
	h.mu.Unlock()
	return slices.Collect(maps.Values(byID)), nil
}

// grid adds series up into equal cells: CPU averaged over the time the host
// covers, so a task missing from part of a cell was idle there, and memory the
// highest.
type grid struct {
	startMs, endMs, stepMs int64
	cells                  map[string][]cell
	hostMs                 []float64 // how much of each cell has a host reading
	primary                []bool    // ... from the length asked for
}

type cell struct {
	cpuMs float64 // CPU percent × ms
	mem   int64
}

func newGrid(since, until time.Time, step time.Duration) *grid {
	stepMs := step.Milliseconds()
	start := floorMs(since.UnixMilli(), stepMs)
	n := (until.UnixMilli() - start + stepMs - 1) / stepMs
	return &grid{startMs: start, endMs: start + n*stepMs, stepMs: stepMs, cells: make(map[string][]cell), hostMs: make([]float64, n), primary: make([]bool, n)}
}

// fill adds chunks in. The length asked for (primary) goes first; a coarser one
// only fills cells it left without a host reading.
func (g *grid) fill(chunks []model.UsageChunk, primary bool) {
	done := slices.Clone(g.primary)
	// A bucket can come in two chunks: its halves before and after a restart,
	// or a task forgotten and back. Their CPU adds up.
	buckets := make(map[string]map[int64]model.UsagePoint)
	for _, c := range chunks {
		points, err := Decode(c)
		if err != nil {
			continue // a chunk an older or newer daemon wrote oddly: skip it
		}
		byStart := buckets[c.Series]
		if byStart == nil {
			byStart = make(map[int64]model.UsagePoint, len(points))
			buckets[c.Series] = byStart
		}
		for _, p := range points {
			if q, ok := byStart[p.StartAt]; ok {
				p.CPUPercent += q.CPUPercent
				p.MemoryBytes = max(p.MemoryBytes, q.MemoryBytes)
			}
			byStart[p.StartAt] = p
		}
	}
	for key, byStart := range buckets {
		cells := g.cells[key]
		if cells == nil {
			cells = make([]cell, len(g.hostMs))
			g.cells[key] = cells
		}
		for _, p := range byStart {
			g.addPoint(cells, p, key == HostSeries, primary, done)
		}
	}
}

// addPoint spreads one point over the cells it overlaps. done marks the cells
// the primary length already covered, which a coarser one leaves alone.
func (g *grid) addPoint(cells []cell, p model.UsagePoint, host, primary bool, done []bool) {
	for at := max(p.StartAt, g.startMs); at < min(p.EndAt, g.endMs); {
		j := (at - g.startMs) / g.stepMs
		end := min(p.EndAt, g.startMs+(j+1)*g.stepMs)
		if primary || !done[j] {
			ms := float64(end - at)
			cells[j].cpuMs += p.CPUPercent * ms
			cells[j].mem = max(cells[j].mem, p.MemoryBytes)
			if host {
				g.hostMs[j] += ms
				g.primary[j] = g.primary[j] || primary
			}
		}
		at = end
	}
}

func (g *grid) result() model.UsageHistory {
	var idx []int
	out := model.UsageHistory{Step: g.stepMs, Times: []int64{}, Tasks: []model.TaskUsageSeries{}}
	for j, ms := range g.hostMs {
		if ms > 0 {
			idx = append(idx, j)
			out.Times = append(out.Times, g.startMs+int64(j)*g.stepMs)
		}
	}
	out.Host, _ = g.series(HostSeries, idx)
	out.RunWisp, _ = g.series(SelfSeries, idx)
	for _, key := range slices.Sorted(maps.Keys(g.cells)) {
		name, ok := strings.CutPrefix(key, taskPrefix)
		if !ok {
			continue
		}
		if s, used := g.series(key, idx); used {
			out.Tasks = append(out.Tasks, model.TaskUsageSeries{Name: name, UsageSeries: s})
		}
	}
	return out
}

// series reads one series at the cells idx, which the host covers; used reports
// whether any of them is non-zero.
func (g *grid) series(key string, idx []int) (s model.UsageSeries, used bool) {
	s = model.UsageSeries{CPU: make([]float64, len(idx)), Memory: make([]int64, len(idx))}
	cells := g.cells[key]
	if cells == nil {
		return s, false
	}
	for k, j := range idx {
		c := cells[j]
		s.CPU[k] = threeDigits(min(100, c.cpuMs/g.hostMs[j]))
		s.Memory[k] = c.mem
		used = used || c.cpuMs > 0 || c.mem > 0
	}
	return s, used
}

// threeDigits rounds to 3 significant digits: plenty for a chart, short in
// JSON, and light use on many cores stays above 0.
func threeDigits(v float64) float64 {
	if v == 0 {
		return 0
	}
	scale := math.Pow(10, 2-math.Floor(math.Log10(math.Abs(v))))
	return math.Round(v*scale) / scale
}

// SynthesizeHistory builds the stored chunks a series would have left from start
// to end, had each bucket measured what at returns for it. For demo data; key
// is HostSeries, SelfSeries or a task name. The 5 s length is included for the
// last hour, so a freshly seeded demo shows it at full detail too.
func SynthesizeHistory(key string, start, end time.Time, cores int, at func(from, to time.Time) (cpuPercent float64, memoryBytes int64)) []model.UsageChunk {
	if key != HostSeries && key != SelfSeries {
		key = taskPrefix + key
	}
	var out []model.UsageChunk
	for _, t := range tiers {
		byStart := map[int64]model.UsageChunk{}
		keep := func(c model.UsageChunk) { byStart[c.StartMs] = c }
		s := newFixedSeries(key, t.interval, t.span, cores, 0)
		from := start
		if kept := end.Add(-t.keep); kept.After(from) {
			from = kept
		}
		from = from.Truncate(t.interval)
		for b := from; b.Before(end); b = b.Add(t.interval) {
			mid := b.Add(t.interval / 2)
			cpu, mem := at(b, b.Add(t.interval))
			used := time.Duration(cpu / 100 * float64(t.interval) * float64(max(1, cores)))
			s.add(mid, 0, used, mem/1024, keep)
		}
		s.end(keep)
		out = append(out, slices.Collect(maps.Values(byStart))...)
	}
	return out
}
