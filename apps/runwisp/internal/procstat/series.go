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
//	[0x01 version][interval_ms uvarint] then per bucket [ΔCPU zz-varint][ΔRSS zz-varint]
//
// up to the end of the data. CPU is in 0.1% of a core, RSS in KiB, each the
// highest reading inside its bucket and stored as the difference from the bucket
// before it (from 0 for a chunk's first). Buckets follow one another without
// gaps from the chunk's start; where nothing was measured, a new chunk starts.
//
// The station stores and decodes the same bytes, so the format is part of its
// protocol too: packages/asyncapi/asyncapi.yaml, "Usage series".
const (
	seriesVersion = 1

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

// sample is one reading, or the highest of a bucket's.
type sample struct {
	cpu int64 // 0.1% of a core
	rss int64 // KiB
}

// cpuUnits is CPU time used over dt in 0.1% of a core, rounded up. Any change
// counts as at least 1, so 0 always means idle: even a total that fell did so
// because a process that had used CPU exited.
func cpuUnits(used, dt time.Duration) int64 {
	if used == 0 {
		return 0
	}
	if dt < minCPUWindow {
		return 1
	}
	return max(1, int64((used*1000+dt-1)/dt))
}

// intervalFor is how long a bucket starting at a run's age is.
func intervalFor(age time.Duration) time.Duration {
	interval := firstInterval
	for end := bucketsPer * interval; age >= end && interval < maxInterval; end += bucketsPer * interval {
		interval *= 2
	}
	return interval
}

// series builds one run's history: the chunk being filled and the bucket still
// open after it.
type series struct {
	runID    string
	seq      int
	startMs  int64
	interval time.Duration
	data     []byte
	buckets  int // closed, in data
	last     sample
	unstored int // closed buckets not flushed yet

	open    sample
	hasOpen bool
}

func newSeries(runID string, started time.Time) series {
	s := series{runID: runID}
	s.begin(started.UnixMilli(), firstInterval)
	return s
}

// begin starts an empty chunk.
func (s *series) begin(startMs int64, interval time.Duration) {
	s.startMs, s.interval = startMs, interval
	s.buckets, s.last = 0, sample{}
	s.data = binary.AppendUvarint([]byte{seriesVersion}, uint64(interval.Milliseconds()))
}

// Synthesize builds the history a run would have left had each of its buckets
// measured what at returns for that bucket's start. For demo data.
func Synthesize(runID string, start, end time.Time, at func(age time.Duration) (cpuPercent float64, memoryBytes int64)) []model.UsageChunk {
	var chunks []model.UsageChunk
	keep := func(c model.UsageChunk) {
		if n := len(chunks); n > 0 && chunks[n-1].Seq == c.Seq {
			chunks[n-1] = c
			return
		}
		chunks = append(chunks, c)
	}
	s := newSeries(runID, start)
	for age := time.Duration(0); start.Add(age).Before(end); age += intervalFor(age) {
		cpu, rss := at(age)
		s.add(start.Add(age), age, sample{cpu: int64(cpu * 10), rss: rss / 1024}, keep)
	}
	s.end(keep)
	return chunks
}

// add takes one reading, at a run's age. flush may be nil.
func (s *series) add(now time.Time, age time.Duration, r sample, flush func(model.UsageChunk)) {
	nowMs, step := now.UnixMilli(), s.interval.Milliseconds()
	// Where the open bucket starts, and how far past it this reading is. The
	// wall clock can step back, or jump over buckets when the host sleeps.
	openMs := s.startMs + int64(s.buckets)*step
	since := nowMs - openMs
	switch {
	case since >= 0 && since < step:
		s.open = sample{cpu: max(s.open.cpu, r.cpu), rss: max(s.open.rss, r.rss)}
		s.hasOpen = true
		return
	case s.hasOpen && since >= step && since < 2*step:
		s.close(flush)
		if next := intervalFor(age); next != s.interval || len(s.data) > maxChunkBytes-2*binary.MaxVarintLen64 {
			s.seal(openMs+step, next, flush)
		}
	default:
		if s.hasOpen {
			s.close(flush)
		}
		s.seal(nowMs, intervalFor(age), flush)
	}
	s.open, s.hasOpen = r, true
}

// close appends the open bucket to the chunk.
func (s *series) close(flush func(model.UsageChunk)) {
	s.data = binary.AppendVarint(s.data, s.open.cpu-s.last.cpu)
	s.data = binary.AppendVarint(s.data, s.open.rss-s.last.rss)
	s.last = s.open
	s.open, s.hasOpen = sample{}, false
	s.buckets++
	s.unstored++
	if s.unstored >= flushEvery {
		s.store(flush)
	}
}

// seal stores the chunk and begins the next.
func (s *series) seal(startMs int64, interval time.Duration, flush func(model.UsageChunk)) {
	if s.buckets > 0 {
		s.store(flush)
		s.seq++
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
	return model.UsageChunk{RunID: s.runID, Seq: s.seq, StartMs: s.startMs, Data: slices.Clone(s.data)}, true
}

// Interval is how long a chunk's buckets are; ok is false for data that isn't a
// chunk of a known version.
func Interval(c model.UsageChunk) (interval time.Duration, ok bool) {
	ms, _, err := header(c.Data)
	return time.Duration(ms) * time.Millisecond, err == nil
}

var errTruncated = errors.New("usage chunk is cut short")

// Decode returns a chunk's buckets.
func Decode(c model.UsageChunk) ([]model.UsagePoint, error) {
	interval, rest, err := header(c.Data)
	if err != nil {
		return nil, err
	}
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
		points = append(points, model.UsagePoint{StartAt: at, EndAt: end, CPUPercent: float64(last.cpu) / 10, MemoryBytes: last.rss * 1024})
		at = end
	}
	return points, nil
}

// header splits a chunk into its bucket length in ms and its buckets.
func header(data []byte) (intervalMs int64, buckets []byte, err error) {
	if len(data) == 0 {
		return 0, nil, errTruncated
	}
	if v := data[0]; v != seriesVersion {
		return 0, nil, fmt.Errorf("usage chunk has unknown version %d", v)
	}
	ms, n := binary.Uvarint(data[1:])
	if n <= 0 || ms == 0 {
		return 0, nil, errTruncated
	}
	return int64(ms), data[1+n:], nil
}

// Downsample merges neighbouring points, keeping the highest values, until each
// covers about 1/n of the whole. It never merges across a gap. The result can
// hold up to about 2n points, plus one per gap.
func Downsample(points []model.UsagePoint, n int) []model.UsagePoint {
	if len(points) <= n {
		return points
	}
	width := (points[len(points)-1].EndAt - points[0].StartAt) / int64(n)
	out := points[:1:1]
	for _, p := range points[1:] {
		last := &out[len(out)-1]
		if p.StartAt != last.EndAt || p.EndAt-last.StartAt > width {
			out = append(out, p)
			continue
		}
		last.EndAt = p.EndAt
		last.CPUPercent = max(last.CPUPercent, p.CPUPercent)
		last.MemoryBytes = max(last.MemoryBytes, p.MemoryBytes)
	}
	return out
}
