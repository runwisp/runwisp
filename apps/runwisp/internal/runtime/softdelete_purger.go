// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"time"

	"log/slog"

	"github.com/runwisp/runwisp/apps/runwisp/internal/crashguard"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
)

// SoftDeleteTTL is the UI's 5 s undo window plus 2 s for late clicks.
const SoftDeleteTTL = 7 * time.Second

// softDeletePurgeInterval is the pace while deleted runs may be waiting.
const softDeletePurgeInterval = 2 * time.Second

// softDeleteIdleInterval is the pace once nothing waits. A delete wakes the
// purger, so this only catches what a clock step hid. Sweeping every 2 s forever
// would keep SQLite's 6 MB paged in on an idle daemon.
const softDeleteIdleInterval = time.Hour

// SoftDeletePurger removes runs deleted longer than SoftDeleteTTL ago, logs
// included. Undo is a UI affordance, not a persistence promise: boot purges every
// deleted run still there.
type SoftDeletePurger struct {
	db     storage.RunRepository
	logDir string
	bus    *events.Bus
	cancel context.CancelFunc
}

func NewSoftDeletePurger(db storage.RunRepository, logDir string, bus *events.Bus) *SoftDeletePurger {
	return &SoftDeletePurger{db: db, logDir: logDir, bus: bus}
}

func (p *SoftDeletePurger) Start() {
	ctx, cancel := context.WithCancel(context.Background())
	wake := make(chan struct{}, 1)
	unsubscribe := p.bus.Subscribe(events.EventRunDeleted, func(events.Event) {
		select {
		case wake <- struct{}{}:
		default: // a wake is already queued
		}
	})
	p.cancel = func() {
		unsubscribe()
		cancel()
	}
	p.purge(ctx, 0) // boot drain — undo window is a UI affordance, not durability.
	go func() {
		defer crashguard.Guard()
		p.loop(ctx, wake)
	}()
}

// Stop is safe to call before Start.
func (p *SoftDeletePurger) Stop() {
	if p.cancel != nil {
		p.cancel()
	}
}

// loop sweeps until the newest delete is past its undo window and a sweep leaves
// nothing behind, then idles until wake.
func (p *SoftDeletePurger) loop(ctx context.Context, wake <-chan struct{}) {
	timer := time.NewTimer(softDeletePurgeInterval)
	defer timer.Stop()
	lastDelete := time.Now()
	idle := false
	for {
		select {
		case <-wake:
			lastDelete = time.Now()
			if idle {
				idle = false
				timer.Reset(softDeletePurgeInterval)
			}
		case <-timer.C:
			expired := time.Since(lastDelete) > SoftDeleteTTL
			idle = p.purge(ctx, SoftDeleteTTL) && expired
			if idle {
				timer.Reset(softDeleteIdleInterval)
			} else {
				timer.Reset(softDeletePurgeInterval)
			}
		case <-ctx.Done():
			slog.Debug("Stopping soft-delete purger")
			return
		}
	}
}

// purge returns false when some runs could not be removed and need another sweep.
func (p *SoftDeletePurger) purge(ctx context.Context, ttl time.Duration) bool {
	refs, err := p.db.ClaimExpiredSoftDeletes(ctx, ttl)
	if err != nil {
		slog.Warn("Could not claim soft-deleted runs", "err", err)
		return false
	}

	deleted := deleteClaimedRuns(ctx, p.db, p.logDir, refs)
	if len(deleted) > 0 {
		slog.Debug("Purged soft-deleted runs", "count", len(deleted))
	}
	return len(deleted) == len(refs)
}
