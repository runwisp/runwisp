// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package notify

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
)

// SyntheticIngester receives delivery-failure events (the in-app Coalescer). It
// bypasses the router, which prevents cycles: a Slack failure must never be
// routed to Slack.
type SyntheticIngester interface {
	IngestSynthetic(ev *Event)
}

// TaskResetter is a channel that groups repeats of an event. ResetTask closes a
// task's open failure groups, so the next failure pages again. It is called on
// every success, whether or not a route sent it to that channel.
type TaskResetter interface {
	ResetTask(ctx context.Context, task string)
}

// delivery is one queued item. deliver is false for a success queued only so a
// TaskResetter sees it in order with the failures around it.
type delivery struct {
	ev      *Event
	deliver bool
}

type dispatcher struct {
	router   *Router
	channels map[string]Channel
	clock    func() time.Time
	failures SyntheticIngester
	logger   *slog.Logger

	queues  map[string]chan delivery
	workers sync.WaitGroup

	droppedAction atomic.Uint64
}

func newDispatcher(router *Router, channels map[string]Channel, queueSize int, clock func() time.Time, failures SyntheticIngester, logger *slog.Logger) *dispatcher {
	if queueSize <= 0 {
		queueSize = DefaultActionQueueSize
	}
	queues := make(map[string]chan delivery, len(channels))
	for id := range channels {
		queues[id] = make(chan delivery, queueSize)
	}
	return &dispatcher{
		router:   router,
		channels: channels,
		clock:    clock,
		failures: failures,
		logger:   logger,
		queues:   queues,
	}
}

func (d *dispatcher) startWorkers(ctx context.Context) {
	for id, c := range d.channels {
		queue := d.queues[id]
		d.workers.Add(1)
		go d.worker(ctx, id, c, queue)
	}
}

// dispatch queues ev for every matching channel, and a success also for every
// TaskResetter the route skipped. A full queue drops its oldest event.
func (d *dispatcher) dispatch(ev *Event) {
	routed := d.router.Route(ev)
	for _, c := range routed {
		d.enqueue(c.ID(), delivery{ev: ev, deliver: true})
	}
	if ev.Kind != KindRunSucceeded {
		return
	}
	for id, c := range d.channels {
		if _, ok := c.(TaskResetter); ok && !slices.ContainsFunc(routed, func(r Channel) bool { return r.ID() == id }) {
			d.enqueue(id, delivery{ev: ev})
		}
	}
}

func (d *dispatcher) enqueue(id string, item delivery) {
	queue, ok := d.queues[id]
	if !ok {
		return
	}
	events.SendDropOldest(queue, item, func() {
		d.droppedAction.Add(1)
		d.logger.Warn("notify dispatcher queue full; dropping oldest",
			"action", id, "kind", string(item.ev.Kind))
	})
}

func (d *dispatcher) closeQueues() {
	for _, q := range d.queues {
		close(q)
	}
}

func (d *dispatcher) worker(ctx context.Context, id string, ch Channel, queue <-chan delivery) {
	defer d.workers.Done()
	resetter, _ := ch.(TaskResetter)
	for {
		select {
		case <-ctx.Done():
			return
		case item, ok := <-queue:
			if !ok {
				return
			}
			if resetter != nil && item.ev.Kind == KindRunSucceeded {
				resetter.ResetTask(ctx, item.ev.TaskName)
			}
			if item.deliver {
				d.executeOne(ctx, id, ch, item.ev)
			}
		}
	}
}

func (d *dispatcher) executeOne(ctx context.Context, id string, ch Channel, ev *Event) {
	defer func() {
		if r := recover(); r != nil {
			d.logger.Error("notify channel panicked", "channel", id, "panic", r)
		}
	}()
	err := ch.Execute(ctx, ev)
	if err == nil {
		return
	}
	if cErr := ctx.Err(); cErr != nil && errors.Is(err, cErr) {
		// Shutdown cancelled the worker's ctx: not a delivery failure. The sentinel
		// alone isn't enough, since an HTTP timeout is also DeadlineExceeded and must
		// be reported.
		return
	}
	if d.failures == nil {
		d.logger.Error("notify delivery exhausted retries", "action", id, "cause", err.Error())
		return
	}
	ReportDeliveryFailure(d.failures, d.clock, id, ev, err)
	d.logger.Error("notify delivery exhausted retries; surfacing in-app",
		"action", id, "cause", err.Error())
}

func (d *dispatcher) DroppedActionCount() uint64 {
	return d.droppedAction.Load()
}

// ReportDeliveryFailure puts a permanently failed delivery in the in-app inbox.
// Exported for the outbound coalescer, which delivers its window-close
// summaries outside the dispatcher.
func ReportDeliveryFailure(sink SyntheticIngester, clock func() time.Time, actionID string, original *Event, cause error) {
	syn := &Event{
		ID:        ulid.Make().String(),
		Kind:      KindNotifyDeliveryFailed,
		Severity:  SevWarn,
		Timestamp: clock(),
		Reason:    cause.Error(),
		Extra: map[string]any{
			"channel": actionID,
		},
	}
	if original != nil {
		syn.TaskName = original.TaskName
		syn.Extra["original_kind"] = string(original.Kind)
		syn.Extra["task_name"] = original.TaskName
	}
	sink.IngestSynthetic(syn)
}
