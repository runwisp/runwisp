// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package procstat

import (
	"context"
	"errors"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// historyStore stores machine history writes the way SQLite does.
type historyStore struct {
	t      *testing.T
	rows   map[historyRow][]byte
	writes int
}

type historyRow struct {
	series    string
	intervalS int64
	startMs   int64
	seq       int
}

func newHistoryStore(t *testing.T) *historyStore {
	return &historyStore{t: t, rows: map[historyRow][]byte{}}
}

func (s *historyStore) write(w model.UsageHistoryWrite) {
	s.writes++
	for _, c := range w.Chunks {
		interval, ok := Interval(c)
		require.True(s.t, ok)
		key := historyRow{c.Series, int64(interval / time.Second), c.StartMs, c.Seq}
		if prev, ok := s.rows[key]; ok {
			require.Equal(s.t, prev, c.Data[:len(prev)], "bytes already written changed")
		}
		require.LessOrEqual(s.t, len(c.Data), maxChunkBytes)
		s.rows[key] = c.Data
	}
	for intervalS, before := range w.Expire {
		for key := range s.rows {
			if key.intervalS == intervalS && key.startMs < before {
				delete(s.rows, key)
			}
		}
	}
}

func (s *historyStore) read(_ context.Context, intervalS, fromMs, toMs int64) ([]model.UsageChunk, error) {
	var out []model.UsageChunk
	for key, data := range s.rows {
		if key.intervalS == intervalS && key.startMs >= fromMs && key.startMs < toMs {
			out = append(out, model.UsageChunk{Series: key.series, Seq: key.seq, StartMs: key.startMs, Data: data})
		}
	}
	return out, nil
}

func (s *historyStore) bytes(intervalS int64, series string) int {
	n := 0
	for key, data := range s.rows {
		if key.intervalS == intervalS && (series == "" || key.series == series) {
			n += len(data)
		}
	}
	return n
}

// testMachine drives a History by hand, a reading every 5s halfway through
// each 5s bucket, like the metrics collector.
type testMachine struct {
	*History
	store *historyStore
	now   time.Time
	cpu   time.Duration
	self  time.Duration
	// pressure is the kernel's memory pressure reading; nil leaves it to the
	// share in use.
	pressure *bool
}

const gib = 1 << 30

func newTestMachine(t *testing.T) *testMachine {
	store := newHistoryStore(t)
	m := &testMachine{History: NewHistory(store.write), store: store, now: testStart.Add(2500 * time.Millisecond)}
	m.Record(m.now, Machine{Memory: gib, MemoryTotal: 8 * gib, Cores: 4}, Reading{}, nil)
	return m
}

// tick is 5s in which the machine was busy for busy, holding memory.
func (m *testMachine) tick(busy time.Duration, memory int64, tasks map[string]Reading) bool {
	m.now = m.now.Add(5 * time.Second)
	m.cpu += busy
	m.self += time.Millisecond
	return m.Record(m.now, Machine{CPU: m.cpu, Memory: memory, MemoryTotal: 8 * gib, Cores: 4, Pressure: m.pressure}, Reading{CPU: m.self, RSS: 50 << 20}, tasks)
}

func (m *testMachine) read(t *testing.T, span time.Duration) model.UsageHistory {
	t.Helper()
	h, err := m.Read(t.Context(), m.now.Add(-span), m.now, m.store.read)
	require.NoError(t, err)
	return h
}

func TestHistoryStacksTasksOnTheMachine(t *testing.T) {
	m := newTestMachine(t)
	for range 12 {
		// 2 of 4 cores busy; the job used one of them.
		m.tick(10*time.Second, 2*gib, map[string]Reading{"job": {CPU: 5 * time.Second, RSS: 512 << 20}})
	}
	// From the first full bucket: before it, only the 15s buckets have data.
	h := m.read(t, 50*time.Second)

	assert.Equal(t, int64(5000), h.Step)
	assert.Equal(t, int64(8*gib), h.MemoryTotal)
	require.NotEmpty(t, h.Times)
	for i, at := range h.Times {
		assert.Zero(t, at%5000, "buckets start on the 5s mark")
		assert.Equal(t, 50.0, h.Host.CPU[i], "2 of 4 cores busy")
		assert.Equal(t, int64(2*gib), h.Host.Memory[i])
		assert.Equal(t, int64(50<<20), h.RunWisp.Memory[i])
	}
	require.Len(t, h.Tasks, 1)
	assert.Equal(t, "job", h.Tasks[0].Name)
	assert.Equal(t, 25.0, h.Tasks[0].CPU[len(h.Times)-1], "1 of 4 cores busy")
	assert.Equal(t, int64(512<<20), h.Tasks[0].Memory[len(h.Times)-1])
}

func TestHistoryTreatsAHostCounterJumpAsAReset(t *testing.T) {
	m := newTestMachine(t)
	m.tick(0, gib, nil)
	// A counter reset, or a first read that failed and left prevHost at 0,
	// makes the next reading look like all the CPU time since boot.
	m.cpu = 100 * time.Hour
	assert.False(t, m.tick(0, gib, nil), "the impossible jump must not look like strain")
	m.tick(time.Second, gib, nil)
	m.tick(0, gib, nil)

	h := m.read(t, 10*time.Second)
	require.NotEmpty(t, h.Times)
	assert.Equal(t, []float64{0, 5}, h.Host.CPU, "the jump counts as idle; the next tick counts again")
}

func TestHistoryTreatsASelfCounterJumpAsAReset(t *testing.T) {
	m := newTestMachine(t)
	m.tick(0, gib, nil)
	m.self = 100 * time.Hour
	m.tick(0, gib, nil)
	m.tick(0, gib, nil)
	m.tick(0, gib, nil)

	h := m.read(t, 10*time.Second)
	require.NotEmpty(t, h.Times)
	assert.Equal(t, []float64{0, 0.025}, h.RunWisp.CPU, "1 ms in 5 s rounds up to 0.1% of one core of four")
}

func TestHistoryTakesTheHostShareFromTheSystemsTotal(t *testing.T) {
	store := newHistoryStore(t)
	h := NewHistory(store.write)
	now := testStart.Add(2500 * time.Millisecond)
	// This process sees 4 cores (a cpuset) on a machine of 8, 6 of them busy.
	var busy, total time.Duration
	for range 4 {
		h.Record(now, Machine{CPU: busy, CPUTotal: total, Memory: gib, MemoryTotal: 8 * gib, Cores: 4}, Reading{}, nil)
		now, busy, total = now.Add(5*time.Second), busy+30*time.Second, total+40*time.Second
	}
	got, err := h.Read(t.Context(), now.Add(-10*time.Second), now, store.read)
	require.NoError(t, err)
	require.NotEmpty(t, got.Times)
	for _, cpu := range got.Host.CPU {
		assert.Equal(t, 75.0, cpu, "busy over total, as on the dashboard")
	}
}

func TestHistoryAveragesATaskOverTheWholeCell(t *testing.T) {
	m := newTestMachine(t)
	// Readings land 2.5 s into each 5 s: the 142nd at 712.5 s, in the last 15 s
	// bucket of the 2 minute cell from 600 s.
	for range 141 {
		m.tick(2*time.Second, gib, nil)
	}
	m.tick(7*time.Second, gib, map[string]Reading{"job": {CPU: 5 * time.Second, RSS: 1 << 20}})
	for range 30 {
		m.tick(2*time.Second, gib, nil)
	}
	h := m.read(t, 24*time.Hour)
	require.Equal(t, int64(2*60*1000), h.Step)
	require.Len(t, h.Tasks, 1)
	var cells int
	for i, cpu := range h.Tasks[0].CPU {
		assert.LessOrEqual(t, cpu, h.Host.CPU[i], "a task never stacks above the machine")
		if cpu > 0 {
			cells++
			assert.Equal(t, 1.04, cpu, "5 s of one core over 2 minutes of four")
		}
	}
	assert.Equal(t, 1, cells)
}

func TestHistoryAddsUpABucketSplitByARestart(t *testing.T) {
	m := newTestMachine(t)
	// 20 minutes of a core 40% busy: the 15 minute length's chunk starts at 0
	// and holds the bucket from 15 minutes in, half done.
	for m.now.Before(testStart.Add(20 * time.Minute)) {
		m.tick(2*time.Second, gib, nil)
	}
	m.End()

	again := &testMachine{History: NewHistory(m.store.write), store: m.store, now: m.now.Add(10 * time.Second)}
	again.Record(again.now, Machine{Memory: gib, MemoryTotal: 8 * gib, Cores: 4}, Reading{}, nil)
	for again.now.Before(testStart.Add(30 * time.Minute)) {
		again.tick(2*time.Second, gib, nil)
	}
	h := again.read(t, 4*24*time.Hour)
	require.Equal(t, int64(15*60*1000), h.Step)
	require.Equal(t, []int64{testStart.UnixMilli(), testStart.Add(15 * time.Minute).UnixMilli()}, h.Times)
	// 178 readings of 2 s in the bucket, over 15 minutes of four cores: 9.89%.
	assert.InDelta(t, 9.89, h.Host.CPU[1], 0.02, "both halves of the bucket count")

	// Both starts began a 30 minute chunk at 0; each keeps its own.
	again.End()
	h = again.read(t, 8*24*time.Hour)
	require.Equal(t, int64(30*60*1000), h.Step)
	require.Equal(t, testStart.UnixMilli(), h.Times[0])
	// 357 readings of 2 s in the bucket, over 30 minutes of four cores: 9.92%.
	assert.InDelta(t, 9.92, h.Host.CPU[0], 0.02, "a restart inside the bucket keeps what came before it")
}

func TestHistoryWritesEveryTenMinutesAndExpiresOldChunks(t *testing.T) {
	m := newTestMachine(t)
	for range int(30 * time.Minute / (5 * time.Second)) {
		m.tick(time.Second, gib, nil)
	}
	assert.Equal(t, 3, m.store.writes)
	assert.Zero(t, m.store.bytes(5, ""), "the 5s length stays in memory")
	assert.NotZero(t, m.store.bytes(15, HostSeries))

	// 4 days on, the 15s and 30s lengths have dropped their first day.
	for range int(4 * 24 * time.Hour / (5 * time.Second)) {
		m.tick(time.Second, gib, nil)
	}
	for key := range m.store.rows {
		for _, tr := range tiers {
			if int64(tr.interval/time.Second) == key.intervalS {
				assert.GreaterOrEqual(t, key.startMs, m.now.Add(-tr.keep-tr.span-historyFlushEvery).UnixMilli(), "%+v", key)
			}
		}
	}
}

func TestHistoryWritesEveryBucketWhileStrained(t *testing.T) {
	m := newTestMachine(t)
	m.tick(time.Second, gib, nil)
	writes := m.store.writes

	assert.True(t, m.tick(time.Second, 7*gib+gib/2, nil), "94% of memory in use")
	for range 3 {
		assert.True(t, m.tick(time.Second, gib, nil))
	}
	assert.Equal(t, writes+4, m.store.writes, "one write per closed bucket")
	assert.NotZero(t, m.store.bytes(5, HostSeries), "the 5s length is stored too")

	for range int(urgentFor / (5 * time.Second)) {
		m.tick(time.Second, gib, nil)
	}
	assert.False(t, m.tick(time.Second, gib, nil), "calm for urgentFor")
	assert.False(t, m.tick(20*time.Second, gib, nil), "every core busy is not strain")
}

func TestHistoryTakesTheKernelsWordOnMemoryPressure(t *testing.T) {
	m := newTestMachine(t)
	calm, stalling := false, true

	m.pressure = &calm
	assert.False(t, m.tick(time.Second, 7*gib+gib/2, nil), "94% in use without stalls is not strain")
	m.pressure = &stalling
	assert.True(t, m.tick(time.Second, gib, nil), "stalls on memory are, however much is in use")
}

func TestHistoryLeavesIdleTasksOutAndForgetsThem(t *testing.T) {
	m := newTestMachine(t)
	m.tick(time.Second, gib, map[string]Reading{"idle": {}, "busy": {CPU: time.Second, RSS: 1 << 20}})
	for range int(forgetAfter/(5*time.Second)) + 2 {
		m.tick(time.Second, gib, nil)
	}
	assert.NotContains(t, m.series, taskPrefix+"busy")
	assert.NotContains(t, m.series, taskPrefix+"idle")
	m.tick(time.Second, gib, nil)
	for key := range m.store.rows {
		assert.NotEqual(t, taskPrefix+"idle", key.series)
	}
	assert.NotZero(t, m.store.bytes(30*60, taskPrefix+"busy"), "a forgotten task's last buckets are written")

	h := m.read(t, time.Hour)
	require.Len(t, h.Tasks, 1)
	assert.Equal(t, "busy", h.Tasks[0].Name)
	assert.Len(t, h.Tasks[0].CPU, len(h.Times), "0 where it didn't run")
}

func TestHistoryFillsAnHourFromLongerBucketsAfterARestart(t *testing.T) {
	m := newTestMachine(t)
	for range int(time.Hour / (5 * time.Second)) {
		m.tick(4*time.Second, 2*gib, nil)
	}
	m.End()

	// A new daemon: nothing in memory yet.
	again := &testMachine{History: NewHistory(m.store.write), store: m.store, now: m.now.Add(10 * time.Second)}
	again.Record(again.now, Machine{MemoryTotal: 8 * gib, Cores: 4}, Reading{}, nil)
	for range 6 {
		again.tick(time.Second, gib, nil)
	}
	h := again.read(t, time.Hour)
	assert.Equal(t, int64(5000), h.Step)
	assert.Greater(t, len(h.Times), 600, "15s buckets fill the hour before the restart")
	assert.Equal(t, 20.0, h.Host.CPU[0])
	assert.Equal(t, int64(gib), h.Host.Memory[len(h.Times)-1])
}

func TestHistoryReadMergesLongRanges(t *testing.T) {
	m := newTestMachine(t)
	for range int(26 * time.Hour / (5 * time.Second)) {
		m.tick(time.Second, gib, nil)
	}
	for span, step := range map[time.Duration]time.Duration{
		time.Hour: 5 * time.Second,
		// The browser's "an hour ago" reaches the daemon a moment later.
		time.Hour + 50*time.Millisecond: 5 * time.Second,
		24 * time.Hour:                  2 * time.Minute,
		72 * time.Hour:                  6 * time.Minute,
	} {
		h := m.read(t, span)
		assert.Equal(t, step.Milliseconds(), h.Step, "%v", span)
		assert.LessOrEqual(t, len(h.Times), maxCells+1, "%v", span)
	}
}

func TestHistoryReadsAnHourFromAFewHoursAgo(t *testing.T) {
	m := newTestMachine(t)
	for range int(3 * time.Hour / (5 * time.Second)) {
		m.tick(4*time.Second, 2*gib, nil)
	}
	until := m.now.Add(-2 * time.Hour)
	h, err := m.Read(t.Context(), until.Add(-time.Hour+time.Minute), until, m.store.read)
	require.NoError(t, err)
	assert.Equal(t, int64(15000), h.Step, "the 5s length doesn't reach back that far")
	assert.NotEmpty(t, h.Times)
}

// What a day of the machine and 10 busy tasks costs on disk, per length.
func TestHistoryOfADayStaysSmall(t *testing.T) {
	m := newTestMachine(t)
	rnd := rand.New(rand.NewPCG(1, 2))
	mem := int64(3 * gib)
	tasks := make(map[string]Reading, 10)
	names := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}
	for range int(24 * time.Hour / (5 * time.Second)) {
		mem = max(2*gib, mem+rnd.Int64N(8<<20)-4<<20)
		for _, n := range names {
			tasks[n] = Reading{CPU: time.Duration(rnd.Int64N(int64(500 * time.Millisecond))), RSS: 200<<20 + rnd.Int64N(64<<20)}
		}
		m.tick(time.Duration(rnd.Int64N(int64(8*time.Second))), mem, tasks)
	}
	m.End()
	total := 0
	for _, tr := range tiers {
		n := m.store.bytes(int64(tr.interval/time.Second), "")
		total += n
		t.Logf("%v buckets: %d bytes for 12 series", tr.interval, n)
	}
	t.Logf("%d bytes in %d rows, %d writes", total, len(m.store.rows), m.store.writes)
	assert.Less(t, total, 12*60<<10, "under 60 KB a series")
	assert.LessOrEqual(t, m.store.writes, 24*6+1)
}

