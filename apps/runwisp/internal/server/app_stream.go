// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/sse"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/channel/inapp"
)

// appStreamPingInterval is the keepalive on an idle app stream, and so the longest
// gap between sends.
const appStreamPingInterval = 30 * time.Second

// huma sets sse.WriteTimeout as a deadline at each send and never clears it, so it
// really caps the gap between sends. Its 5s default would reset idle streams. It
// is a global, set once here to avoid a race between servers in tests.
func init() {
	sse.WriteTimeout = 2 * appStreamPingInterval
}

// AppStreamInput carries the resume cursor. A browser resends Last-Event-ID when
// it reconnects, but a new EventSource (another tab taking over) can't, so it
// passes the last id as a query param. The header wins.
type AppStreamInput struct {
	LastEventID    string `header:"Last-Event-ID" doc:"Native SSE resume cursor; takes precedence over the lastEventId query"`
	LastEventQuery string `query:"lastEventId" doc:"Explicit resume id for a fresh EventSource whose native Last-Event-ID is empty (cross-tab leader handoff)"`
}

// resolveResumeID returns 0, live events only, when neither value is valid.
func resolveResumeID(header, query string) int {
	if n, ok := parseResumeID(header); ok {
		return int(n)
	}
	if n, ok := parseResumeID(query); ok {
		return int(n)
	}
	return 0
}

func (srv *Server) registerAppStreamSSE(api huma.API) {
	sse.Register(api, huma.Operation{
		OperationID: "streamAppEvents",
		Method:      http.MethodGet,
		Path:        "/api/events/stream",
		Summary:     "Stream live application events",
		Description: "Single Server-Sent Events feed the web UI holds open per tab: run lifecycle events, periodic system resource samples, config-staleness flips, task-list changes (a schedule paused or resumed, a service stopped or started, a reload applied), and in-app notifications. Each event carries an id that grows within a daemon run and never repeats across restarts; a reconnecting client resumes from Last-Event-ID (or the lastEventId query) and replays what it missed. If the cursor cannot be satisfied (the daemon restarted, or more events passed than the replay buffer holds), or in-app notifications are on (they are not replayed), a resync event follows the first ping: events were lost, so refetch state over REST. Ping and resync carry no id.",
		Tags:        []string{"Runs"},
		Errors:      []int{http.StatusServiceUnavailable},
		Middlewares: srv.streamGate(api, nil),
	}, map[string]any{
		"run.created":                      RunCreatedEvent{},
		"run.started":                      RunStartedEvent{},
		"run.completed":                    RunCompletedEvent{},
		"run.failed":                       RunFailedEvent{},
		"run.updated":                      RunUpdatedEvent{},
		"run.deleted":                      RunDeletedSSEEvent{},
		"system":                           SystemSampleSSEEvent{},
		"config.stale":                     ConfigStaleSSEEvent{},
		"tasks.changed":                    TasksChangedSSEEvent{},
		inapp.UpdateTypeCreated:            NotificationCreatedEvent{},
		inapp.UpdateTypeUpdated:            NotificationUpdatedEvent{},
		inapp.UpdateTypeUnreadCountChanged: NotificationUnreadCountEvent{},
		"ping":                             PingEvent{},
		"resync":                           ResyncEvent{},
	}, srv.appStreamHandler)
}

// appStreamHandler puts bus events, notifications and pings on one connection, so
// a browser tab needs a single EventSource.
func (srv *Server) appStreamHandler(ctx context.Context, input *AppStreamInput, send sse.Sender) {
	ctx, cancelShutdown := srv.withShutdown(ctx)
	defer cancelShutdown()

	// Subscribe before any write. The ping and the replay can block on the
	// network, and a new client or the notification hub has no replay, so what is
	// published meanwhile would be lost. Clients take the ping as "connected":
	// everything after it must reach them.
	var notifyCh <-chan inapp.Update
	if srv.opts.NotificationHub != nil {
		nsub, unsubscribe := srv.opts.NotificationHub.Subscribe()
		defer unsubscribe()
		notifyCh = nsub.Channel()
	}

	resumeID := resolveResumeID(input.LastEventID, input.LastEventQuery)
	replay, sub, unsub := srv.appEvents.subscribe(resumeID)
	defer unsub()

	// Sends the headers before the first real event. No id, so it doesn't move
	// the browser's lastEventId.
	if err := send(sse.Message{Data: PingEvent{}}); err != nil {
		return
	}

	// Events were lost that no replay restores: the cursor is gone (restart, or
	// too long a gap), or a client resumes while notifications, which have no ids
	// or replay, are on. No id, like the ping.
	if sub.resync || (resumeID > 0 && notifyCh != nil) {
		if err := send(sse.Message{Data: ResyncEvent{}}); err != nil {
			return
		}
	}

	for _, e := range replay {
		if err := send(sse.Message{IDString: strconv.Itoa(e.id), Data: toSSEEventData(e.ev)}); err != nil {
			return
		}
	}

	srv.pumpAppStream(ctx, sub, notifyCh, send)
}

// pumpAppStream relays events until ctx ends, the subscriber overflows or a send
// fails. notifyCh is nil when notify is off, and then never fires.
func (srv *Server) pumpAppStream(ctx context.Context, sub *appSub, notifyCh <-chan inapp.Update, send sse.Sender) {
	ticker := time.NewTicker(appStreamPingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-sub.dead:
			// The client fell behind. Drop it, so it reconnects and replays.
			return
		case e := <-sub.ch:
			if err := send(sse.Message{IDString: strconv.Itoa(e.id), Data: toSSEEventData(e.ev)}); err != nil {
				return
			}
		case u, ok := <-notifyCh:
			if !ok {
				notifyCh = nil
				continue
			}
			// No id: notifications aren't part of the resumable sequence.
			if err := send(sse.Message{Data: notifyUpdateToPayload(u)}); err != nil {
				return
			}
		case <-ticker.C:
			if err := send(sse.Message{Data: PingEvent{}}); err != nil {
				return
			}
		}
	}
}

// toSSEEventData wraps an event in the type huma/sse derives its name from.
func toSSEEventData(event events.Event) any {
	switch d := event.Data.(type) {
	case events.RunDeletedEvent:
		return RunDeletedSSEEvent(d)
	case events.SystemSampleEvent:
		return SystemSampleSSEEvent{Sample: d.Sample, Uptime: d.Uptime, Tasks: d.Tasks, Runs: d.Runs, OutputLines: d.OutputLines}
	case events.ConfigStaleEvent:
		return ConfigStaleSSEEvent{Stale: d.Stale}
	case events.TasksChangedEvent:
		return TasksChangedSSEEvent{}
	case events.RunEvent:
		body := RunEventBody{Run: d.Run, Error: d.Error}
		switch event.Type {
		case events.EventRunCreated:
			return RunCreatedEvent(body)
		case events.EventRunStarted:
			return RunStartedEvent(body)
		case events.EventRunCompleted:
			return RunCompletedEvent(body)
		case events.EventRunFailed:
			return RunFailedEvent(body)
		default:
			return RunUpdatedEvent(body)
		}
	}
	return RunUpdatedEvent{}
}
