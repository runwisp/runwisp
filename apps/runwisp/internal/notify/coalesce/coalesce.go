// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package coalesce wraps an outbound notify.Channel so a flapping task doesn't
// send one message per failure. The first event of a window goes out at once;
// repeats are held and sent as one summary when CoalesceLimit is reached or the
// window closes. A success of the task ends its failure groups early.
package coalesce

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/afterfunc"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify"
)

type Config struct {
	Window time.Duration
	// CoalesceLimit is the count that forwards a summary before the window closes.
	// 0 or 1 disables that.
	CoalesceLimit int
}

const DefaultWindow = time.Hour

type Channel struct {
	inner  notify.Channel
	cfg    Config
	clock  func() time.Time
	logger *slog.Logger
	after  afterfunc.Func
	// failures gets an in-app event when a window-close summary fails for good:
	// that delivery is async, so the dispatcher never sees its error. Nil only
	// logs.
	failures notify.SyntheticIngester

	mu    sync.Mutex
	state map[string]*fpState

	// timerDone is closed first thing in Close, so a timer firing then sends no
	// summary of its own.
	timerDone   <-chan struct{}
	timerCancel context.CancelFunc
	wg          sync.WaitGroup
}

type fpState struct {
	lastSent  time.Time
	pending   int
	lastEvent *notify.Event
	timer     afterfunc.Stopper
	task      string
	closable  bool
}

func (st *fpState) stopTimer() {
	if st.timer != nil {
		st.timer.Stop()
		st.timer = nil
	}
}

