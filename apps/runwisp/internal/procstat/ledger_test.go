// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package procstat

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

type ledgerRig struct {
	*Ledger
	h     *History
	now   time.Time
	cpu   time.Duration
	saved []model.UsageReport
}

func newLedgerRig(start time.Time) *ledgerRig {
	r := &ledgerRig{h: NewHistory(nil), now: start}
	r.Ledger = NewLedger(func(rep model.UsageReport) { r.saved = append(r.saved, rep) })
	r.h.Ledger = r.Ledger
	r.tick(0, false, nil)
	return r
}

// tick reads a 2-core machine with one core busy and 1 MiB in use, dt later.
func (r *ledgerRig) tick(dt time.Duration, pressure bool, tasks map[string]Reading) {
	r.now, r.cpu = r.now.Add(dt), r.cpu+dt
	r.h.Record(r.now, Machine{CPU: r.cpu, Memory: 1 << 20, MemoryTotal: 4 << 20, Cores: 2, Pressure: &pressure}, Reading{}, tasks)
}

func TestLedgerReportsWhatTasksUsedPerMinute(t *testing.T) {
	r := newLedgerRig(time.Date(2026, 1, 1, 0, 0, 30, 0, time.UTC))
	start := r.now.Add(10 * time.Second)
	r.tick(10*time.Second, false, map[string]Reading{"job": {CPU: 2 * time.Second, LateCPU: 345678 * time.Microsecond, KiBSeconds: 12345, Peak: 5 << 10, Runs: 2}})
	open, ok := r.Open()
	require.True(t, ok)
	assert.Equal(t, []int64{10}, open.Seconds)
	for range 62 { // until 00:11:00
		r.tick(10*time.Second, false, nil)
	}

	require.Len(t, r.saved, 1, "closed once ten minutes are over")
	got := r.saved[0]
	assert.Equal(t, start.UnixMilli(), got.StartMs)
	assert.Equal(t, []int64{20, 60, 60, 60, 60, 60, 60, 60, 60, 60}, got.Seconds)
	assert.Equal(t, int64(4<<10), got.MemoryTotalKiB)
	require.Len(t, got.Series, 2, "RunWisp used nothing")
	assert.Equal(t, HostSeries, got.Series[0].Series)
	assert.Equal(t, []int64{20000, 60000}, got.Series[0].CPUMs[:2])
	assert.Equal(t, []int64{20500, 61400}, got.Series[0].KiBSeconds[:2], "3 digits")
	zeros := make([]int64, 9)
	assert.Equal(t, model.UsageReportLine{
		Series: "task:job", CPUMs: append([]int64{2350}, zeros...), KiBSeconds: append([]int64{12300}, zeros...),
		PeakKiB: append([]int64{5}, zeros...), Runs: append([]int64{2}, zeros...),
	}, got.Series[1])
}

func TestLedgerLosesLittle(t *testing.T) {
	r := newLedgerRig(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	for range 18 { // 3 minutes short of memory
		r.tick(10*time.Second, true, nil)
	}
	assert.Len(t, r.saved, 3, "one a minute")

	r.tick(2*time.Hour, false, nil) // asleep
	require.Len(t, r.saved, 4)
	open, _ := r.Open()
	assert.Equal(t, []int64{0}, open.Seconds, "the time asleep wasn't measured")

	r.tick(-time.Hour, false, nil) // the clock was set back
	require.Len(t, r.saved, 5)
	r.h.End()
	require.Len(t, r.saved, 6, "the rest is saved on shutdown")
	seen := map[int64]bool{}
	for _, rep := range r.saved {
		assert.False(t, seen[rep.StartMs])
		seen[rep.StartMs] = true
	}
	r.tick(time.Minute, false, nil)
	r.h.End()
	assert.Len(t, r.saved, 6)
}
