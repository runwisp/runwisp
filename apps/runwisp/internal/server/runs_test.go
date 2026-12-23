// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/sse"
	"github.com/oklog/ulid/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/channel/inapp"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil/fakeclock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// TestSSEWriteTimeoutCoversPingInterval guards against sse.WriteTimeout
// (a per-send write deadline huma never clears, so it's really "max gap
// between sends") being shorter than the app stream's own keepalive cadence
// — that raced the write deadline against the periodic system sample and
// reset idle HTTP/2 connections every few seconds.
func TestSSEWriteTimeoutCoversPingInterval(t *testing.T) {
	assert.Greater(t, sse.WriteTimeout, appStreamPingInterval)
}

func TestToSSEEventData_RunDeletedHappyPath(t *testing.T) {
	in := events.Event{
		Type: events.EventRunDeleted,
		Data: events.RunDeletedEvent{RunID: "r-1", TaskName: "t"},
	}
	got := toSSEEventData(in)
	d, ok := got.(RunDeletedSSEEvent)
	if !ok {
		t.Fatalf("type = %T, want RunDeletedSSEEvent", got)
	}
	assert.Equal(t, "r-1", d.RunID)
	assert.Equal(t, "t", d.TaskName)
}

func TestToSSEEventData_UnmappedDataFallsBackToUpdated(t *testing.T) {
	// Data with no SSE wrapper of its own falls back to a zero RunUpdatedEvent.
	in := events.Event{Type: events.EventLogDiskPressure, Data: events.LogDiskPressureEvent{}}
	got := toSSEEventData(in)
	if _, ok := got.(RunUpdatedEvent); !ok {
		t.Fatalf("type = %T, want RunUpdatedEvent", got)
	}
}

func TestToSSEEventData_DispatchesByEventType(t *testing.T) {
	re := events.RunEvent{Run: &model.Run{ID: "r-9"}}
	cases := []struct {
		name string
		typ  events.EventType
		// match func: returns true when got is the expected wrapper
		want func(any) bool
	}{
		{"created", events.EventRunCreated, func(v any) bool { _, ok := v.(RunCreatedEvent); return ok }},
		{"started", events.EventRunStarted, func(v any) bool { _, ok := v.(RunStartedEvent); return ok }},
		{"completed", events.EventRunCompleted, func(v any) bool { _, ok := v.(RunCompletedEvent); return ok }},
		{"failed", events.EventRunFailed, func(v any) bool { _, ok := v.(RunFailedEvent); return ok }},
		{"updated", events.EventRunUpdated, func(v any) bool { _, ok := v.(RunUpdatedEvent); return ok }},
		// Unknown event type with valid RunEvent data falls through to default → RunUpdatedEvent.
		{"unknown_default", events.EventType("run.bogus"), func(v any) bool { _, ok := v.(RunUpdatedEvent); return ok }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := toSSEEventData(events.Event{Type: tc.typ, Data: re})
			if !tc.want(got) {
				t.Fatalf("type = %T did not match expected wrapper", got)
			}
		})
	}
}

