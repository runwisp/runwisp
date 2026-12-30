// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package procstat

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil/fakeclock"
)

var testStart = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// usageVectorFile is shared with every other implementation of the format.
const usageVectorFile = "../../../../packages/asyncapi/vectors/usage.json"

// recorder keeps what a sampler flushed the way the store does, and checks that
// a chunk only ever grows at its end.
type recorder struct {
	t       *testing.T
	chunks  map[int]model.UsageChunk
	flushes int
}

func newRecorder(t *testing.T) *recorder {
	return &recorder{t: t, chunks: map[int]model.UsageChunk{}}
}

func (r *recorder) flush(chunks []model.UsageChunk) {
	for _, c := range chunks {
		r.flushes++
		if prev, ok := r.chunks[c.Seq]; ok {
			require.Greater(r.t, len(c.Data), len(prev.Data))
			require.Equal(r.t, prev.Data, c.Data[:len(prev.Data)], "bytes already flushed changed")
			require.Equal(r.t, prev.StartMs, c.StartMs)
		}
		require.LessOrEqual(r.t, len(c.Data), maxChunkBytes)
		r.chunks[c.Seq] = c
	}
}

func (r *recorder) stored(context.Context, string) ([]model.UsageChunk, error) {
	var out []model.UsageChunk
	for seq := 0; len(out) < len(r.chunks); seq++ {
		if c, ok := r.chunks[seq]; ok {
			out = append(out, c)
		}
	}
	return out, nil
}

func decodeAll(t *testing.T, chunks []model.UsageChunk) []model.UsagePoint {
	t.Helper()
	var points []model.UsagePoint
	for i, c := range chunks {
		require.Equal(t, i, c.Seq)
		p, err := Decode(c)
		require.NoError(t, err)
		points = append(points, p...)
	}
	return points
}

// testRun drives one tracked run through a sampler by hand.
type testRun struct {
	*Sampler
	clk  *fakeclock.Clock
	rec  *recorder
	stop func(cpu time.Duration) RunTotals
	fr   *fakeReader
	cpu  time.Duration
}

func startTestRun(t *testing.T) *testRun {
	clk := fakeclock.New(testStart)
	s, fr := newTestSampler(clk)
	rec := newRecorder(t)
	s.OnFlush(rec.flush)
	return &testRun{Sampler: s, clk: clk, rec: rec, fr: fr, stop: s.Track("task", "run", 1)}
}

// tick moves the clock by dt, in which the run used cpu, and takes a reading.
func (r *testRun) tick(dt, cpu time.Duration, rss int64) {
	r.clk.Advance(dt)
	r.cpu += cpu
	r.fr.set(map[int]groupStat{1: {CPU: r.cpu, RSS: rss}})
	r.sampleOnce()
}

func (r *testRun) points(t *testing.T) []model.UsagePoint {
	t.Helper()
	chunks, err := r.Chunks(t.Context(), "run", r.rec.stored)
	require.NoError(t, err)
	return decodeAll(t, chunks)
}

func TestIntervalFor(t *testing.T) {
	for age, want := range map[time.Duration]time.Duration{
		0:                                2 * time.Second,
		time.Minute - time.Millisecond:   2 * time.Second,
		time.Minute:                      4 * time.Second,
		3 * time.Minute:                  8 * time.Second,
		7 * time.Minute:                  16 * time.Second,
		15 * time.Minute:                 32 * time.Second,
		31*time.Minute - time.Nanosecond: 32 * time.Second,
		31 * time.Minute:                 64 * time.Second,
		365 * 24 * time.Hour:             64 * time.Second,
	} {
		assert.Equal(t, want, intervalFor(age), "%v", age)
	}
}

func TestCPUUnitsRoundsUp(t *testing.T) {
	assert.Equal(t, int64(0), cpuUnits(0, time.Second, 1))
	assert.Equal(t, int64(1), cpuUnits(100*time.Microsecond, time.Second, 1), "0.01% is not idle")
	assert.Equal(t, int64(1), cpuUnits(time.Millisecond, time.Second, 1))
	assert.Equal(t, int64(2), cpuUnits(time.Millisecond+1, time.Second, 1))
	assert.Equal(t, int64(4000), cpuUnits(4*time.Second, time.Second, 4), "four full cores")
	assert.Equal(t, int64(4000), cpuUnits(9*time.Second, time.Second, 4), "never more than every core")
	assert.Equal(t, int64(1), cpuUnits(-time.Second, time.Second, 1), "a process that used CPU exited")
	assert.Equal(t, int64(1), cpuUnits(time.Second, time.Millisecond, 1), "too short to measure a rate")
}

