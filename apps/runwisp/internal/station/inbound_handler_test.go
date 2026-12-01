// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newTestHandler is a handler over a fake runner and an in-memory run store
// whose stored updates land in *updates.
func newTestHandler(t *testing.T) (*InboundHandler, *fakeTaskRunner, *memRuns, *[]*protocol.ExecutionUpdate) {
	t.Helper()
	runner := &fakeTaskRunner{tasks: map[string]*model.Task{}}
	runs := &memRuns{}
	var updates []*protocol.ExecutionUpdate
	h := NewInboundHandler(InboundHandlerDeps{
		TaskManager:  runner,
		RunRepo:      runs,
		LogDir:       t.TempDir(),
		Availability: executor.Availability{Shell: executor.BackendStatus{Available: true}},
		AppendUpdate: func(u *protocol.ExecutionUpdate) { updates = append(updates, u) },
		Uploader:     NewLogUploader(nil, runs, t.TempDir(), time.Now, nil),
		Tracker:      NewExecutionTracker(),
	})
	return h, runner, runs, &updates
}

func shellDispatch(id string) protocol.ExecutionDispatch {
	return protocol.ExecutionDispatch{ExecutionID: id, TaskID: "t", Spec: []byte(`{"type":"shell","script":"true"}`), LogUpload: protocol.LogUploadArchive}
}

func TestDispatch_FinishedDuplicateStoresItsUpdateAgain(t *testing.T) {
	h, runner, runs, updates := newTestHandler(t)
	runs.put(finishedRun("e1", "station-t"))

	require.NoError(t, h.HandleExecutionDispatch(t.Context(), shellDispatch("e1")))
	assert.Empty(t, runner.triggeredIDs(), "a known execution never runs twice")
	require.Len(t, *updates, 1)
	assert.Equal(t, protocol.ExecutionStatusFinished, (*updates)[0].Status)
	assert.True(t, h.tracker.Reserve("e1"), "the duplicate holds no reservation")
}

func TestDispatch_TriggerErrors(t *testing.T) {
	h, runner, _, _ := newTestHandler(t)

	// The run exists and already ended (skipped): accepted; its finished
	// update says why.
	runner.trigRun, runner.trigErr = &model.Run{ID: "r1"}, errors.New("skipped: overlap")
	require.NoError(t, h.HandleExecutionDispatch(t.Context(), shellDispatch("e1")))

	// No run at all: refused, and the id can be dispatched again.
	runner.trigRun, runner.trigErr = nil, errors.New("task is disabled")
	err := h.HandleExecutionDispatch(t.Context(), shellDispatch("e2"))
	se, ok := errors.AsType[*StationError](err)
	require.True(t, ok)
	assert.Equal(t, protocol.ErrorCodeConflict, se.Code)
	assert.True(t, h.tracker.Reserve("e2"))

	// Inputs that don't fit the task's params are the station's mistake.
	runner.trigErr = fmt.Errorf("%w: unknown parameter %q", runtime.ErrInvalidParams, "x")
	se, ok = errors.AsType[*StationError](h.HandleExecutionDispatch(t.Context(), shellDispatch("e3")))
	require.True(t, ok)
	assert.Equal(t, protocol.ErrorCodeInvalid, se.Code)
}

func TestDispatch_LogUpload(t *testing.T) {
	h, runner, _, _ := newTestHandler(t)
	runner.trigRun = &model.Run{ID: "r1"}
	for id, mode := range map[string]protocol.LogUpload{
		"none": protocol.LogUploadNone, "archive": protocol.LogUploadArchive, "stream": protocol.LogUploadStream,
	} {
		d := shellDispatch(id)
		d.LogUpload = mode
		require.NoError(t, h.HandleExecutionDispatch(t.Context(), d))
	}
	assert.False(t, h.uploader.isPending("none"), "none keeps the log here")
	assert.True(t, h.uploader.isPending("archive"))
	assert.False(t, h.uploader.wantsStream("archive"))
	assert.True(t, h.uploader.wantsStream("stream"))

	// An unknown mode is refused before a run exists, never run as archive.
	for mode, code := range map[protocol.LogUpload]protocol.ErrorCode{"teleport": protocol.ErrorCodeUnsupported, "": protocol.ErrorCodeInvalid} {
		d := shellDispatch("odd")
		d.LogUpload = mode
		se, ok := errors.AsType[*StationError](h.HandleExecutionDispatch(t.Context(), d))
		require.True(t, ok, "%q", mode)
		assert.Equal(t, code, se.Code, "%q", mode)
	}
	assert.False(t, h.uploader.isPending("odd"))
	assert.NotContains(t, runner.triggeredIDs(), "odd")
}

func TestDispatch_UnknownExecTypeIsUnsupported(t *testing.T) {
	h, _, _, _ := newTestHandler(t)
	d := shellDispatch("e1")
	d.Spec = []byte(`{"type":"teleport"}`)
	err := h.HandleExecutionDispatch(t.Context(), d)
	se, ok := errors.AsType[*StationError](err)
	require.True(t, ok)
	assert.Equal(t, protocol.ErrorCodeUnsupported, se.Code)
}

func TestStop(t *testing.T) {
	h, _, runs, _ := newTestHandler(t)

	err := h.HandleExecutionStop(t.Context(), protocol.ExecutionStop{ExecutionID: "nope"})
	se, ok := errors.AsType[*StationError](err)
	require.True(t, ok)
	assert.Equal(t, protocol.ErrorCodeNotFound, se.Code)

	runs.put(finishedRun("done", "t"))
	assert.NoError(t, h.HandleExecutionStop(t.Context(), protocol.ExecutionStop{ExecutionID: "done"}), "stopping a finished execution already holds")

	_, err = requireExecutionID("  ")
	require.Error(t, err)
}
