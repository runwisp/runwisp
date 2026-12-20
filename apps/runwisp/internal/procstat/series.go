// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package procstat

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// A run's history is a list of chunks, each a run of equally long buckets:
//
//	[0x02 version][interval_ms uvarint][cores uvarint]
//	then per bucket [ΔCPU zz-varint][ΔRSS zz-varint]
//
// up to the end of the data. CPU is the average over the bucket in 0.1% of one
// core, which a reader divides by cores for the share of the whole machine;
// RSS is the highest reading inside it in KiB. Each is stored as the difference
// from the bucket before it (from 0 for a chunk's first). Averages add up, so
// the tasks of the machine history stack to its total. Buckets follow one
// another without gaps from the chunk's start; where nothing was measured, a
// new chunk starts.
//
// The station stores and decodes the same bytes, so the format is part of its
// protocol too: packages/asyncapi/asyncapi.yaml, "Usage series".
const (
	// seriesVersion 1 only ever came from unreleased builds, before the header
	// carried the core count.
	seriesVersion = 2

	// Buckets get longer as a run ages: firstInterval for the first 30 of them,
	// then twice as long for the next 30, and so on up to maxInterval.
	firstInterval = 2 * time.Second
	maxInterval   = 64 * time.Second
	bucketsPer    = 30

	// maxChunkBytes keeps a chunk's row on one 4 KiB SQLite page.
	maxChunkBytes = 3900
	// flushEvery is how many new buckets a chunk gathers before it is stored.
	flushEvery = 10
)

// sample is one stored bucket.
type sample struct {
	cpu int64 // 0.1% of one core
	rss int64 // KiB
}

// bucket is a bucket still open: the CPU time used in it so far and the highest
// RSS read.
type bucket struct {
	cpu time.Duration
	rss int64 // KiB
}

// cpuUnits is CPU time used over dt in 0.1% of one core, rounded up and capped
// at every core busy. Any change counts as at least 1, so 0 always means idle:
// even a total that fell did so because a process that had used CPU exited.
func cpuUnits(used, dt time.Duration, cores int) int64 {
	if used == 0 {
		return 0
	}
	if dt < minCPUWindow {
		return 1
	}
	return min(1000*int64(cores), max(1, int64((used*1000+dt-1)/dt)))
}

// intervalFor is how long a bucket starting at a run's age is.
func intervalFor(age time.Duration) time.Duration {
	interval := firstInterval
	for end := bucketsPer * interval; age >= end && interval < maxInterval; end += bucketsPer * interval {
		interval *= 2
	}
	return interval
}

// series builds one history: the chunk being filled and the bucket still open
// after it. A run's buckets start at the run's start and get longer as it ages;
// a fixed series (the machine history, history.go) has buckets of one length,
// aligned to multiples of it since the epoch.
type series struct {
	key      string // run ID, or a machine history series
	seq      int
	startMs  int64
	interval time.Duration
	cores    int // of the machine, the whole that CPU is a share of
	data     []byte
	buckets  int // closed, in data
	last     sample
	unstored int // closed buckets not flushed yet
	nonzero  bool

	// fixed only: a chunk never runs over a multiple of span, so storage knows
	// how far back one can reach; one that is all zeros is never stored.
	fixed bool
	span  time.Duration

	open    bucket
	hasOpen bool
}

func newSeries(runID string, started time.Time, cores int) series {
	s := series{key: runID, cores: max(1, cores)}
	s.begin(started.UnixMilli(), firstInterval)
	return s
}

// newFixedSeries starts a series of the machine history; every chunk it writes
// has seq as its Seq.
func newFixedSeries(key string, interval, span time.Duration, cores, seq int) series {
	return series{key: key, seq: seq, fixed: true, interval: interval, span: span, cores: max(1, cores)}
}

// begin starts an empty chunk.
func (s *series) begin(startMs int64, interval time.Duration) {
	s.startMs, s.interval = startMs, interval
	s.buckets, s.last, s.nonzero = 0, sample{}, false
	s.data = binary.AppendUvarint([]byte{seriesVersion}, uint64(interval.Milliseconds()))
	s.data = binary.AppendUvarint(s.data, uint64(s.cores))
}

