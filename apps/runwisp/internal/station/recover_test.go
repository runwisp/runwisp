// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"context"
	"testing"

	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/station/stationtest"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil/await"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// outboxed returns the executions with stored updates and whether each has a
// finished one.
func outboxed(t *testing.T, h *harness) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, e := range h.client.outbox.executions(t.Context()) {
		out[e.ExecutionID] = e.Finished
	}
	return out
}

// At boot, a station run the previous daemon left unfinished gets a finished
// update once boot ended it, unless the outbox already has one, and one boot
// resumed is tracked, so hello lists it.
func TestRecover_SettlesUnfinishedRuns(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	crashed := finishedRun("crashed", "job")
	crashed.EndReason = new(model.ReasonCrashed)
	h.runs.put(crashed)
	reported := finishedRun("reported", "job")
	h.runs.put(reported)
	h.client.appendUpdate(executionUpdate(reported))
	resumed := finishedRun("resumed", "job")
	resumed.Status, resumed.EndReason, resumed.EndedAt = model.PhaseRunning, nil, nil
	h.runs.put(resumed)
	queued := finishedRun("queued", "job")
	queued.Status, queued.EndReason, queued.EndedAt, queued.StartedAt = model.PhasePending, nil, nil, nil
	h.runs.put(queued)
	local := finishedRun("local", "job")
	local.ExecutionID = nil
	h.runs.put(local)

	h.client.Recover(t.Context(), []string{crashed.ID, reported.ID, resumed.ID, queued.ID, local.ID, "gone"})
	assert.Equal(t, map[string]bool{"crashed": true, "reported": true, "resumed": false}, outboxed(t, h), "the local run stays off the station")
	rows, err := h.db.ListOutboxUpdates(t.Context(), 0, 10)
	require.NoError(t, err)
	assert.Len(t, rows, 3, "the reported run isn't stored twice")

	h.run(t)
	hello := stationtest.Decode[protocol.Hello](t, st, "hello", nil)
	assert.Equal(t, []protocol.InventoryEntry{
		{ExecutionID: "queued", Status: protocol.ExecutionStatusAccepted},
		{ExecutionID: "resumed", Status: protocol.ExecutionStatusRunning},
		{ExecutionID: "reported", Status: protocol.ExecutionStatusFinished},
		{ExecutionID: "crashed", Status: protocol.ExecutionStatusFinished},
	}, hello.Executions)
}

// A crashed station service run with logUpload none has no pending archive and
// its service isn't declared yet at boot: its stationTaskPrefix name is enough.
func TestRecover_SettlesAnUndeclaredServiceRun(t *testing.T) {
	h := newHarness(t, stationtest.New(t), nil)
	run := finishedRun("svc", stationTaskPrefix+"web")
	run.ExecutionID = nil
	run.EndReason = new(model.ReasonCrashed)
	h.runs.put(run)

	h.client.Recover(t.Context(), []string{run.ID})
	assert.Equal(t, map[string]bool{run.ID: true}, outboxed(t, h))
}

// The bridge outlives the session: a run that ends after Run returned, during
// the shutdown drain, still gets its finished update stored.
func TestBridge_RecordsAfterTheSessionEnds(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	ctx, cancel := context.WithCancel(context.Background())
	stop := h.client.StartBridge(ctx)
	done := make(chan error, 1)
	go func() { done <- h.client.Run(ctx) }()
	st.Wait(t, "hello", nil)
	cancel()
	await.Recv(t, done, stationtest.WaitTimeout, "Run didn't return")

	publishRun(h.bus, events.EventRunCompleted, finishedRun("e1", "job"))
	assert.Equal(t, map[string]bool{"e1": true}, outboxed(t, h))
	stop()
	publishRun(h.bus, events.EventRunCompleted, finishedRun("e2", "job"))
	assert.NotContains(t, outboxed(t, h), "e2", "stopped")
}
