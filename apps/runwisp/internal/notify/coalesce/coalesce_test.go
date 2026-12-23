// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package coalesce

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/testutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil/await"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil/fakeclock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCoalesce_ID_DelegatesToInner(t *testing.T) {
	inner := testutil.NewFakeChannel("slack-ops")
	c := New(inner, Config{Window: time.Hour, CoalesceLimit: 10}, fakeclock.New(time.Unix(0, 0)).Now, slog.Default(), nil)
	defer c.Close(context.Background())
	if c.ID() != "slack-ops" {
		t.Fatalf("expected ID=slack-ops, got %q", c.ID())
	}
}

func failEvent(taskName string) *notify.Event {
	return &notify.Event{
		Kind:      notify.KindRunFailed,
		Severity:  notify.SevError,
		TaskName:  taskName,
		IsFailure: true,
	}
}

func TestCoalesce_FirstEventForwarded(t *testing.T) {
	inner := testutil.NewFakeChannel("slack-ops")
	clock := fakeclock.New(time.Unix(0, 0))
	c := New(inner, Config{Window: time.Hour, CoalesceLimit: 10}, clock.Now, slog.Default(), nil)
	defer c.Close(context.Background())

	require.NoError(t, c.Execute(context.Background(), failEvent("etl")))

	got := inner.Received()
	require.Len(t, got, 1)
	assert.Nil(t, got[0].Extra, "first delivery must not be marked as a summary")
}

// TestCoalesce_RepeatsSuppressedWithinWindow verifies the prime-directive
// fix: a flapping `* * * * *` health probe must not page Slack on every tick.
func TestCoalesce_RepeatsSuppressedWithinWindow(t *testing.T) {
	inner := testutil.NewFakeChannel("slack-ops")
	clock := fakeclock.New(time.Unix(0, 0))
	c := New(inner, Config{Window: time.Hour, CoalesceLimit: 100}, clock.Now, slog.Default(), nil)
	defer c.Close(context.Background())

	for i := 0; i < 5; i++ {
		require.NoError(t, c.Execute(context.Background(), failEvent("health")))
		clock.Advance(30 * time.Second)
	}
	assert.Len(t, inner.Received(), 1, "only the first event in the window should be delivered")
}

// An agent waits minutes for an answer, so its next question can't wait for the
// window to close.
func TestCoalesce_EveryQuestionIsDelivered(t *testing.T) {
	inner := testutil.NewFakeChannel("slack-ops")
	c := New(inner, Config{Window: time.Hour, CoalesceLimit: 10}, fakeclock.New(time.Unix(0, 0)).Now, slog.Default(), nil)
	defer c.Close(context.Background())

	for range 3 {
		require.NoError(t, c.Execute(context.Background(), &notify.Event{Kind: notify.KindRunNeedsInput, TaskName: "cleanup"}))
	}
	assert.Len(t, inner.Received(), 3)
}

// TestCoalesce_CoalesceLimitTriggersSummary verifies the Nth suppressed event in a
// window is forwarded with coalesced_count metadata. With CoalesceLimit=3, we
// expect: ev1 forwarded, ev2/ev3 suppressed, ev4 forwarded as a summary
// (pending=3 reaches the threshold; coalesced_count counts the 3 events
// folded into this delivery — ev2 + ev3 + ev4).
func TestCoalesce_CoalesceLimitTriggersSummary(t *testing.T) {
	inner := testutil.NewFakeChannel("slack-ops")
	clock := fakeclock.New(time.Unix(0, 0))
	c := New(inner, Config{Window: time.Hour, CoalesceLimit: 3}, clock.Now, slog.Default(), nil)
	defer c.Close(context.Background())

	for i := 0; i < 4; i++ {
		require.NoError(t, c.Execute(context.Background(), failEvent("health")))
		clock.Advance(time.Second)
	}

	got := inner.Received()
	require.Len(t, got, 2, "first delivery + Nth coalesced summary")
	assert.Nil(t, got[0].Extra)
	assert.Equal(t, 3, got[1].Extra["coalesced_count"])
	_, hasSummaryFlag := got[1].Extra["coalesced_summary"]
	assert.False(t, hasSummaryFlag, "every-Nth dispatch is not a window-close summary")
}

