// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/procstat"
	"github.com/runwisp/runwisp/apps/runwisp/internal/station/stationtest"
)

// usageStore holds reports 1 to last.
type usageStore struct{ next, last atomic.Int64 }

func (u *usageStore) NextStationUsage(context.Context) (int64, model.UsageReport, bool, error) {
	id := u.next.Load() + 1
	return id, model.UsageReport{StartMs: id, Seconds: []int64{60}, Series: []model.UsageReportLine{
		{Series: "host", CPUMs: []int64{9}},
		{Series: "task:backup", KiBSeconds: []int64{5}, PeakKiB: []int64{6}, Runs: []int64{1}},
		{Series: "task:station-T1", CPUMs: []int64{7}},
	}}, id <= u.last.Load(), nil
}

func (u *usageStore) DeleteStationUsage(_ context.Context, id int64) error {
	u.next.Store(id)
	return nil
}

func TestUsageReports(t *testing.T) {
	st := stationtest.New(t)
	st.Welcome.UsageReports = true
	var refused atomic.Bool
	st.Answer = func(env protocol.Envelope) (any, *protocol.ErrorInfo) {
		var r protocol.UsageReport
		_ = json.Unmarshal(env.Data, &r)
		if r.StartAt == 2 {
			return nil, &protocol.ErrorInfo{Code: protocol.ErrorCodeInvalid, Message: "never"}
		}
		if r.StartAt == 3 && refused.CompareAndSwap(false, true) {
			return nil, &protocol.ErrorInfo{Code: protocol.ErrorCodeUnavailable, Message: "later", Retryable: true}
		}
		return nil, nil
	}
	h := newHarness(t, st, nil)
	store := &usageStore{}
	store.last.Store(2)
	usage := &UsageReports{Ledger: procstat.NewLedger(func(model.UsageReport) {}), Store: store, Saved: make(chan struct{}, 1)}
	h.client.deps.Usage = usage
	h.start(t)

	got := stationtest.Decode[protocol.UsageReport](t, st, "usage:report", nil)
	assert.Equal(t, protocol.UsageReport{StartAt: 1, Seconds: []int64{60}, Series: []protocol.UsageReportSeries{
		{Series: "host", CpuMs: []int64{9}},
		{Series: "task", TaskName: "backup", MemoryKibSeconds: []int64{5}, PeakMemoryKib: []int64{6}, Runs: []int64{1}},
		{Series: "task", TaskID: "T1", CpuMs: []int64{7}},
	}}, got)
	assert.Equal(t, int64(2), stationtest.Decode[protocol.UsageReport](t, st, "usage:report", nil).StartAt, "the backlog in order")
	require.Eventually(t, func() bool { return store.next.Load() == 2 }, 5*time.Second, time.Millisecond, "one the station can't take is skipped")

	store.last.Store(3)
	usage.Wake()
	assert.Equal(t, int64(3), stationtest.Decode[protocol.UsageReport](t, st, "usage:report", nil).StartAt)
	usage.Wake()
	assert.Equal(t, int64(3), stationtest.Decode[protocol.UsageReport](t, st, "usage:report", nil).StartAt, "a refused one comes again")

	res := st.Result(t, st.Command(t, "usage:current", nil, "usage.report"), nil)
	require.NotNil(t, res.Error)
	assert.Equal(t, protocol.ErrorCodeUnavailable, res.Error.Code, "nothing measured yet")
	history := procstat.NewHistory(nil)
	history.Ledger = usage.Ledger
	for i := range 2 {
		history.Record(time.UnixMilli(1000+int64(i)*1000), procstat.Machine{CPU: time.Duration(i) * time.Second, Cores: 4}, procstat.Reading{}, nil)
	}
	var current protocol.UsageReport
	require.True(t, st.Result(t, st.Command(t, "usage:current", nil), &current).Ok)
	assert.Equal(t, 4, current.Cores)
}

func TestUsageReportsOnlyWhenTheStationAsks(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	store := &usageStore{}
	store.last.Store(1)
	h.client.deps.Usage = &UsageReports{Ledger: procstat.NewLedger(func(model.UsageReport) {}), Store: store, Saved: make(chan struct{}, 1)}
	h.start(t)
	require.NotNil(t, st.Result(t, st.Command(t, "usage:current", nil), nil).Error)
	assert.Zero(t, st.Count("usage:report"))
}