// Synthesize builds the history a run would have left had each of its buckets
// measured what at returns for that bucket's start. For demo data.
func Synthesize(runID string, start, end time.Time, cores int, at func(age time.Duration) (cpuPercent float64, memoryBytes int64)) []model.UsageChunk {
	var chunks []model.UsageChunk
	keep := func(c model.UsageChunk) {
		if n := len(chunks); n > 0 && chunks[n-1].Seq == c.Seq {
			chunks[n-1] = c
			return
		}
		chunks = append(chunks, c)
	}
	s := newSeries(runID, start, cores)
	for age := time.Duration(0); start.Add(age).Before(end); age += intervalFor(age) {
		cpu, rss := at(age)
		used := time.Duration(cpu / 100 * float64(intervalFor(age)) * float64(max(1, cores)))
		s.add(start.Add(age), age, used, rss/1024, keep)
	}
	s.end(keep)
	return chunks
}

// add takes one reading at a run's age (ignored by a fixed series): the CPU time
// used since the reading before and the RSS in KiB. flush may be nil.
func (s *series) add(now time.Time, age, used time.Duration, rss int64, flush func(model.UsageChunk)) {
	nowMs := now.UnixMilli()
	next := s.intervalAt(age)
	if s.data == nil {
		s.begin(s.align(nowMs, next), next)
	}
	// Where the open bucket starts, and how far past it this reading is. The
	// wall clock can step back, or jump over buckets when the host sleeps.
	step := s.interval.Milliseconds()
	openMs := s.startMs + int64(s.buckets)*step
	since := nowMs - openMs
	switch {
	case since >= 0 && since < step:
		s.open = bucket{cpu: s.open.cpu + used, rss: max(s.open.rss, rss)}
		s.hasOpen = true
		return
	case s.hasOpen && since >= step && since < 2*step:
		s.close(flush)
		nextMs := openMs + step
		if next != s.interval || len(s.data) > maxChunkBytes-2*binary.MaxVarintLen64 || s.fixed && nextMs%s.span.Milliseconds() == 0 {
			s.seal(nextMs, next, flush)
		}
	default:
		if s.hasOpen {
			s.close(flush)
		}
		s.seal(s.align(nowMs, next), next, flush)
	}
	s.open, s.hasOpen = bucket{cpu: used, rss: rss}, true
}

func (s *series) intervalAt(age time.Duration) time.Duration {
	if s.fixed {
		return s.interval
	}
	return intervalFor(age)
}

// align is where a chunk starting at ms begins: there for a run, at the start of
// the bucket ms falls in for a fixed series.
func (s *series) align(ms int64, interval time.Duration) int64 {
	if !s.fixed {
		return ms
	}
	return floorMs(ms, interval.Milliseconds())
}

// floorMs is ms rounded down to a multiple of step, before the epoch too.
func floorMs(ms, step int64) int64 {
	return ms - ((ms%step)+step)%step
}

// close appends the open bucket to the chunk.
func (s *series) close(flush func(model.UsageChunk)) {
	b := sample{cpu: cpuUnits(s.open.cpu, s.interval, s.cores), rss: s.open.rss}
	s.data = binary.AppendVarint(s.data, b.cpu-s.last.cpu)
	s.data = binary.AppendVarint(s.data, b.rss-s.last.rss)
	s.last = b
	s.nonzero = s.nonzero || b != sample{}
	s.open, s.hasOpen = bucket{}, false
	s.buckets++
	s.unstored++
	// A fixed series is stored when its History says so.
	if !s.fixed && s.unstored >= flushEvery {
		s.store(flush)
	}
}

// seal stores the chunk and begins the next.
func (s *series) seal(startMs int64, interval time.Duration, flush func(model.UsageChunk)) {
	if s.buckets > 0 {
		s.store(flush)
		if !s.fixed {
			s.seq++
		}
	}
	s.begin(startMs, interval)
}