func TestDecodeIsAShareOfTheWholeMachine(t *testing.T) {
	s := newFixedSeries("host", time.Second, time.Hour, 64, 0)
	var chunks []model.UsageChunk
	keep := func(c model.UsageChunk) { chunks = append(chunks, c) }
	s.add(testStart, 0, 5*time.Millisecond, 1, keep) // 0.5% of one core
	s.end(keep)
	require.Len(t, chunks, 1)
	points, err := Decode(chunks[0])
	require.NoError(t, err)
	assert.InDelta(t, 0.5/64, points[0].CPUPercent, 1e-12, "light use on many cores keeps its detail")
}

func TestSeriesAveragesCPUAndKeepsHighestRSSPerBucket(t *testing.T) {
	r := startTestRun(t)
	r.tick(500*time.Millisecond, 250*time.Millisecond, 4<<20)
	r.tick(time.Second, 750*time.Millisecond, 9<<20) // 1s of CPU in a 2s bucket
	r.tick(time.Second, 0, 1<<20)                    // the next bucket
	r.stop(0)

	ms := testStart.UnixMilli()
	assert.Equal(t, []model.UsagePoint{
		{StartAt: ms, EndAt: ms + 2000, CPUPercent: 50, MemoryBytes: 9 << 20},
		{StartAt: ms + 2000, EndAt: ms + 4000, CPUPercent: 0, MemoryBytes: 1 << 20},
	}, decodeAll(t, must(r.rec.stored(t.Context(), ""))))
}

func must(c []model.UsageChunk, err error) []model.UsageChunk {
	if err != nil {
		panic(err)
	}
	return c
}

func TestSeriesStepsDownWithoutGapsAndFlushesEveryTenBuckets(t *testing.T) {
	r := startTestRun(t)
	const ran = 40 * time.Minute
	for range int(ran / time.Second) {
		r.tick(time.Second, time.Millisecond, 1<<20)
	}
	assert.LessOrEqual(t, r.rec.flushes, (5*30+10)/flushEvery+1)
	r.stop(0)

	points := r.points(t)
	require.Equal(t, testStart.UnixMilli(), points[0].StartAt)
	for i, p := range points {
		if i > 0 {
			require.Equal(t, points[i-1].EndAt, p.StartAt, "point %d leaves a gap", i)
		}
		age := time.Duration(p.StartAt-testStart.UnixMilli()) * time.Millisecond
		require.Equal(t, intervalFor(age).Milliseconds(), p.EndAt-p.StartAt, "at age %v", age)
	}
	assert.GreaterOrEqual(t, points[len(points)-1].EndAt, testStart.Add(ran).UnixMilli())
	assert.Len(t, r.rec.chunks, 6, "one chunk per bucket length")
}

func TestSeriesLeavesAGapWhereNothingWasMeasured(t *testing.T) {
	r := startTestRun(t)
	r.tick(time.Second, 0, 1<<20)
	r.tick(10*time.Second, 0, 2<<20) // the host slept
	r.stop(0)

	ms := testStart.UnixMilli()
	assert.Equal(t, []model.UsagePoint{
		{StartAt: ms, EndAt: ms + 2000, MemoryBytes: 1 << 20},
		{StartAt: ms + 11000, EndAt: ms + 13000, MemoryBytes: 2 << 20},
	}, r.points(t))
}

func TestSeriesStartsANewChunkWhenFull(t *testing.T) {
	r := startTestRun(t)
	for range 40 * 60 {
		r.tick(time.Second, 0, 1<<20)
	}
	// Readings that jump around take the most bytes.
	for i := range 4 * 24 * 60 {
		r.tick(time.Minute, time.Duration(i%2)*time.Minute, int64(1+i%2*4000)<<20)
	}
	r.stop(0)
	assert.Greater(t, len(r.rec.chunks), 8)
	points := r.points(t)
	for i := 1; i < len(points); i++ {
		require.Equal(t, points[i-1].EndAt, points[i].StartAt)
	}
}

func TestSamplerChunksAddsTheLiveChunkAndStopsAtAMissingOne(t *testing.T) {
	r := startTestRun(t)
	for range 70 {
		r.tick(time.Second, 0, 1<<20)
	}
	ms := testStart.UnixMilli()
	points := r.points(t)
	assert.Equal(t, ms+68000, points[len(points)-1].EndAt, "every closed bucket, flushed or not")

	// Chunk 0 is still on its way to the store: nothing after it may show.
	delete(r.rec.chunks, 0)
	assert.Empty(t, r.points(t))
}