// TestCoalesce_DifferentFingerprintsDoNotInterfere verifies events for
// different tasks (or different end-reasons) are coalesced independently.
func TestCoalesce_DifferentFingerprintsDoNotInterfere(t *testing.T) {
	inner := testutil.NewFakeChannel("slack-ops")
	clock := fakeclock.New(time.Unix(0, 0))
	c := New(inner, Config{Window: time.Hour, CoalesceLimit: 10}, clock.Now, slog.Default(), nil)
	defer c.Close(context.Background())

	require.NoError(t, c.Execute(context.Background(), failEvent("etl")))
	require.NoError(t, c.Execute(context.Background(), failEvent("backup")))
	require.NoError(t, c.Execute(context.Background(), failEvent("etl")))    // suppressed
	require.NoError(t, c.Execute(context.Background(), failEvent("backup"))) // suppressed

	assert.Len(t, inner.Received(), 2, "each fingerprint gets its own first delivery")
}

// TestCoalesce_NewWindowAfterExpiry verifies that once the window has
// elapsed, a fresh event is forwarded immediately again (not as a summary).
func TestCoalesce_NewWindowAfterExpiry(t *testing.T) {
	inner := testutil.NewFakeChannel("slack-ops")
	clock := fakeclock.New(time.Unix(0, 0))
	c := New(inner, Config{Window: time.Hour, CoalesceLimit: 100}, clock.Now, slog.Default(), nil)
	defer c.Close(context.Background())

	require.NoError(t, c.Execute(context.Background(), failEvent("etl")))
	clock.Advance(time.Hour + time.Second)
	require.NoError(t, c.Execute(context.Background(), failEvent("etl")))

	got := inner.Received()
	require.Len(t, got, 2)
	assert.Nil(t, got[1].Extra, "post-window delivery is a fresh first, not a summary")
}

// TestCoalesce_ExpiryWithPendingLogsWarning covers the drift guard: a window
// that expires with a suppressed event still buffered (the timer should have
// flushed it first) logs a warning instead of silently dropping the count.
func TestCoalesce_ExpiryWithPendingLogsWarning(t *testing.T) {
	inner := testutil.NewFakeChannel("slack-ops")
	clock := fakeclock.New(time.Unix(0, 0))
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))
	c := New(inner, Config{Window: time.Hour, CoalesceLimit: 100}, clock.Now, logger, nil)
	defer c.Close(context.Background())

	require.NoError(t, c.Execute(context.Background(), failEvent("etl")))
	require.NoError(t, c.Execute(context.Background(), failEvent("etl"))) // suppressed, pending=1
	clock.Advance(time.Hour + time.Second)
	require.NoError(t, c.Execute(context.Background(), failEvent("etl")))

	got := inner.Received()
	require.Len(t, got, 2, "the suppressed event stays suppressed; only forward + post-expiry fresh land")
	assert.Contains(t, logBuf.String(), "dropping stale pending count")
}

// withManualTimers swaps the channel's afterFunc seam for a deterministic
// fakeclock.Timers, so window-close flushes fire on demand instead of on the wall
// clock. Returns the timers handle for the test to drive.
func withManualTimers(c *Channel) *fakeclock.Timers {
	mt := &fakeclock.Timers{}
	c.after = mt.After
	return mt
}

// TestCoalesce_WindowCloseSummary verifies the timer-driven flush: when a
// window expires while pending events are buffered, a summary fires. The timer
// is driven manually so the assertion is deterministic.
func TestCoalesce_WindowCloseSummary(t *testing.T) {
	inner := testutil.NewFakeChannel("slack-ops")
	clock := fakeclock.New(time.Unix(0, 0))
	c := New(inner, Config{Window: time.Hour, CoalesceLimit: 1000}, clock.Now, slog.Default(), nil)
	defer c.Close(context.Background())
	mt := withManualTimers(c)

	for i := 0; i < 4; i++ {
		require.NoError(t, c.Execute(context.Background(), failEvent("health")))
	}
	require.Equal(t, 1, mt.Pending(), "a single window-close timer should be armed")

	// Fire the window-close timer, then wait for the (tracked) async summary
	// delivery to complete — no sleep, no polling.
	mt.FireAll()
	c.wg.Wait()

	got := inner.Received()
	require.Len(t, got, 2, "expected first delivery + window-close summary")
	summary := got[len(got)-1]
	require.NotNil(t, summary.Extra)
	assert.Equal(t, true, summary.Extra["coalesced_summary"])
	count, _ := summary.Extra["coalesced_count"].(int)
	assert.Equal(t, 3, count, "summary count must include all suppressed events")
}