// end closes the open bucket and stores what is left.
func (s *series) end(flush func(model.UsageChunk)) {
	if s.hasOpen {
		s.close(flush)
	}
	s.store(flush)
}

func (s *series) store(flush func(model.UsageChunk)) {
	if s.unstored == 0 {
		return
	}
	s.unstored = 0
	if s.fixed && !s.nonzero {
		return // an idle task: readers take what isn't there as 0
	}
	if c, ok := s.chunk(); ok && flush != nil {
		flush(c)
	}
}

// chunk copies out the chunk being filled; ok is false while it has no closed
// bucket.
func (s *series) chunk() (c model.UsageChunk, ok bool) {
	if s.buckets == 0 {
		return c, false
	}
	return model.UsageChunk{Series: s.key, Seq: s.seq, StartMs: s.startMs, Data: slices.Clone(s.data)}, true
}

// Interval is how long a chunk's buckets are; ok is false for data that isn't a
// chunk of a known version.
func Interval(c model.UsageChunk) (interval time.Duration, ok bool) {
	ms, _, _, err := header(c.Data)
	return time.Duration(ms) * time.Millisecond, err == nil
}

var errTruncated = errors.New("usage chunk is cut short")

// Decode returns a chunk's buckets.
func Decode(c model.UsageChunk) ([]model.UsagePoint, error) {
	interval, cores, rest, err := header(c.Data)
	if err != nil {
		return nil, err
	}
	share := 10 * float64(cores) // units per percent of the whole machine
	var points []model.UsagePoint
	var last sample
	at := c.StartMs
	for len(rest) > 0 {
		cpu, n := binary.Varint(rest)
		if n <= 0 {
			return nil, errTruncated
		}
		rss, m := binary.Varint(rest[n:])
		if m <= 0 {
			return nil, errTruncated
		}
		rest = rest[n+m:]
		last = sample{cpu: last.cpu + cpu, rss: last.rss + rss}
		end := at + interval
		points = append(points, model.UsagePoint{StartAt: at, EndAt: end, CPUPercent: float64(last.cpu) / share, MemoryBytes: last.rss * 1024})
		at = end
	}
	return points, nil
}

// header splits a chunk into its bucket length in ms, the machine's core count
// and its buckets.
func header(data []byte) (intervalMs, cores int64, buckets []byte, err error) {
	if len(data) == 0 {
		return 0, 0, nil, errTruncated
	}
	if v := data[0]; v != seriesVersion {
		return 0, 0, nil, fmt.Errorf("usage chunk has unknown version %d", v)
	}
	ms, n := binary.Uvarint(data[1:])
	if n <= 0 || ms == 0 {
		return 0, 0, nil, errTruncated
	}
	c, m := binary.Uvarint(data[1+n:])
	if m <= 0 || c == 0 {
		return 0, 0, nil, errTruncated
	}
	return int64(ms), int64(c), data[1+n+m:], nil
}

// Downsample merges neighbouring points until each covers about 1/n of the
// whole: CPU averaged over the time merged, memory the highest. It never merges
// across a gap. The result can hold up to about 2n points, plus one per gap.
func Downsample(points []model.UsagePoint, n int) []model.UsagePoint {
	if len(points) <= n {
		return points
	}
	width := (points[len(points)-1].EndAt - points[0].StartAt) / int64(n)
	out := []model.UsagePoint{points[0]}
	for _, p := range points[1:] {
		last := &out[len(out)-1]
		if p.StartAt != last.EndAt || p.EndAt-last.StartAt > width {
			out = append(out, p)
			continue
		}
		a, b := float64(last.EndAt-last.StartAt), float64(p.EndAt-p.StartAt)
		last.CPUPercent = (last.CPUPercent*a + p.CPUPercent*b) / (a + b)
		last.EndAt = p.EndAt
		last.MemoryBytes = max(last.MemoryBytes, p.MemoryBytes)
	}
	return out
}
