// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package notify

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/crashguard"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
)

// Service owns the entire notification subsystem: bus subscription, ingress
// channel, dispatch goroutine, per-action workers, and the in-app pipeline
// (Coalescer + Hub). It is constructed once at daemon startup and stopped
// once at shutdown.
type Service struct {
	bus *events.Bus
	// ingressCh carries mapped events from the bus publisher goroutine to
	// runDispatch. ingressMu guards it against the send-on-closed race: Stop
	// closes the channel while an in-flight onBusEvent (a publish that captured
	// the handler list before unsubscribe) may still be trying to send.
	ingressMu     sync.RWMutex
	ingressCh     chan *Event
	ingressClosed bool

	disp     *dispatcher
	channels []Channel
	logger   *slog.Logger

	retentionEvery time.Duration
	retentionFn    func(context.Context)
	prevRunFailed  func(ctx context.Context, task, runID string) (bool, error)

	unsubscribe     func()
	detachOnce      sync.Once
	cancel          context.CancelFunc // cancels workCtx — workers + runDispatch
	stopRetries     chan struct{}      // closed by CutRetries so deliveries skip their retry backoff
	cutRetriesOnce  sync.Once
	retentionCancel context.CancelFunc // cancels the retention loop; fired upfront in Stop so it never gates wg.Wait
	wg              sync.WaitGroup

	droppedIngress atomic.Uint64
	started        atomic.Bool
	stopped        atomic.Bool
}

// DefaultActionQueueSize is the per-action worker queue capacity and also the
// size of the bus → service ingress buffer. Held internal by design —
// operators don't tune these.
const DefaultActionQueueSize = 256

// Config bundles everything New needs that isn't already on the
// dispatcher / router.
type Config struct {
	Bus            *events.Bus
	Channels       []Channel             // includes inapp + each configured provider
	Rules          []Rule                // routing predicates
	FailureSink    SyntheticIngester     // typically the inapp.Channel
	Clock          func() time.Time      // nil → time.Now
	Logger         *slog.Logger          // 0 → slog.Default
	RetentionEvery time.Duration         // 0 → 5min
	RetentionFn    func(context.Context) // executed on each tick; injected by Service builder
	// PrevRunFailed reports whether the task's run before runID failed, so a
	// success after it also sends run.recovered. Nil sends no recoveries.
	PrevRunFailed func(ctx context.Context, task, runID string) (bool, error)
}

// New constructs a Service from already-built channels and pre-compiled rules.
// It does not touch any I/O — all start-time work happens in Start.
func New(cfg Config) *Service {
	clock := cfg.Clock
	if clock == nil {
		clock = time.Now
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	retentionEvery := cfg.RetentionEvery
	if retentionEvery <= 0 {
		retentionEvery = 5 * time.Minute
	}

	channelByID := make(map[string]Channel, len(cfg.Channels))
	for _, c := range cfg.Channels {
		channelByID[c.ID()] = c
	}
	router := NewRouter(cfg.Rules, channelByID)
	disp := newDispatcher(router, channelByID, DefaultActionQueueSize, clock, cfg.FailureSink, logger)

	return &Service{
		bus:            cfg.Bus,
		ingressCh:      make(chan *Event, DefaultActionQueueSize),
		disp:           disp,
		channels:       cfg.Channels,
		logger:         logger,
		retentionEvery: retentionEvery,
		retentionFn:    cfg.RetentionFn,
		prevRunFailed:  cfg.PrevRunFailed,
		stopRetries:    make(chan struct{}),
	}
}

// Start subscribes to the event bus, launches the dispatch goroutine and the
// per-action workers, and (if configured) the retention ticker. Idempotent:
// repeated Start calls are no-ops.
func (s *Service) Start(ctx context.Context) {
	if !s.started.CompareAndSwap(false, true) {
		return
	}

	workCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	workCtx = withStopRetries(workCtx, s.stopRetries)
	s.disp.startWorkers(workCtx)

	s.wg.Add(1)
	go s.runDispatch(workCtx)

	if s.retentionFn != nil {
		// Retention runs on its own cancellable context so Stop can shut it
		// down immediately without also tearing down the dispatch/worker
		// drain path; otherwise the ticker would gate wg.Wait.
		retentionCtx, retentionCancel := context.WithCancel(ctx)
		s.retentionCancel = retentionCancel
		s.wg.Add(1)
		go s.runRetention(retentionCtx)
	}

	s.unsubscribe = s.bus.SubscribeAll(s.onBusEvent)
	s.logger.Info("notify started",
		"channels", len(s.channels),
		"rules", len(s.disp.router.rules),
		"ingress_size", DefaultActionQueueSize)
}

// CutRetries stops deliveries from waiting out retry backoffs, for daemon
// shutdown: each attempt in flight (including a coalescing window's summary)
// finishes, and a failure is reported instead of retried, so a dead endpoint
// can't hold shutdown until Stop's deadline. A reload retires the old service
// with Stop alone, keeping its queued deliveries' retry budget. Idempotent and
// safe to call concurrently with Stop.
func (s *Service) CutRetries() {
	s.cutRetriesOnce.Do(func() { close(s.stopRetries) })
}

// Stop tears the service down in this order: detach from bus, drain ingress,
// close per-action queues, wait for workers, close all channels. Honors the
// supplied context as a deadline; goroutines are also cancelled directly so
// stuck workers exit even if ctx is the background. Queued deliveries keep
// their retry budget unless CutRetries is called.
func (s *Service) Stop(ctx context.Context) {
	if !s.started.Load() {
		return
	}
	if !s.stopped.CompareAndSwap(false, true) {
		return
	}

	s.Detach()

	// Retention has nothing to drain — stop it before waiting on wg so it
	// doesn't gate Stop's bounded wait.
	if s.retentionCancel != nil {
		s.retentionCancel()
		s.retentionCancel = nil
	}

	// Close under the lock so any in-flight onBusEvent send completes first and
	// later ones observe ingressClosed instead of sending on a closed channel.
	// runDispatch then drains the buffered backlog and exits on the closed read.
	s.ingressMu.Lock()
	s.ingressClosed = true
	close(s.ingressCh)
	s.ingressMu.Unlock()

	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		s.disp.closeQueues()
		s.disp.workers.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-ctx.Done():
		s.logger.Warn("notify: stop deadline reached; cancelling workers")
		if s.cancel != nil {
			s.cancel()
		}
		<-done
	}

	// Channels may still deliver on Close (a coalescing window flushes its
	// summary), so they get the same retry cut-off as the workers.
	closeCtx := withStopRetries(ctx, s.stopRetries)
	// Close waits for window-close summaries, which run under the workers'
	// ctx, so the stop deadline must reach that ctx too or Close outlives it.
	if s.cancel != nil {
		defer context.AfterFunc(ctx, s.cancel)()
	}
	for _, c := range s.channels {
		if err := c.Close(closeCtx); err != nil {
			s.logger.Warn("notify: channel close error", "channel", c.ID(), "error", err)
		}
	}

	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}

	s.logger.Info("notify stopped",
		"dropped_ingress", s.droppedIngress.Load(),
		"dropped_action", s.disp.DroppedActionCount())
}