// TestCoalesce_EventAfterWindowCloseForwardsImmediately pins the documented
// contract that the first event of a new window pages immediately: a fresh
// failure arriving right after a window-close summary must be forwarded, not
// folded into yet another window-close summary because the window was reset.
func TestCoalesce_EventAfterWindowCloseForwardsImmediately(t *testing.T) {
	inner := testutil.NewFakeChannel("slack-ops")
	clock := fakeclock.New(time.Unix(0, 0))
	c := New(inner, Config{Window: time.Hour, CoalesceLimit: 1000}, clock.Now, slog.Default(), nil)
	defer c.Close(context.Background())
	mt := withManualTimers(c)

	// First event forwards; three more suppress into a window-close summary.
	for i := 0; i < 4; i++ {
		require.NoError(t, c.Execute(context.Background(), failEvent("health")))
	}
	mt.FireAll()
	c.wg.Wait()
	require.Len(t, inner.Received(), 2, "first delivery + window-close summary")

	// A new failure moments later opens a fresh window and must page immediately.
	require.NoError(t, c.Execute(context.Background(), failEvent("health")))
	got := inner.Received()
	require.Len(t, got, 3, "the first event after a window-close summary must forward immediately")
	assert.Nil(t, got[len(got)-1].Extra, "the fresh forward is a plain event, not a summary")
}

// TestCoalesce_CloseStopsTimers verifies Close cancels pending timers, sends
// the open window's summary early instead of dropping it, and causes no
// further deliveries after shutdown.
func TestCoalesce_CloseStopsTimers(t *testing.T) {
	inner := testutil.NewFakeChannel("slack-ops")
	c := New(inner, Config{Window: time.Hour, CoalesceLimit: 1000}, fakeclock.New(time.Unix(0, 0)).Now, slog.Default(), nil)
	mt := withManualTimers(c)

	require.NoError(t, c.Execute(context.Background(), failEvent("etl")))
	require.NoError(t, c.Execute(context.Background(), failEvent("etl")))
	require.Equal(t, 1, mt.Pending(), "the suppressed second event arms a timer")

	require.NoError(t, c.Close(context.Background()))
	assert.True(t, inner.Closed(), "inner channel must be closed")
	assert.Equal(t, 0, mt.Pending(), "Close must stop the pending timer")
	got := inner.Received()
	require.Len(t, got, 2, "Close must flush the held-back event as a summary")
	assert.Equal(t, true, got[1].Extra["coalesced_summary"])
	assert.Equal(t, 1, got[1].Extra["coalesced_count"])

	// Even if a stopped timer somehow fired, the timerDone guard must suppress
	// any post-close delivery. Firing manually proves it deterministically.
	mt.FireAll()
	c.wg.Wait()
	assert.Len(t, inner.Received(), 2)
}

// TestCoalesce_CloseRacingTimerFlushStillSends covers a window whose timer
// fired just before Close: timerFlush has already taken the window out of the
// state Close flushes, so the summary goroutine it spawned is the only one left
// to send it and must not bail out because Close began.
func TestCoalesce_CloseRacingTimerFlushStillSends(t *testing.T) {
	for range 200 {
		inner := testutil.NewFakeChannel("slack-ops")
		c := New(inner, Config{Window: time.Hour, CoalesceLimit: 1000}, fakeclock.New(time.Unix(0, 0)).Now, slog.Default(), nil)
		mt := withManualTimers(c)

		require.NoError(t, c.Execute(context.Background(), failEvent("etl")))
		require.NoError(t, c.Execute(context.Background(), failEvent("etl")))
		mt.FireAll() // timerFlush hands the window to its goroutine
		require.NoError(t, c.Close(context.Background()))

		got := inner.Received()
		require.Len(t, got, 2, "the window-close summary must survive a racing Close")
		assert.Equal(t, true, got[1].Extra["coalesced_summary"])
	}
}