// Regression: appStreamHandler must subscribe to the notify hub before
// flushing the appEvents replay backlog, so a notification published while
// that flush is still in progress queues in the subscriber's own buffered
// channel instead of reaching zero subscribers and vanishing. This drives the
// handler directly with a send() that deterministically blocks partway
// through the replay loop, publishes to the hub while blocked there, and
// confirms the update still reaches the stream once the loop resumes.
func TestAppStreamHandler_NotifyHubSubscribedBeforeReplayFlush(t *testing.T) {
	s, _, _, _ := setupServer(t)
	hub := inapp.NewHub(32)
	s.opts.NotificationHub = hub

	// Two ring events give the replay loop below a non-empty backlog: an
	// empty backlog (a fresh, non-reconnecting client) completes instantly and
	// never gives a concurrent publish a window to land in.
	s.opts.EventBus.Publish(events.EventRunCreated, events.RunEvent{Run: &model.Run{ID: ulid.Make().String()}})
	s.opts.EventBus.Publish(events.EventRunCreated, events.RunEvent{Run: &model.Run{ID: ulid.Make().String()}})

	var mu sync.Mutex
	var messages []sse.Message
	replayBlocked := make(chan struct{})
	release := make(chan struct{})
	callCount := 0
	fakeSend := func(msg sse.Message) error {
		mu.Lock()
		messages = append(messages, msg)
		callCount++
		n := callCount
		mu.Unlock()
		if n == 2 { // call 1 = initial ping, call 2 = the first (only) replay event
			close(replayBlocked)
			<-release
		}
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		s.appStreamHandler(ctx, &AppStreamInput{LastEventID: "1"}, fakeSend)
		close(done)
	}()

	<-replayBlocked
	// If the hub was already subscribed at this point (the fix), this queues
	// in the subscriber's buffered channel. Before the fix, notifyHub.Subscribe
	// only ran after this whole replay loop returned, so the publish would find
	// zero subscribers and be dropped for good.
	hub.Publish(inapp.Update{Type: inapp.UpdateTypeUnreadCountChanged, UnreadCount: 7})
	close(release)

	// Give pumpAppStream a beat to drain the queued update, then end the stream.
	time.Sleep(50 * time.Millisecond)
	cancel()
	<-done

	mu.Lock()
	defer mu.Unlock()
	for _, m := range messages {
		if _, ok := m.Data.(NotificationUnreadCountEvent); ok {
			return
		}
	}
	t.Fatalf("notification published during the replay flush never reached the stream; messages: %+v", messages)
}

// Regression: the initial ping is a client's "connected" signal (the e2e
// harness and CLI wait for it before triggering anything), and a fresh client
// has no Last-Event-ID so gets no replay. The handler must therefore already
// be subscribed to appEvents when that ping goes out: it used to subscribe
// after, so an event published between the two reached zero subscribers and
// was lost (seen as TestGoldenPathFireAppearsInAPILogAndSSE missing its
// run.created). The fake send publishes synchronously from inside the ping.
func TestAppStreamHandler_SubscribedBeforeInitialPing(t *testing.T) {
	s, _, _, _ := setupServer(t)

	runID := ulid.Make().String()
	var mu sync.Mutex
	var messages []sse.Message
	first := true
	fakeSend := func(msg sse.Message) error {
		mu.Lock()
		messages = append(messages, msg)
		isFirst := first
		first = false
		mu.Unlock()
		if isFirst {
			s.opts.EventBus.Publish(events.EventRunCreated, events.RunEvent{Run: &model.Run{ID: runID}})
		}
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		s.appStreamHandler(ctx, &AppStreamInput{}, fakeSend)
		close(done)
	}()

	assert.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, m := range messages {
			if e, ok := m.Data.(RunCreatedEvent); ok && e.Run != nil && e.Run.ID == runID {
				return true
			}
		}
		return false
	}, 2*time.Second, 10*time.Millisecond, "run.created published right after the initial ping never reached the stream")
	cancel()
	<-done
}

// collectStreamMessages runs appStreamHandler against s with the given cursor
// and returns what it sent once it has had time to go quiet.
func collectStreamMessages(t *testing.T, s *Server, input *AppStreamInput) []sse.Message {
	t.Helper()
	var mu sync.Mutex
	var messages []sse.Message
	send := func(msg sse.Message) error {
		mu.Lock()
		messages = append(messages, msg)
		mu.Unlock()
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.appStreamHandler(ctx, input, send)
		close(done)
	}()
	time.Sleep(100 * time.Millisecond)
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	return messages
}

func TestAppStreamHandler_ResyncAfterPingWhenCursorUnsatisfiable(t *testing.T) {
	s, _, _, _ := setupServer(t)
	boot := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	s.appEvents = newAppEventLog(fakeclock.New(boot).Now)
	s.appEvents.ingest(events.Event{Type: events.EventRunCreated, Data: events.RunEvent{Run: &model.Run{ID: ulid.Make().String()}}})

	// A cursor from a previous boot (ids used to restart at 1).
	msgs := collectStreamMessages(t, s, &AppStreamInput{LastEventID: "5000"})
	require.GreaterOrEqual(t, len(msgs), 2)
	require.IsType(t, PingEvent{}, msgs[0].Data)
	require.IsType(t, ResyncEvent{}, msgs[1].Data)
	require.Empty(t, msgs[1].IDString, "resync is outside the event sequence, like ping")
}