// Detach unsubscribes from the event bus without draining, so a replacement
// service can take over delivery at once. Events already accepted stay queued
// for Stop to drain. Idempotent; Stop calls it too.
func (s *Service) Detach() {
	s.detachOnce.Do(func() {
		if s.unsubscribe != nil {
			s.unsubscribe()
		}
	})
}

// onBusEvent is invoked synchronously from the bus publisher's goroutine. The
// hot path is a single non-blocking send into ingressCh; backpressure here
// drops the event and increments a counter. This is the boundary between
// "running tasks" (must never block) and "delivering notifications" (best
// effort).
func (s *Service) onBusEvent(e events.Event) {
	ev := MapEvent(e)
	if ev == nil {
		return
	}
	// RLock lets concurrent publishes send in parallel (channel sends are
	// themselves safe) while excluding Stop's close. A closed ingress means the
	// service is shutting down; drop rather than panic.
	s.ingressMu.RLock()
	defer s.ingressMu.RUnlock()
	if s.ingressClosed {
		s.droppedIngress.Add(1)
		return
	}
	select {
	case s.ingressCh <- ev:
	default:
		s.droppedIngress.Add(1)
	}
}

// runDispatch pulls events from ingressCh and hands them to the dispatcher.
// Exits when ingressCh is closed (Stop) or ctx is cancelled.
func (s *Service) runDispatch(ctx context.Context) {
	defer crashguard.Guard()
	defer s.wg.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-s.ingressCh:
			if !ok {
				return
			}
			s.disp.dispatch(ev)
			if rec := s.recovery(ctx, ev); rec != nil {
				s.disp.dispatch(rec)
			}
		}
	}
}

// recovery returns the run.recovered copy of a success whose previous run
// failed, or nil. A reply to an agent chat recovers nothing: the task itself
// hasn't run again. It is dispatched after the success, so the coalescers have
// already closed the task's failure groups when it arrives.
func (s *Service) recovery(ctx context.Context, ev *Event) *Event {
	if s.prevRunFailed == nil || ev.Kind != KindRunSucceeded || ev.Run == nil || ev.Run.Message != nil {
		return nil
	}
	failed, err := s.prevRunFailed(ctx, ev.TaskName, ev.Run.ID)
	if err != nil {
		s.logger.Warn("notify: previous run lookup failed; no recovered notification",
			"task", ev.TaskName, "error", err)
		return nil
	}
	if !failed {
		return nil
	}
	rec := *ev
	rec.Kind = KindRunRecovered
	rec.Severity = SevInfo
	rec.IsFailure = false
	return &rec
}

// runRetention runs the configured pruning function on a ticker. Exits when
// ctx is cancelled. The function itself is constructed at wiring time (the
// builder closes over the storage repo + retention limits).
func (s *Service) runRetention(ctx context.Context) {
	defer crashguard.Guard()
	defer s.wg.Done()
	t := time.NewTicker(s.retentionEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.retentionFn(ctx)
		}
	}
}
