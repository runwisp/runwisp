// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"context"
	"log/slog"
	"sync"

	"github.com/runwisp/runwisp/apps/runwisp/internal/crashguard"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// EventBridge turns runtime events into station traffic: execution updates
// into the outbox, service lifecycle changes into service:status.
type EventBridge struct {
	client        *Client
	mu            sync.Mutex
	unsubscribers []func()
}

func NewEventBridge(client *Client) *EventBridge {
	return &EventBridge{client: client}
}

// Start subscribes to the run lifecycle. ctx bounds only log archival; updates
// are still stored after it ends, through the shutdown drain.
func (b *EventBridge) Start(ctx context.Context) {
	handle := func(e events.Event) { b.handleRunEvent(ctx, e) }
	bus := b.client.deps.EventBus
	b.mu.Lock()
	defer b.mu.Unlock()
	b.unsubscribers = append(b.unsubscribers,
		bus.Subscribe(events.EventRunStarted, handle),
		bus.Subscribe(events.EventRunCompleted, handle),
		bus.Subscribe(events.EventRunFailed, handle),
	)
}

func (b *EventBridge) Shutdown() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, unsubscribe := range b.unsubscribers {
		unsubscribe()
	}
	b.unsubscribers = nil
}

// handleRunEvent runs on the publisher's goroutine, so the finished update is
// stored before the run leaves the tracker and hello never misses it in
// between.
func (b *EventBridge) handleRunEvent(ctx context.Context, event events.Event) {
	runEvent, ok := event.Data.(events.RunEvent)
	if !ok || runEvent.Run == nil {
		return
	}
	run := runEvent.Run

	// A service instance's run is known to the station by its run id. Any other run
	// without a dispatch (a local one) stays off the station.
	service := run.ExecutionID == nil
	if service {
		if !b.client.handler.isServiceRun(run) {
			return
		}
		if sess := b.client.current(); sess != nil {
			sess.serviceChanged(run.TaskName)
		}
	}
	update := executionUpdate(run)
	if update == nil {
		return
	}
	executionID := update.ExecutionID
	running := run.Status == model.PhaseRunning
	if running {
		// Tracked first: RetryPending leaves a live execution's log alone.
		b.client.tracker.TrackRunning(executionID)
	}
	if service {
		// Recorded before the update, and only when the service wants an upload: the
		// station refuses one it didn't ask for.
		if mode := b.client.handler.serviceLogUploadFor(run.TaskName); mode != protocol.LogUploadNone {
			if err := b.client.uploader.RegisterDispatch(context.WithoutCancel(ctx), executionID, mode == protocol.LogUploadStream); err != nil {
				slog.Warn("failed to record the service run's log for archival", "executionId", executionID, "err", err)
			}
		}
	}
	b.client.resumeMu.Lock()
	b.client.appendUpdate(update)
	b.client.resumeMu.Unlock()

	if running {
		logFilePath := logutil.ResolveRunLogPath(b.client.deps.LogDir, run.TaskName, run.ID, run.CreatedAt)
		b.client.uploader.StartStream(ctx, executionID, logFilePath)
		return
	}
	b.client.tracker.Remove(executionID)
	// The upload can take a while, and execute must return to free its concurrency
	// slot.
	go b.finalizeRun(ctx, run)
}

// finalizeRun archives a finished run's log. The second finished update carries
// the archive; the station keeps the first one's outcome.
func (b *EventBridge) finalizeRun(ctx context.Context, run *model.Run) {
	defer crashguard.Guard()
	// Stop streaming before the archive removes the log file it tails.
	chunks := b.client.uploader.StopStream(ctx, executionIDOf(run))
	b.client.uploader.Archive(ctx, run, chunks)
}
