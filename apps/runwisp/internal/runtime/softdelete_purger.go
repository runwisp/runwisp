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

// SoftDeleteTTL is the server-side window between a run being soft-deleted
// and the purger reclaiming it. The UI exposes a 5 s undo affordance; the
// 2 s buffer here absorbs edge-of-window clicks.
const SoftDeleteTTL = 7 * time.Second

// softDeletePurgeInterval is the cadence at which the purger sweeps while
// soft-deleted runs may be waiting. Tight enough that the on-disk log file
// disappears promptly after the undo window.
const softDeletePurgeInterval = 2 * time.Second

// softDeleteIdleInterval is the cadence once nothing is waiting. A delete wakes
// the purger, so this sweep only catches what a wall-clock step hid from the
// active ones. Sweeping every 2 s forever would keep the whole SQLite engine
// paged in (about 6 MB) on a daemon that has nothing to do.
const softDeleteIdleInterval = time.Hour

// SoftDeletePurger reclaims rows whose deleted_at is older than SoftDeleteTTL
// and removes their log files from disk. The undo window is a UI affordance,
// not a persistence contract: on boot, every still-soft-deleted row is drained
// before the loop starts. The loop sweeps while deletes are pending and sleeps
// otherwise.
type SoftDeletePurger struct {
	db     storage.RunRepository
	logDir string
	bus    *events.Bus
	cancel context.CancelFunc
}

// NewSoftDeletePurger wires the purger but does not start it.
func NewSoftDeletePurger(db storage.RunRepository, logDir string, bus *events.Bus) *SoftDeletePurger {
	return &SoftDeletePurger{db: db, logDir: logDir, bus: bus}
}

// Start drains any leftover soft-deletes from a previous run and then begins
// sweeping for new ones.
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

// Stop halts the sweeps. Safe to call before Start.
func (p *SoftDeletePurger) Stop() {
	if p.cancel != nil {
		p.cancel()
	}
}

// loop sweeps every softDeletePurgeInterval until the newest delete is past its
// undo window and a sweep leaves nothing behind, then idles until wake.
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

// purge reclaims every run soft-deleted longer than ttl ago. It reports false
// when some of them could not be reclaimed and need another sweep.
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