func TestSynthesizeHistoryDecodes(t *testing.T) {
	end := testStart.Add(40 * 24 * time.Hour)
	chunks := SynthesizeHistory("api", testStart, end, 4, func(_, _ time.Time) (float64, int64) { return 25, 300 << 20 })
	store := newHistoryStore(t)
	store.write(model.UsageHistoryWrite{Chunks: chunks})
	h := NewHistory(nil)
	got, err := h.Read(t.Context(), end.Add(-7*24*time.Hour), end, store.read)
	require.NoError(t, err)
	assert.Empty(t, got.Times, "a task alone has no machine to stack on")
	for key := range store.rows {
		assert.Equal(t, taskPrefix+"api", key.series)
	}
	assert.NotZero(t, store.bytes(30*60, ""))
	assert.NotZero(t, store.bytes(5, ""), "the last hour's 5 s length is seeded too")
}

func TestHistorySinceReturnsWhatIsNew(t *testing.T) {
	m := newTestMachine(t)
	_, until, err := NewHistory(nil).Since(t.Context(), time.Time{}, m.store.read)
	require.NoError(t, err)
	assert.Zero(t, until, "nothing was read yet")

	job := map[string]Reading{"job": {CPU: 5 * time.Second, RSS: 1 << 20}}
	for range 60 { // 5 minutes
		m.tick(10*time.Second, gib, job)
	}
	lengths := func(since time.Time) map[time.Duration][]string {
		chunks, until, err := m.Since(t.Context(), since, m.store.read)
		require.NoError(t, err)
		assert.Equal(t, m.now, until)
		got := map[time.Duration][]string{}
		for _, c := range chunks {
			interval, ok := Interval(c)
			require.True(t, ok)
			got[interval] = append(got[interval], c.Series)
		}
		return got
	}
	all := []string{HostSeries, SelfSeries, "task:job"}
	assert.Equal(t, map[time.Duration][]string{15 * time.Second: all, 30 * time.Second: all}, lengths(time.Time{}),
		"no 5 s length, and no 15 or 30 minute bucket is full yet")

	// Past a chunk boundary (4 hours), the closed chunk is only sent while new.
	for m.now.Before(testStart.Add(4*time.Hour + 5*time.Minute)) {
		m.tick(10*time.Second, gib, nil)
	}
	assert.Len(t, lengths(testStart.Add(4 * time.Hour))[15*time.Second], 4, "both chunks of the host and RunWisp")
	assert.Equal(t, []string{HostSeries, SelfSeries}, lengths(testStart.Add(4*time.Hour + 3*time.Minute))[15*time.Second])
	assert.Contains(t, lengths(time.Time{})[15*time.Second], "task:job", "a new station gets the stored past too")

	broken := errors.New("disk I/O error")
	chunks, _, err := m.Since(t.Context(), time.Time{}, func(context.Context, int64, int64, int64) ([]model.UsageChunk, error) {
		return nil, broken
	})
	require.ErrorIs(t, err, broken)
	assert.Empty(t, chunks)
}