// New wraps inner. The Channel must be closed or its timers leak.
func New(inner notify.Channel, cfg Config, clock func() time.Time, logger *slog.Logger, failures notify.SyntheticIngester) *Channel {
	if cfg.Window <= 0 {
		cfg.Window = DefaultWindow
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Channel{
		inner:       inner,
		cfg:         cfg,
		clock:       clock,
		logger:      logger,
		after:       afterfunc.Real,
		state:       make(map[string]*fpState),
		timerDone:   ctx.Done(),
		timerCancel: cancel,
		failures:    failures,
	}
}

func (c *Channel) ID() string { return c.inner.ID() }

// Execute forwards, forwards as a summary, or holds the event. A held event
// goes out under the ctx of the Execute call that armed the timer (the
// dispatcher's worker context), so it honours the service's shutdown and retry
// cut-off.
func (c *Channel) Execute(ctx context.Context, ev *notify.Event) error {
	if ev.Kind == notify.KindRunNeedsInput {
		return c.inner.Execute(ctx, ev) // each is a question of its own, open for minutes
	}
	d := c.decide(ctx, ev)
	switch d.action {
	case actionForward:
		return c.inner.Execute(ctx, ev)
	case actionForwardSummary:
		return c.inner.Execute(ctx, summarize(ev, d.count, false))
	default: // actionSuppress
		return nil
	}
}

// Close sends the summary of every open window early (bounded by ctx), so held
// events aren't lost on a reload or shutdown, then closes the wrapped channel.
func (c *Channel) Close(ctx context.Context) error {
	c.timerCancel()
	flush := c.endGroups(func(*fpState) bool { return true })

	// Wait whatever ctx says: a summary goroutine runs under its own ctx, and its
	// inner.Execute must not overlap the inner.Close below.
	c.wg.Wait()
	for _, h := range flush {
		c.sendSummary(ctx, h.fp, h.ev, h.count)
	}
	return c.inner.Close(ctx)
}

// ResetTask implements notify.TaskResetter. A group still holding events sends
// its summary now, under ctx, so they are not lost.
func (c *Channel) ResetTask(ctx context.Context, task string) {
	flush := c.endGroups(func(st *fpState) bool { return st.task == task && st.closable })
	for _, h := range flush {
		c.sendSummary(ctx, h.fp, h.ev, h.count)
	}
}

type heldSummary struct {
	fp    string
	ev    *notify.Event
	count int
}

// endGroups forgets every group match selects and returns the summaries owed by
// those still holding events.
func (c *Channel) endGroups(match func(*fpState) bool) []heldSummary {
	c.mu.Lock()
	defer c.mu.Unlock()
	var flush []heldSummary
	for fp, st := range c.state {
		if !match(st) {
			continue
		}
		st.stopTimer()
		if st.pending > 0 && st.lastEvent != nil {
			flush = append(flush, heldSummary{fp, st.lastEvent, st.pending})
		}
		delete(c.state, fp)
	}
	return flush
}

type decisionAction int

const (
	actionForward        decisionAction = iota // first in window — pass through
	actionForwardSummary                       // Nth or window-close — forward with summary metadata
	actionSuppress                             // suppressed; window-close timer will deliver later
)

type decision struct {
	action decisionAction
	count  int
}

func (c *Channel) decide(ctx context.Context, ev *notify.Event) decision {
	c.mu.Lock()
	defer c.mu.Unlock()

	fp := notify.FingerprintKey(ev)
	now := c.clock()
	st, ok := c.state[fp]

	if !ok {
		c.state[fp] = &fpState{lastSent: now, task: ev.TaskName, closable: notify.ClosedBySuccess(ev)}
		return decision{action: actionForward}
	}

	if now.Sub(st.lastSent) >= c.cfg.Window {
		// The window closed without its timer firing, which shouldn't happen. Start a
		// fresh one.
		if st.pending > 0 {
			c.logger.Warn("coalesce window closed before timer fired; dropping stale pending count",
				"fingerprint", fp, "dropped_pending", st.pending)
		}
		st.lastSent = now
		st.pending = 0
		st.lastEvent = nil
		st.stopTimer()
		return decision{action: actionForward}
	}

	st.pending++
	st.lastEvent = ev

	if c.cfg.CoalesceLimit > 1 && st.pending >= c.cfg.CoalesceLimit {
		count := st.pending
		st.pending = 0
		st.lastSent = now
		st.lastEvent = nil
		st.stopTimer()
		return decision{action: actionForwardSummary, count: count}
	}

	if st.timer == nil {
		deadline := max(0, st.lastSent.Add(c.cfg.Window).Sub(now))
		st.timer = c.after(deadline, func() {
			c.timerFlush(ctx, fp)
		})
	}
	return decision{action: actionSuppress}
}

func (c *Channel) timerFlush(ctx context.Context, fp string) {
	c.mu.Lock()
	st, ok := c.state[fp]
	if !ok || st.pending == 0 || st.lastEvent == nil {
		if ok {
			st.timer = nil
		}
		c.mu.Unlock()
		return
	}
	// Close closes timerDone before it takes c.mu, so checking it and calling
	// wg.Add under c.mu can't race Close's wg.Wait, which would panic ("WaitGroup
	// reused").
	select {
	case <-c.timerDone:
		st.timer = nil
		c.mu.Unlock()
		return
	default:
	}

	count := st.pending // suppressed events folded into the window-close summary
	ev := st.lastEvent
	// Forget the fingerprint rather than resetting lastSent, so the next event
	// opens a fresh window and is forwarded at once.
	delete(c.state, fp)
	// From here this goroutine alone owns the summary: Close won't flush it but
	// does wait for it. It must not bail out on timerDone, or the summary is
	// dropped.
	c.wg.Add(1)
	c.mu.Unlock()

	go func() {
		defer c.wg.Done()
		defer func() {
			if r := recover(); r != nil {
				c.logger.Error("notify channel panicked", "channel", c.inner.ID(), "panic", r)
			}
		}()
		c.sendSummary(ctx, fp, ev, count)
	}()
}

func (c *Channel) sendSummary(ctx context.Context, fp string, ev *notify.Event, count int) {
	if err := c.inner.Execute(ctx, summarize(ev, count, true)); err != nil {
		if cErr := ctx.Err(); cErr != nil && errors.Is(err, cErr) {
			// Stop's deadline cut the ctx: a shutdown, not a delivery failure.
			return
		}
		c.logger.Error("notify outbound coalesce: window-close summary delivery failed",
			"channel", c.inner.ID(), "fingerprint", fp, "err", err)
		// The dispatcher never sees this async failure, so report it in-app here.
		if c.failures != nil {
			notify.ReportDeliveryFailure(c.failures, c.clock, c.inner.ID(), ev, err)
		}
	}
}

// summarize returns a shallow copy of ev carrying the coalesced count, which
// renderers print as a suffix.
func summarize(ev *notify.Event, count int, windowClose bool) *notify.Event {
	out := *ev
	out.Extra = maps.Clone(out.Extra)
	if out.Extra == nil {
		out.Extra = make(map[string]any, 2)
	}
	out.Extra["coalesced_count"] = count
	if windowClose {
		out.Extra["coalesced_summary"] = true
	}
	return &out
}
