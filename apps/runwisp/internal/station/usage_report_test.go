// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/station/stationtest"
)

// fakeHistory returns chunks whatever since is, and records it.
type fakeHistory struct {
	mu     sync.Mutex
	chunks []model.UsageChunk
	until  time.Time
	since  []time.Time
	err    error
}

func (f *fakeHistory) Since(_ context.Context, since time.Time) ([]model.UsageChunk, time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.since = append(f.since, since)
	return f.chunks, f.until, f.err
}

func (f *fakeHistory) MemoryTotal() int64 { return 8 << 30 }
func (f *fakeHistory) Urgent() bool       { return false }

func (f *fakeHistory) asked() []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Time(nil), f.since...)
}

// usageStation keeps the last until it got, as Station does, and fails the
// reports that refuse says so.
func usageStation(t *testing.T, until int64, refuse func(protocol.UsageReport) bool) *stationtest.Station {
	st := stationtest.New(t)
	st.Welcome.UsageIntervalMs = 600_000
	st.Answer = func(env protocol.Envelope) (any, *protocol.ErrorInfo) {
		if env.Type != "usage:report" {
			return nil, nil
		}
		var r protocol.UsageReport
		_ = json.Unmarshal(env.Data, &r)
		if refuse != nil && refuse(r) {
			return nil, &protocol.ErrorInfo{Code: protocol.ErrorCodeUnavailable, Message: "later", Retryable: true}
		}
		until = max(until, r.Until)
		return protocol.UsageReportResult{Until: until}, nil
	}
	return st
}

func TestUsageReport_BackfillsFromWhatTheStationHas(t *testing.T) {
	st := usageStation(t, 1_000_000, nil)
	h := newHarness(t, st, nil)
	src := &fakeHistory{until: time.UnixMilli(2_000_000), chunks: []model.UsageChunk{
		{Series: "host", Seq: 7, StartMs: 900_000, Data: []byte("h")},
		{Series: "task:backup", Seq: 7, StartMs: 900_000, Data: []byte("b")},
		{Series: "task:station-T1", Seq: 7, StartMs: 900_000, Data: []byte("s")},
	}}
	h.client.deps.UsageHistory = src
	h.start(t)

	ask := stationtest.Decode[protocol.UsageReport](t, st, "usage:report", nil)
	assert.Equal(t, protocol.UsageReport{MemoryTotalBytes: 8 << 30, Chunks: []protocol.MachineUsageChunk{}}, ask)

	got := stationtest.Decode[protocol.UsageReport](t, st, "usage:report", nil)
	b64 := base64.StdEncoding.EncodeToString
	assert.Equal(t, protocol.UsageReport{MemoryTotalBytes: 8 << 30, Until: 2_000_000, Chunks: []protocol.MachineUsageChunk{
		{Series: "host", Boot: 7, StartAt: 900_000, Data: b64([]byte("h"))},
		{Series: "task", TaskName: "backup", Boot: 7, StartAt: 900_000, Data: b64([]byte("b"))},
		{Series: "task", TaskID: "T1", Boot: 7, StartAt: 900_000, Data: b64([]byte("s"))},
	}}, got)

	require.True(t, st.Result(t, st.Command(t, "usage:refresh", nil, "usage.report"), nil).Ok)
	assert.Equal(t, 3, st.Count("usage:report"), "the result came after the report")
	assert.Equal(t, []time.Time{time.UnixMilli(1_000_000), time.UnixMilli(2_000_000)}, src.asked())
}

func TestUsageReport_SendsAFailedPartAgain(t *testing.T) {
	failing := true
	var mu sync.Mutex
	st := usageStation(t, 0, func(r protocol.UsageReport) bool {
		mu.Lock()
		defer mu.Unlock()
		return failing && r.Until != 0
	})
	h := newHarness(t, st, nil)
	src := &fakeHistory{until: time.UnixMilli(2_000_000), chunks: make([]model.UsageChunk, maxReportChunks+1)}
	h.client.deps.UsageHistory = src
	h.start(t)

	refresh := func() stationtest.Result {
		return st.Result(t, st.Command(t, "usage:refresh", nil), nil)
	}
	require.NotNil(t, refresh().Error)
	mu.Lock()
	failing = false
	mu.Unlock()
	require.True(t, refresh().Ok)
	for _, since := range src.asked() {
		assert.Equal(t, time.UnixMilli(0), since, "the cursor stays until every part is in")
	}

	stationtest.Decode[protocol.UsageReport](t, st, "usage:report", nil) // the question
	first := stationtest.Decode[protocol.UsageReport](t, st, "usage:report", nil)
	assert.Len(t, first.Chunks, maxReportChunks)
	assert.Zero(t, first.Until, "more follows")
	assert.Len(t, stationtest.Decode[protocol.UsageReport](t, st, "usage:report", nil).Chunks, 1)
}

// The station never hears an until past a part it refused, or one of a history that
// couldn't be read.
func TestUsageReport_FailsWithoutMovingOn(t *testing.T) {
	for name, tc := range map[string]struct {
		refuse  func(protocol.UsageReport) bool
		err     error
		reports int // per attempt, after the question
	}{
		"first part refused": {refuse: func(r protocol.UsageReport) bool { return len(r.Chunks) == maxReportChunks }, reports: 1},
		"unreadable history": {err: errors.New("disk I/O error")},
	} {
		t.Run(name, func(t *testing.T) {
			st := usageStation(t, 0, tc.refuse)
			h := newHarness(t, st, nil)
			src := &fakeHistory{until: time.UnixMilli(2_000_000), chunks: make([]model.UsageChunk, maxReportChunks+1), err: tc.err}
			h.client.deps.UsageHistory = src
			h.start(t)
			for range 2 {
				require.NotNil(t, st.Result(t, st.Command(t, "usage:refresh", nil), nil).Error)
			}
			asked := src.asked()
			require.GreaterOrEqual(t, len(asked), 2)
			for _, since := range asked {
				assert.Equal(t, time.UnixMilli(0), since)
			}
			assert.Equal(t, 1+tc.reports*len(asked), st.Count("usage:report"))
		})
	}
}

func TestUsageReport_OnlyWhenTheStationAsksForIt(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	h.client.deps.UsageHistory = &fakeHistory{until: time.UnixMilli(1)}
	h.start(t)
	res := st.Result(t, st.Command(t, "usage:refresh", nil), nil)
	require.NotNil(t, res.Error)
	assert.Equal(t, protocol.ErrorCodeUnsupported, res.Error.Code)
	assert.Zero(t, st.Count("usage:report"))
}

func TestUsageWait(t *testing.T) {
	assert.Equal(t, 10*time.Minute, usageWait(10*time.Minute, false))
	assert.Equal(t, time.Minute, usageWait(10*time.Minute, true), "short of memory, or the last report failed")
	assert.Equal(t, time.Minute, paramsFromWelcome(protocol.Welcome{UsageIntervalMs: 5000}).usageInterval)
}