// What a day of an ordinary service costs: the whole point of the format.
func TestSeriesOfADayStaysSmall(t *testing.T) {
	r := startTestRun(t)
	rnd := rand.New(rand.NewPCG(1, 2))
	rss := int64(120 << 20)
	for range 24 * 60 * 60 {
		rss = max(80<<20, rss+rnd.Int64N(1<<20)-1<<19)
		r.tick(time.Second, time.Duration(rnd.Int64N(int64(30*time.Millisecond))), rss)
	}
	flushes := r.rec.flushes
	r.stop(0)
	total := 0
	for _, c := range r.rec.chunks {
		total += len(c.Data)
	}
	t.Logf("%d bytes in %d chunks, %d writes", total, len(r.rec.chunks), flushes)
	assert.Less(t, total, 8<<10)
	assert.LessOrEqual(t, flushes, 160)
}

func TestDecodeVectors(t *testing.T) {
	raw, err := os.ReadFile(usageVectorFile)
	require.NoError(t, err)
	var v struct {
		Valid []struct {
			Name    string             `json:"name"`
			StartAt int64              `json:"startAt"`
			Data    []byte             `json:"data"`
			Points  []model.UsagePoint `json:"points"`
		} `json:"valid"`
		Invalid []struct {
			Name string `json:"name"`
			Data []byte `json:"data"`
		} `json:"invalid"`
	}
	require.NoError(t, json.Unmarshal(raw, &v))
	require.NotEmpty(t, v.Valid)
	require.NotEmpty(t, v.Invalid)
	for _, c := range v.Valid {
		got, err := Decode(model.UsageChunk{StartMs: c.StartAt, Data: c.Data})
		require.NoError(t, err, c.Name)
		assert.Equal(t, c.Points, append([]model.UsagePoint{}, got...), c.Name)
	}
	for _, c := range v.Invalid {
		_, err := Decode(model.UsageChunk{Data: c.Data})
		assert.Error(t, err, c.Name)
	}
}

func TestDownsampleAveragesCPUOverTime(t *testing.T) {
	points := []model.UsagePoint{
		{StartAt: 0, EndAt: 1000, CPUPercent: 100},
		{StartAt: 1000, EndAt: 4000, CPUPercent: 0, MemoryBytes: 5},
		{StartAt: 4000, EndAt: 8000, CPUPercent: 10},
	}
	got := Downsample(points, 2)
	require.Len(t, got, 2)
	assert.Equal(t, model.UsagePoint{StartAt: 0, EndAt: 4000, CPUPercent: 25, MemoryBytes: 5}, got[0])
}

func TestDownsample(t *testing.T) {
	var points []model.UsagePoint
	for i := range int64(1000) {
		at := i * 2000
		if i >= 500 {
			at += 60_000
		}
		points = append(points, model.UsagePoint{StartAt: at, EndAt: at + 2000, CPUPercent: float64(i % 7), MemoryBytes: i})
	}
	got := Downsample(points, 100)
	assert.LessOrEqual(t, len(got), 201)
	assert.Greater(t, len(got), 90)
	gaps := 0
	for i, p := range got {
		if i > 0 && got[i-1].EndAt != p.StartAt {
			gaps++
		}
	}
	assert.Equal(t, 1, gaps)
	assert.Equal(t, int64(999), got[len(got)-1].MemoryBytes)
	assert.Equal(t, points[999].EndAt, got[len(got)-1].EndAt)
	assert.Equal(t, int64(1), points[1].MemoryBytes, "the input is left alone")
	assert.Equal(t, int64(2000), points[0].EndAt, "the input is left alone")
	assert.Equal(t, points[:3], Downsample(points[:3], 100))
}

func TestSamplerTaskReadingsHandOutCPUOnce(t *testing.T) {
	r := startTestRun(t)
	r.tick(2*time.Second, time.Second, 4<<20)
	assert.Equal(t, map[string]Reading{"task": {CPU: time.Second, RSS: 4 << 20, KiBSeconds: 8192, Peak: 4 << 20}}, r.TaskReadings())
	assert.Equal(t, map[string]Reading{"task": {RSS: 4 << 20}}, r.TaskReadings(),
		"CPU is handed out once, memory is what the run holds now")
}

func TestSamplerStoresEveryReadingWhileUrgent(t *testing.T) {
	r := startTestRun(t)
	for range 5 {
		r.tick(2*time.Second, time.Second, 1<<20)
	}
	assert.Empty(t, r.rec.chunks, "a calm run keeps its chunk open")

	r.SetUrgent(true)
	r.tick(2*time.Second, time.Second, 1<<20)
	assert.NotEmpty(t, r.rec.chunks, "an urgent run stores what it has at once")
}