// recordingFailureSink captures synthetic delivery-failure events emitted by the
// coalescer's window-close flush.
type recordingFailureSink struct {
	captured []*notify.Event
}

func (s *recordingFailureSink) IngestSynthetic(ev *notify.Event) {
	s.captured = append(s.captured, ev)
}

// TestCoalesce_WindowCloseFailureReportsInApp: the window-close summary is
// delivered on an async goroutine the dispatcher never observes, so the
// coalescer must surface a permanent failure there itself via the
// SyntheticIngester, matching the uncoalesced path.
func TestCoalesce_WindowCloseFailureReportsInApp(t *testing.T) {
	inner := testutil.NewFakeChannel("slack-ops")
	inner.Err = errors.New("webhook 500") // every delivery, including the summary, fails
	sink := &recordingFailureSink{}
	clock := fakeclock.New(time.Unix(0, 0))
	c := New(inner, Config{Window: time.Hour, CoalesceLimit: 1000}, clock.Now, slog.Default(), sink)
	defer c.Close(context.Background())
	mt := withManualTimers(c)

	// First event forwarded (delivery fails on the sync path, not under test);
	// the rest are suppressed and folded into the window-close summary.
	for i := 0; i < 4; i++ {
		_ = c.Execute(context.Background(), failEvent("health"))
	}
	require.Equal(t, 1, mt.Pending(), "a window-close timer must be armed")

	mt.FireAll()
	c.wg.Wait()

	require.Len(t, sink.captured, 1, "a permanent window-close summary failure must surface in-app")
	assert.Equal(t, notify.KindNotifyDeliveryFailed, sink.captured[0].Kind)
}

// TestTimerFlush_ConcurrentWithCloseNoPanic: a window-close timer that fires
// just as Close begins must not call wg.Add(1) concurrently with Close's
// wg.Wait ("WaitGroup is reused before previous Wait has returned"). timerFlush
// checks timerDone under c.mu before the wg.Add, so once Close has run
// timerCancel() (which it does before taking the lock) a racing timerFlush
// skips the Add. This is fundamentally a data-race guard: its
// only observable symptom is the panic under concurrency, so we stress the
// interleaving over many iterations and fail on any panic. It is most powerful
// under `go test -race`; without it the panic is timing-dependent, so this is a
// best-effort regression guard rather than a deterministic reproduction.
func TestTimerFlush_ConcurrentWithCloseNoPanic(t *testing.T) {
	const iterations = 300
	fp := notify.FingerprintKey(failEvent("etl"))
	panics := make(chan any, 2*iterations)

	for i := 0; i < iterations; i++ {
		inner := testutil.NewFakeChannel("slack-ops")
		c := New(inner, Config{Window: time.Hour, CoalesceLimit: 1000}, fakeclock.New(time.Unix(0, 0)).Now, slog.Default(), nil)
		withManualTimers(c)

		// Two events arm a window-close timer with a non-empty pending state, so
		// timerFlush reaches the wg.Add path (rather than the empty-state return).
		require.NoError(t, c.Execute(context.Background(), failEvent("etl")))
		require.NoError(t, c.Execute(context.Background(), failEvent("etl")))

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					panics <- r
				}
			}()
			c.timerFlush(context.Background(), fp)
		}()
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					panics <- r
				}
			}()
			_ = c.Close(context.Background())
		}()
		wg.Wait()
	}

	close(panics)
	for r := range panics {
		t.Fatalf("timerFlush racing Close must not panic (WaitGroup reuse regression): %v", r)
	}
}

// blockingChannel is a local fake (testutil.FakeChannel has no way to hold
// Execute open) used to prove Close waits for a slow in-flight Execute rather
// than returning early against ctx.Done(). Only the second call (the
// window-close summary in this test) blocks; the first (the immediate
// actionForward delivery) must complete instantly or the test would deadlock
// before ever arming the timer.
type blockingChannel struct {
	id      string
	started chan struct{}
	release chan struct{}

	mu       sync.Mutex
	calls    int
	received []*notify.Event
	closed   bool
}

func newBlockingChannel(id string) *blockingChannel {
	return &blockingChannel{id: id, started: make(chan struct{}), release: make(chan struct{})}
}