// Notifications ride the stream without ids or replay, so any resume while
// they are on (a reconnect or a cross-tab leader handoff) may have missed one:
// the client is told to resync even when the event ring covers its cursor.
func TestAppStreamHandler_ResumeWithNotificationsResyncs(t *testing.T) {
	s, _, _, _ := setupServer(t)
	s.opts.NotificationHub = inapp.NewHub(32)
	s.appEvents = newAppEventLog(fakeclock.New(time.Unix(0, 0)).Now)
	s.appEvents.ingest(events.Event{Type: events.EventRunCreated, Data: events.RunEvent{Run: &model.Run{ID: ulid.Make().String()}}})

	msgs := collectStreamMessages(t, s, &AppStreamInput{LastEventID: "1"})
	require.GreaterOrEqual(t, len(msgs), 2)
	require.IsType(t, ResyncEvent{}, msgs[1].Data)

	for _, m := range collectStreamMessages(t, s, &AppStreamInput{}) {
		require.NotEqual(t, ResyncEvent{}, m.Data, "a fresh client seeds over REST, no resync")
	}
}

func TestAppStreamHandler_NoResyncForSatisfiableCursor(t *testing.T) {
	s, _, _, _ := setupServer(t)
	s.appEvents = newAppEventLog(fakeclock.New(time.Unix(0, 0)).Now)
	for range 3 {
		s.appEvents.ingest(events.Event{Type: events.EventRunCreated, Data: events.RunEvent{Run: &model.Run{ID: ulid.Make().String()}}})
	}
	for _, input := range []*AppStreamInput{{}, {LastEventID: "1"}, {LastEventQuery: "3"}} {
		for _, m := range collectStreamMessages(t, s, input) {
			require.NotEqual(t, ResyncEvent{}, m.Data, "cursor %+v", input)
		}
	}
}

func TestHumaGetRunActivity(t *testing.T) {
	t.Run("explicit since goes through", func(t *testing.T) {
		repo := new(testutil.MockRunRepository)
		srv := &Server{opts: Options{DB: repo}}
		since := time.Date(2026, 6, 2, 9, 0, 0, 0, time.UTC)
		want := &model.RunActivity{Since: since, Buckets: make([]model.RunActivityBucket, 3)}
		repo.On("GetRunActivity", mock.Anything, since, 3).Return(want, nil)

		out, err := srv.humaGetRunActivity(context.Background(), &RunActivityInput{Since: since, Hours: 3})
		require.NoError(t, err)
		assert.Equal(t, *want, out.Body)
	})

	t.Run("zero since defaults to the hour hours-1 back", func(t *testing.T) {
		repo := new(testutil.MockRunRepository)
		srv := &Server{opts: Options{DB: repo}}
		repo.On("GetRunActivity", mock.Anything, mock.MatchedBy(func(since time.Time) bool {
			first := time.Now().Truncate(time.Hour).Add(-23 * time.Hour)
			return since.Equal(first) || since.Equal(first.Add(-time.Hour)) // an hour boundary may pass mid-test
		}), 24).Return(&model.RunActivity{}, nil)

		_, err := srv.humaGetRunActivity(context.Background(), &RunActivityInput{Hours: 24})
		require.NoError(t, err)
		repo.AssertExpectations(t)
	})

	t.Run("a failed query is a 500", func(t *testing.T) {
		repo := new(testutil.MockRunRepository)
		srv := &Server{opts: Options{DB: repo}}
		repo.On("GetRunActivity", mock.Anything, mock.Anything, 24).Return(nil, assert.AnError)

		_, err := srv.humaGetRunActivity(context.Background(), &RunActivityInput{Hours: 24})
		var se huma.StatusError
		require.ErrorAs(t, err, &se)
		assert.Equal(t, http.StatusInternalServerError, se.GetStatus())
	})
}
