// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
	"golang.org/x/sys/unix"
)

// ExecutionTracker holds the station executions this daemon accepted and that
// haven't finished yet. Finished ones live on in the outbox until acked.
type ExecutionTracker struct {
	mu sync.Mutex
	// live maps each execution to accepted or running. accepted covers the time
	// until the run is persisted: without it a duplicate dispatch arriving then
	// would start a second run.
	live map[string]protocol.ExecutionStatus
	// stopped holds when a stop came for an execution the daemon didn't have.
	stopped map[string]time.Time
}

func NewExecutionTracker() *ExecutionTracker {
	return &ExecutionTracker{live: map[string]protocol.ExecutionStatus{}, stopped: map[string]time.Time{}}
}

// A stop travels a different queue than its dispatch and can arrive first. It
// is remembered, so the dispatch that follows doesn't run.
const (
	earlyStopTTL  = 10 * time.Minute
	maxEarlyStops = 1024
)

// RememberStop records an early stop. Past maxEarlyStops the oldest is
// forgotten.
func (t *ExecutionTracker) RememberStop(executionID string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	maps.DeleteFunc(t.stopped, func(_ string, at time.Time) bool { return now.Sub(at) >= earlyStopTTL })
	if len(t.stopped) >= maxEarlyStops {
		// ponytail: O(n) scan per insert past the cap; n is bounded at 1024.
		oldest, oldestAt := "", now
		for id, at := range t.stopped {
			if !at.After(oldestAt) {
				oldest, oldestAt = id, at
			}
		}
		delete(t.stopped, oldest)
	}
	t.stopped[executionID] = now
}

// StoppedEarly reports whether a stop came within earlyStopTTL before the
// dispatch. The record stays, so a repeated dispatch doesn't run either.
func (t *ExecutionTracker) StoppedEarly(executionID string, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	at, ok := t.stopped[executionID]
	return ok && now.Sub(at) < earlyStopTTL
}

// Reserve claims executionID for a dispatch; false means a duplicate. Release
// it if the dispatch is rejected before a run exists; Remove frees it at the
// end.
func (t *ExecutionTracker) Reserve(executionID string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.live[executionID]; ok {
		return false
	}
	t.live[executionID] = protocol.ExecutionStatusAccepted
	return true
}

func (t *ExecutionTracker) Release(executionID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.live[executionID] == protocol.ExecutionStatusAccepted {
		delete(t.live, executionID)
	}
}

func (t *ExecutionTracker) TrackRunning(executionID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.live[executionID] = protocol.ExecutionStatusRunning
}

func (t *ExecutionTracker) Known(executionID string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.live[executionID]
	return ok
}

// findExecutionRun returns the run dispatched under id, else, when isService
// accepts it, the service instance's run with that run id.
func findExecutionRun(ctx context.Context, runs ExternalRunGetter, id string, isService func(*model.Run) bool) (*model.Run, error) {
	run, err := runs.GetRunByExecutionID(ctx, id)
	if !errors.Is(err, storage.ErrNotFound) {
		return run, err
	}
	run, err = runs.GetRun(ctx, id)
	if err != nil {
		return nil, err
	}
	if run.ExecutionID != nil || !isService(run) {
		return nil, storage.ErrNotFound
	}
	return run, nil
}

func (t *ExecutionTracker) Remove(executionID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.live, executionID)
}

// maxInventory keeps hello far under the station's frame limit. A service in a
// crash loop piles up finished runs while the daemon is offline, and a hello
// over the limit could never reconnect.
const maxInventory = 4096

// Inventory lists the executions for hello: the live ones, then those with an
// unacked finished update, up to maxInventory. An outboxed one that is neither
// was lost, so it is left out. Never nil, so it marshals as an array.
func (t *ExecutionTracker) Inventory(inOutbox []storage.OutboxExecution) []protocol.InventoryEntry {
	t.mu.Lock()
	live := maps.Clone(t.live)
	t.mu.Unlock()
	out := make([]protocol.InventoryEntry, 0, len(live))
	for _, id := range slices.Sorted(maps.Keys(live)) {
		out = append(out, protocol.InventoryEntry{ExecutionID: id, Status: live[id]})
	}
	for _, e := range inOutbox {
		if len(out) >= maxInventory {
			break
		}
		if _, isLive := live[e.ExecutionID]; !isLive && e.Finished {
			out = append(out, protocol.InventoryEntry{ExecutionID: e.ExecutionID, Status: protocol.ExecutionStatusFinished})
		}
	}
	return out
}

// executionIDOf is the id the station knows run by: the dispatch's execution
// id, or the run's own id for a service instance.
func executionIDOf(run *model.Run) string {
	if run.ExecutionID != nil {
		return *run.ExecutionID
	}
	return run.ID
}

// executionUpdate returns nil for a run that is neither running nor ended. A
// service run also names its task and instance, so the station can record a run
// it never dispatched.
func executionUpdate(run *model.Run) *protocol.ExecutionUpdate {
	if run == nil {
		return nil
	}
	update := &protocol.ExecutionUpdate{ExecutionID: executionIDOf(run), StartedAt: unixMs(run.StartedAt)}
	if run.ExecutionID == nil {
		update.TaskName = run.TaskName
		update.Instance = new(run.InstanceIndex)
	}
	switch {
	case run.Status == model.PhaseRunning:
		update.Status = protocol.ExecutionStatusRunning
		return update
	case run.Status.IsTerminal() && run.EndReason != nil:
	default:
		return nil
	}
	update.Status = protocol.ExecutionStatusFinished
	update.FinishedAt = unixMs(run.EndedAt)
	update.Reason = protocol.EndReason(*run.EndReason)
	update.IsFailure = new(run.IsFailure)
	// The exit code is only the process's own: a run that never started, or
	// one a signal killed, has none, and the signal is sent instead.
	if run.ExitCode() >= 0 {
		update.ExitCode = new(run.ExitCode())
	}
	if run.Signal > 0 {
		update.Signal = signalName(run.Signal)
	}
	if run.PeakMemoryBytes != nil || run.CPUTimeMs != nil {
		update.Usage = &protocol.ExecutionUsage{PeakMemoryBytes: run.PeakMemoryBytes, CpuTimeMs: run.CPUTimeMs, MemoryKibSeconds: run.MemoryKiBSeconds}
	}
	return update
}

// signalName returns the name, since numbers differ between platforms; a signal
// without one goes out as SIG<n>.
func signalName(n int) string {
	if name := unix.SignalName(syscall.Signal(n)); name != "" {
		return name
	}
	return "SIG" + strconv.Itoa(n)
}