func (b *blockingChannel) ID() string { return b.id }

func (b *blockingChannel) Execute(_ context.Context, ev *notify.Event) error {
	b.mu.Lock()
	call := b.calls
	b.calls++
	b.mu.Unlock()
	if call > 0 {
		close(b.started)
		<-b.release
	}
	b.mu.Lock()
	b.received = append(b.received, ev)
	b.mu.Unlock()
	return nil
}

func (b *blockingChannel) Close(context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	return nil
}

func (b *blockingChannel) Received() []*notify.Event {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]*notify.Event(nil), b.received...)
}

func (b *blockingChannel) Closed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.closed
}

// TestCoalesce_CloseWaitsForSlowInFlightSummary: Close must wait for a slow
// window-close Execute to finish before returning, even under a tight ctx
// deadline; returning early would let inner.Close run concurrently with it and
// drop the final summary.
func TestCoalesce_CloseWaitsForSlowInFlightSummary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := newBlockingChannel("slack-ops")
		c := New(inner, Config{Window: time.Hour, CoalesceLimit: 1000}, fakeclock.New(time.Unix(0, 0)).Now, slog.Default(), nil)
		mt := withManualTimers(c)

		require.NoError(t, c.Execute(context.Background(), failEvent("etl")))
		require.NoError(t, c.Execute(context.Background(), failEvent("etl")))
		require.Equal(t, 1, mt.Pending(), "a window-close timer must be armed")

		mt.FireAll() // spawns the window-close goroutine; it blocks in inner.Execute
		<-inner.started

		closeReturned := make(chan struct{})
		go func() {
			// A tight deadline: a buggy Close racing ctx.Done() would return almost
			// immediately instead of waiting for the slow Execute below.
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			_ = c.Close(ctx)
			close(closeReturned)
		}()

		select {
		case <-closeReturned:
			t.Fatal("Close returned before the in-flight summary Execute finished")
		case <-time.After(100 * time.Millisecond):
		}

		close(inner.release)
		await.Recv(t, closeReturned, time.Second, "Close never returned after the in-flight Execute finished")

		assert.Len(t, inner.Received(), 2, "first forwarded delivery + window-close summary must both have completed before Close returned")
		assert.True(t, inner.Closed(), "inner.Close must run only after the summary Execute finished")
	})
}

func TestSummarize_NonNilExtra(t *testing.T) {
	ev := &notify.Event{
		Kind:  notify.KindRunFailed,
		Extra: map[string]any{"foo": "bar"},
	}
	out := summarize(ev, 5, false)
	assert.Equal(t, "bar", out.Extra["foo"], "existing extra keys preserved")
	assert.Equal(t, 5, out.Extra["coalesced_count"])
	_, hasFlag := out.Extra["coalesced_summary"]
	assert.False(t, hasFlag)
}

func TestTimerFlush_EmptyState(t *testing.T) {
	inner := testutil.NewFakeChannel("slack-ops")
	c := New(inner, Config{Window: time.Hour, CoalesceLimit: 1}, time.Now, slog.Default(), nil)
	defer c.Close(context.Background())
	c.timerFlush(context.Background(), "nonexistent-key")
	assert.Empty(t, inner.Received())
}

// deadAfterFirst is an outbound channel whose first delivery succeeds and
// every later one fails with a minute-long retry backoff, like Slack going
// down after the first alert of a burst. attempts signals each failing attempt.
type deadAfterFirst struct {
	hits     atomic.Int64
	attempts chan struct{}
}

func (d *deadAfterFirst) ID() string { return "slack" }
func (d *deadAfterFirst) Execute(ctx context.Context, _ *notify.Event) error {
	if d.hits.Add(1) == 1 {
		return nil
	}
	return notify.RetryWithBackoff(ctx, notify.BackoffConfig{InitialInterval: time.Minute}, func(context.Context) error {
		d.attempts <- struct{}{}
		return errors.New("unreachable")
	})
}
func (d *deadAfterFirst) Close(context.Context) error { return nil }

