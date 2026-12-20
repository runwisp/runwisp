// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/station/stationtest"
)

// fakeUsage is a run's history that a test grows by hand. Its chunks have a
// 3-byte header and 1 ms buckets, so a follow looks again right away.
type fakeUsage struct {
	mu     sync.Mutex
	chunks []model.UsageChunk
}

func (f *fakeUsage) set(data ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.chunks = nil
	for seq, d := range data {
		f.chunks = append(f.chunks, model.UsageChunk{Seq: seq, StartMs: int64(1000 * seq), Data: append([]byte{2, 1, 1}, d...)})
	}
}

func (f *fakeUsage) get(context.Context, string) ([]model.UsageChunk, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.chunks, nil
}

// usageHarness runs a client holding run e1 with a history.
func usageHarness(t *testing.T, ended bool) (*stationtest.Station, *harness, *fakeUsage) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	usage := &fakeUsage{}
	h.client.deps.UsageChunks = usage.get
	run := finishedRun("e1", "svc")
	if !ended {
		run.Status, run.EndReason, run.EndedAt = model.PhaseRunning, nil, nil
	}
	h.runs.put(run)
	h.start(t)
	return st, h, usage
}

// mirror is a station's copy of a history, appended to as the protocol says.
type mirror struct {
	chunks []string
}

// take applies one usage:chunks frame for subscription id.
func (m *mirror) take(t *testing.T, st *stationtest.Station, id string) {
	t.Helper()
	frame := st.Wait(t, "usage:chunks", func(e protocol.Envelope) bool { return e.ReplyTo == id })
	var got protocol.UsageChunks
	require.NoError(t, json.Unmarshal(frame.Data, &got))
	for _, c := range got.Chunks {
		if c.Chunk == len(m.chunks) {
			m.chunks = append(m.chunks, "")
		}
		require.Equal(t, len(m.chunks)-1, c.Chunk)
		require.Equal(t, len(m.chunks[c.Chunk]), c.Offset, "no gap, no overlap")
		require.Equal(t, int64(1000*c.Chunk), c.StartAt)
		data, err := base64.StdEncoding.DecodeString(c.Data)
		require.NoError(t, err)
		m.chunks[c.Chunk] += string(data)
	}
}

func usageResult(t *testing.T, st *stationtest.Station, id string) protocol.UsageSubscribeResult {
	t.Helper()
	var res protocol.UsageSubscribeResult
	require.True(t, st.Result(t, id, &res).Ok)
	return res
}

func TestUsageSubscribe_FollowsToTheEndOfTheRun(t *testing.T) {
	st, h, usage := usageHarness(t, false)
	usage.set("ab", "cd")

	id := st.Command(t, "usage:subscribe", protocol.UsageSubscribe{ExecutionID: "e1", Follow: true})
	m := &mirror{}
	m.take(t, st, id)
	assert.Equal(t, []string{"\x02\x01\x01ab", "\x02\x01\x01cd"}, m.chunks)

	usage.set("ab", "cdef")
	m.take(t, st, id)
	assert.Equal(t, "\x02\x01\x01cdef", m.chunks[1])

	usage.set("ab", "cdefgh", "ij")
	for len(m.chunks) < 3 {
		m.take(t, st, id)
	}
	ended := finishedRun("e1", "svc")
	h.runs.put(ended)
	publishRun(h.bus, events.EventRunCompleted, ended)
	assert.Equal(t, protocol.UsageSubscribeResult{Chunk: 2, Offset: 5, Stopped: protocol.UsageSubscribeStopDone}, usageResult(t, st, id))
	assert.Equal(t, []string{"\x02\x01\x01ab", "\x02\x01\x01cdefgh", "\x02\x01\x01ij"}, m.chunks)
}

func TestUsageSubscribe_ResumesFromACursor(t *testing.T) {
	st, _, usage := usageHarness(t, false)
	usage.set("ab", "cdef", "gh")

	id := st.Command(t, "usage:subscribe", protocol.UsageSubscribe{ExecutionID: "e1", Chunk: 1, Offset: 5})
	m := &mirror{chunks: []string{"\x02\x01\x01ab", "\x02\x01\x01cd"}}
	m.take(t, st, id)
	assert.Equal(t, []string{"\x02\x01\x01ab", "\x02\x01\x01cdef", "\x02\x01\x01gh"}, m.chunks)
	assert.Equal(t, protocol.UsageSubscribeResult{Chunk: 2, Offset: 5, Stopped: protocol.UsageSubscribeStopCaughtUp}, usageResult(t, st, id))
}

// A killed daemon can have sent more than it stored; the station keeps that.
func TestUsageSubscribe_CursorPastTheEndSendsNothing(t *testing.T) {
	st, _, usage := usageHarness(t, true)
	usage.set("ab")
	for _, cursor := range []protocol.UsageSubscribe{{Offset: 90}, {Chunk: 3, Offset: 1}} {
		cursor.ExecutionID, cursor.Follow = "e1", true
		id := st.Command(t, "usage:subscribe", cursor)
		assert.Equal(t, protocol.UsageSubscribeResult{Chunk: cursor.Chunk, Offset: cursor.Offset, Stopped: protocol.UsageSubscribeStopDone}, usageResult(t, st, id))
	}
}

func TestUsageSubscribe_Cancel(t *testing.T) {
	st, _, usage := usageHarness(t, false)
	usage.set("ab")
	id := st.Command(t, "usage:subscribe", protocol.UsageSubscribe{ExecutionID: "e1", Follow: true})
	(&mirror{}).take(t, st, id)
	st.Send(t, "cancel", "", protocol.Cancel{Command: id})
	assert.Equal(t, protocol.UsageSubscribeResult{Offset: 5, Stopped: protocol.UsageSubscribeStopCancelled}, usageResult(t, st, id))
}

func TestUsageSubscribe_Refusals(t *testing.T) {
	st, _, _ := usageHarness(t, true)
	for _, c := range []struct {
		req  protocol.UsageSubscribe
		code protocol.ErrorCode
	}{
		{protocol.UsageSubscribe{ExecutionID: "nope"}, protocol.ErrorCodeNotFound},
		{protocol.UsageSubscribe{ExecutionID: "e1", Offset: -1}, protocol.ErrorCodeInvalid},
	} {
		res := st.Result(t, st.Command(t, "usage:subscribe", c.req), nil)
		require.NotNil(t, res.Error)
		assert.Equal(t, c.code, res.Error.Code)
	}
}
