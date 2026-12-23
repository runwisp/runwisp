// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/station/stationtest"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil/await"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// With maxUnackedUpdates the daemon holds the next update until an ack makes
// room for it.
func TestSession_MaxUnackedUpdatesWaitsForAcks(t *testing.T) {
	st := stationtest.New(t)
	st.Welcome.MaxUnackedUpdates = 1
	h := newHarness(t, st, nil)
	h.start(t)

	publishRun(h.bus, events.EventRunCompleted, finishedRun("e1", "t"))
	publishRun(h.bus, events.EventRunCompleted, finishedRun("e2", "t"))
	first := stationtest.Decode[protocol.ExecutionUpdate](t, st, "execution:update", nil)
	assert.Equal(t, "e1", first.ExecutionID)
	time.Sleep(100 * time.Millisecond)
	assert.Equal(t, 1, st.Count("execution:update"), "the second waits for an ack")

	st.Send(t, "ack", "", protocol.Ack{Seq: first.Seq})
	second := stationtest.Decode[protocol.ExecutionUpdate](t, st, "execution:update", nil)
	assert.Equal(t, "e2", second.ExecutionID)
}

// An ack past the highest seq sent covers only what was sent: the updates
// still waiting for room stay stored.
func TestSession_AckPastSentIsCapped(t *testing.T) {
	st := stationtest.New(t)
	st.Welcome.MaxUnackedUpdates = 1
	h := newHarness(t, st, nil)
	h.start(t)

	publishRun(h.bus, events.EventRunCompleted, finishedRun("e1", "t"))
	publishRun(h.bus, events.EventRunCompleted, finishedRun("e2", "t"))
	first := stationtest.Decode[protocol.ExecutionUpdate](t, st, "execution:update", nil)
	st.Send(t, "ack", "", protocol.Ack{Seq: first.Seq + 100})
	second := stationtest.Decode[protocol.ExecutionUpdate](t, st, "execution:update", func(u protocol.ExecutionUpdate) bool { return u.ExecutionID == "e2" })
	stored, err := h.db.ListOutboxUpdates(t.Context(), 0, 10)
	require.NoError(t, err)
	require.Len(t, stored, 1, "e2 was never acked")
	assert.Equal(t, second.Seq, stored[0].Seq)
}

// A tasks:sync refused retryably is retried in the session, and the unacked
// updates wait until the station has the catalog.
func TestSession_TasksSyncRetriedBeforeUpdates(t *testing.T) {
	st := stationtest.New(t)
	st.Welcome.TasksSync = protocol.TasksSyncModeFull
	var syncs atomic.Int32
	st.Answer = func(env protocol.Envelope) (any, *protocol.ErrorInfo) {
		if env.Type == typeTasksSync && syncs.Add(1) == 1 {
			return nil, &protocol.ErrorInfo{Code: protocol.ErrorCodeBusy, Message: "later", Retryable: true}
		}
		return protocol.TasksSyncResult{}, nil
	}
	h := newHarness(t, st, nil)
	h.client.appendUpdate(executionUpdate(finishedRun("e1", "t"))) // unacked from before
	h.run(t)

	st.Wait(t, "execution:update", nil)
	types := strings.Fields(strings.Trim(st.Types(), "[]"))
	firstUpdate := slices.Index(types, "execution:update")
	syncsBefore := 0
	for _, typ := range types[:firstUpdate] {
		if typ == typeTasksSync {
			syncsBefore++
		}
	}
	assert.Equal(t, 2, syncsBefore, "refused once, retried, and only then the update: %v", types)
}

// A catalog too large for one frame fails the sync for good: it isn't retried
// in the session, and the updates waiting on it go out.
func TestSession_OversizedTasksSyncFailsForGood(t *testing.T) {
	st := stationtest.New(t)
	st.Welcome.TasksSync = protocol.TasksSyncModeFull
	h := newHarness(t, st, nil)
	h.runner.tasks["big"] = &model.Task{Name: "big", Kind: model.KindService, Description: strings.Repeat("x", 5<<20), ExecutionDef: &model.ShellExecution{Script: "serve"}}
	h.client.appendUpdate(executionUpdate(finishedRun("e1", "t")))
	h.run(t)

	st.Wait(t, "execution:update", nil)
	time.Sleep(1500 * time.Millisecond) // past the first retry's delay
	assert.Zero(t, st.Count(typeTasksSync))
	assert.Equal(t, 1, st.Count("hello"), "the session goes on")
}

// Any frame is liveness: a station that only sends unprompted pongs keeps the
// session up past the heartbeat timeout.
func TestSession_UnsolicitedPongKeepsTheSessionAlive(t *testing.T) {
	st := stationtest.New(t)
	st.Welcome.Heartbeat = &protocol.Heartbeat{IntervalMs: 60_000, TimeoutMs: 300}
	h := newHarness(t, st, nil)
	h.start(t)

	for range 10 {
		st.Send(t, "pong", "", nil)
		time.Sleep(100 * time.Millisecond)
	}
	require.NotNil(t, h.client.current())
	assert.Equal(t, 1, st.Count("hello"), "never reconnected")
}

// Every welcome hands the station's runner id to OnWelcome, reconnects too.
func TestSession_WelcomeReportsRunnerID(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	ids := make(chan string, 4)
	h.client.deps.OnWelcome = func(id string) { ids <- id }
	h.start(t)
	assert.Equal(t, "runner-1", <-ids)

	st.Welcome.RunnerID = "runner-2"
	st.Drop()
	id := await.Recv(t, ids, stationtest.WaitTimeout, "no welcome after reconnect")
	assert.Equal(t, "runner-2", id)
}