// startCoalescedService runs a notify.Service whose only channel is inner
// wrapped in a coalesce.Channel, and feeds it two failures of one task so the
// second sits in an open window.
func startCoalescedService(t *testing.T, inner notify.Channel, sink notify.SyntheticIngester) (*notify.Service, *fakeclock.Timers) {
	t.Helper()
	c := New(inner, Config{Window: time.Hour, CoalesceLimit: 1000}, time.Now, slog.Default(), sink)
	mt := withManualTimers(c)
	bus := events.NewEventBus()
	svc := notify.New(notify.Config{
		Bus:      bus,
		Channels: []notify.Channel{c},
		Rules:    []notify.Rule{{Match: notify.MatchAll(), ActionIDs: []string{inner.ID()}}},
	})
	svc.Start(context.Background())
	reason := model.ReasonFailed
	for _, id := range []string{"01HFAIL1", "01HFAIL2"} {
		bus.Publish(events.EventRunFailed, events.RunEvent{Run: &model.Run{
			ID: id, TaskName: "etl", Status: model.PhaseEnded, EndReason: &reason, Exit: new(1),
		}})
	}
	synctest.Wait()
	require.Equal(t, 1, mt.Pending(), "the second failure must be held in an open window")
	return svc, mt
}

// stopWithin cuts retries and stops svc, as daemon shutdown does, failing if
// that waits out a retry backoff.
func stopWithin(t *testing.T, svc *notify.Service) {
	t.Helper()
	stopCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	done := make(chan struct{})
	start := time.Now()
	go func() {
		svc.CutRetries()
		svc.Stop(stopCtx)
		close(done)
	}()
	await.Recv(t, done, 10*time.Second, "shutdown waited out the summary's retry backoff")
	assert.Less(t, time.Since(start), time.Second, "shutdown must not wait out the summary's retry backoff")
}

// TestCoalesce_ShutdownCutsCloseFlushRetries: on shutdown Close sends the open
// window's summary early. It gets one attempt, and a failure is reported in
// the bell instead of retried until the drain deadline.
func TestCoalesce_ShutdownCutsCloseFlushRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := &deadAfterFirst{attempts: make(chan struct{}, 4)}
		sink := &recordingFailureSink{}
		svc, _ := startCoalescedService(t, inner, sink)

		stopWithin(t, svc)

		assert.Equal(t, int64(2), inner.hits.Load(), "the summary gets its attempt")
		require.Len(t, sink.captured, 1, "the failed summary must surface in-app")
		assert.Equal(t, notify.KindNotifyDeliveryFailed, sink.captured[0].Kind)
	})
}

// TestCoalesce_ShutdownCutsWindowCloseRetries: a window-close summary already
// retrying when shutdown starts stops after its current attempt too.
func TestCoalesce_ShutdownCutsWindowCloseRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := &deadAfterFirst{attempts: make(chan struct{}, 4)}
		sink := &recordingFailureSink{}
		svc, mt := startCoalescedService(t, inner, sink)

		mt.FireAll()
		await.Recv(t, inner.attempts, 2*time.Second, "the window-close summary was never attempted")

		stopWithin(t, svc)

		assert.Equal(t, int64(2), inner.hits.Load())
		require.Len(t, sink.captured, 1, "the failed summary must surface in-app")
	})
}

type lockedFailureSink struct {
	mu       sync.Mutex
	captured []*notify.Event
}

func (s *lockedFailureSink) IngestSynthetic(ev *notify.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.captured = append(s.captured, ev)
}

func (s *lockedFailureSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.captured)
}

// TestCoalesce_StopDeadlineIsNotADeliveryFailure: a window-close summary still
// retrying when Stop's deadline cancels the worker ctx was cut by shutdown, so
// it must not land in the bell as a failed delivery.
func TestCoalesce_StopDeadlineIsNotADeliveryFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := &deadAfterFirst{attempts: make(chan struct{}, 4)}
		sink := &lockedFailureSink{}
		svc, mt := startCoalescedService(t, inner, sink)

		mt.FireAll()
		await.Recv(t, inner.attempts, 2*time.Second, "the window-close summary was never attempted")

		stopCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		svc.Stop(stopCtx)

		time.Sleep(time.Hour)
		assert.Zero(t, sink.count())
	})
}

