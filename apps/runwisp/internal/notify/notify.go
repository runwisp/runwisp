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

// Service owns the notification subsystem: bus subscription, dispatch, one
// worker per channel, and retention.
type Service struct {
	bus *events.Bus
	// ingressMu guards ingressCh against a send after close: a publish that read
	// the handler list before unsubscribe may still be sending when Stop closes it.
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

// DefaultActionQueueSize is the capacity of each channel's queue and of the
// ingress buffer.
const DefaultActionQueueSize = 256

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

// New does no I/O; everything starts in Start.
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

// Start is idempotent.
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
		// Its own context, so Stop can end it at once without cutting the workers that
		// are still draining.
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

// CutRetries is for daemon shutdown: attempts in flight finish, but a failure
// is reported instead of retried, so a dead endpoint can't hold shutdown. A
// reload calls Stop alone, so queued deliveries keep their retries. Idempotent.
func (s *Service) CutRetries() {
	s.cutRetriesOnce.Do(func() { close(s.stopRetries) })
}

// Stop detaches from the bus, drains the queues, then closes the channels. At
// ctx's deadline the workers are cancelled. Queued deliveries keep their retry
// budget unless CutRetries is called.
func (s *Service) Stop(ctx context.Context) {
	if !s.started.Load() {
		return
	}
	if !s.stopped.CompareAndSwap(false, true) {
		return
	}

	s.Detach()

	if s.retentionCancel != nil {
		s.retentionCancel()
		s.retentionCancel = nil
	}

	// Under the lock, so a send in flight completes first and later ones see
	// ingressClosed. runDispatch drains the backlog and exits.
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

	// A coalescing window sends its summary on Close, so the retry cut-off applies
	// here too.
	closeCtx := withStopRetries(ctx, s.stopRetries)
	// Those summaries can also run under the workers' ctx, so the stop deadline
	// must reach it or Close outlives the deadline.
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

// Detach unsubscribes without draining, so a replacement service can take over
// at once. Accepted events stay queued for Stop. Idempotent.
func (s *Service) Detach() {
	s.detachOnce.Do(func() {
		if s.unsubscribe != nil {
			s.unsubscribe()
		}
	})
}

// onBusEvent runs on the publisher's goroutine, so it must never block: a full
// ingress drops the event and counts it.
func (s *Service) onBusEvent(e events.Event) {
	ev := MapEvent(e)
	if ev == nil {
		return
	}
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
// failed, or nil. A reply to an agent chat recovers nothing: the task hasn't
// run again. Dispatched after the success, once the failure groups are closed.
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