// TestService_SuccessBetweenFailuresStartsNewGroup: fail, succeed, fail is two
// incidents. The success isn't routed to Slack, yet it still ends the first
// failure's group, so the second failure pages instead of being held for an
// hour.
func TestService_SuccessBetweenFailuresStartsNewGroup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := testutil.NewFakeChannel("slack")
		c := New(inner, Config{Window: time.Hour, CoalesceLimit: 1000}, time.Now, slog.Default(), nil)
		withManualTimers(c)
		bus := events.NewEventBus()
		svc := notify.New(notify.Config{
			Bus:      bus,
			Channels: []notify.Channel{c},
			Rules:    []notify.Rule{{Match: notify.MatchFailure(), ActionIDs: []string{"slack"}}},
		})
		svc.Start(context.Background())
		defer stopWithin(t, svc)

		failed, success := model.ReasonFailed, model.ReasonSuccess
		bus.Publish(events.EventRunFailed, events.RunEvent{Run: &model.Run{
			ID: "01HFAIL1", TaskName: "etl", Status: model.PhaseEnded, EndReason: &failed, Exit: new(1), IsFailure: true,
		}})
		bus.Publish(events.EventRunCompleted, events.RunEvent{Run: &model.Run{
			ID: "01HOK", TaskName: "etl", Status: model.PhaseEnded, EndReason: &success,
		}})
		bus.Publish(events.EventRunFailed, events.RunEvent{Run: &model.Run{
			ID: "01HFAIL2", TaskName: "etl", Status: model.PhaseEnded, EndReason: &failed, Exit: new(1), IsFailure: true,
		}})

		synctest.Wait()
		require.Len(t, inner.Received(), 2, "the failure after the success must page")
		for _, ev := range inner.Received() {
			assert.Equal(t, notify.KindRunFailed, ev.Kind, "the success itself is not routed to slack")
			assert.Nil(t, ev.Extra, "neither failure is a summary")
		}
	})
}

// TestCoalesce_ResetTaskFlushesPendingSummary: a success ending a group that
// still holds suppressed failures sends their summary right away.
func TestCoalesce_ResetTaskFlushesPendingSummary(t *testing.T) {
	inner := testutil.NewFakeChannel("slack")
	c := New(inner, Config{Window: time.Hour, CoalesceLimit: 1000}, fakeclock.New(time.Unix(0, 0)).Now, slog.Default(), nil)
	defer c.Close(context.Background())
	mt := withManualTimers(c)

	for range 3 {
		require.NoError(t, c.Execute(context.Background(), failEvent("etl")))
	}
	c.ResetTask(context.Background(), "etl")

	got := inner.Received()
	require.Len(t, got, 2, "first failure + the summary of the two held back")
	assert.Equal(t, 2, got[1].Extra["coalesced_count"])
	assert.Equal(t, true, got[1].Extra["coalesced_summary"])
	mt.FireAll()
	c.wg.Wait()
	assert.Len(t, inner.Received(), 2, "the stopped window-close timer sends nothing more")

	require.NoError(t, c.Execute(context.Background(), failEvent("etl")))
	assert.Len(t, inner.Received(), 3, "the next failure opens a new group and pages")
}

// TestCoalesce_ResetTaskKeepsNonFailureGroups: a success only ends failure
// groups of its own task. Another task's failures, and the task's own
// non-failure events, keep coalescing.
func TestCoalesce_ResetTaskKeepsNonFailureGroups(t *testing.T) {
	inner := testutil.NewFakeChannel("slack")
	c := New(inner, Config{Window: time.Hour, CoalesceLimit: 1000}, fakeclock.New(time.Unix(0, 0)).Now, slog.Default(), nil)
	defer c.Close(context.Background())
	withManualTimers(c)
	pressure := &notify.Event{Kind: notify.KindLogDiskPressure, Severity: notify.SevWarn, TaskName: "etl"}

	require.NoError(t, c.Execute(context.Background(), pressure))
	require.NoError(t, c.Execute(context.Background(), failEvent("other")))
	c.ResetTask(context.Background(), "etl")
	require.NoError(t, c.Execute(context.Background(), pressure))
	require.NoError(t, c.Execute(context.Background(), failEvent("other")))

	assert.Len(t, inner.Received(), 2, "both repeats stay folded into their open groups")
}
