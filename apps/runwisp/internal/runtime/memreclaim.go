// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"os"
	rdebug "runtime/debug"
	"time"

	"log/slog"

	"github.com/runwisp/runwisp/apps/runwisp/internal/crashguard"
)

// defaultMemReclaimInterval is how often the reclaimer returns freed heap to
// the OS at steady state. Decoupled from retention so RSS is reclaimed even
// when retention is disabled or a sweep finds nothing to delete.
//
// It sits just under the two minutes after which the Go runtime forces a GC on
// an idle process. Ours therefore replaces that GC instead of adding one, and
// unlike the runtime's it gives back the pages the GC touched.
const defaultMemReclaimInterval = 110 * time.Second

// firstMemReclaimDelay is how long after Start the first reclaim runs. Startup is
// the biggest spike an idle daemon ever sees, so it is not left to sit for a
// whole interval; the delay lets the soft-delete purger's boot sweeps finish.
const firstMemReclaimDelay = 15 * time.Second

// memReclaimIntervalEnv lets operators tune the cadence via a Go duration
// string (e.g. "5m"). Env-only by design — it is an operational knob, not part
// of the TOML task surface.
const memReclaimIntervalEnv = "RUNWISP_MEM_RECLAIM_INTERVAL"

// MemoryReclaimer periodically forces a GC + scavenge (debug.FreeOSMemory),
// unmaps binary pages only startup needed (releaseBinaryPages) and runs an
// optional shrink hook (e.g. SQLite PRAGMA shrink_memory), so the daemon's RSS
// tracks its live working set instead of sitting at the high-water mark left by
// startup and later spikes: log streaming, large log-page reads, retention
// batches.
type MemoryReclaimer struct {
	interval   time.Duration
	firstDelay time.Duration
	// reclaim returns freed heap and idle binary pages to the OS. A field (not a
	// direct call) so tests assert cadence without a real GC.
	reclaim func()
	// shrink releases caches held by downstream stores back to their allocator;
	// nil when the store has nothing to shrink.
	shrink func(context.Context) error
	first  *time.Timer
	cancel context.CancelFunc
}

// NewMemoryReclaimer builds a reclaimer at the default cadence (overridable via
// RUNWISP_MEM_RECLAIM_INTERVAL). shrink may be nil.
func NewMemoryReclaimer(shrink func(context.Context) error) *MemoryReclaimer {
	return &MemoryReclaimer{
		interval:   resolveReclaimInterval(),
		firstDelay: firstMemReclaimDelay,
		reclaim: func() {
			rdebug.FreeOSMemory()
			releaseBinaryPages() // last: the GC itself pages code in
		},
		shrink: shrink,
	}
}

func resolveReclaimInterval() time.Duration {
	raw, ok := os.LookupEnv(memReclaimIntervalEnv)
	if !ok {
		return defaultMemReclaimInterval
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		slog.Warn("invalid "+memReclaimIntervalEnv+"; using default",
			"value", raw, "default", defaultMemReclaimInterval)
		return defaultMemReclaimInterval
	}
	return d
}

func (r *MemoryReclaimer) Start() {
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	r.first = time.AfterFunc(r.firstDelay, func() {
		defer crashguard.Guard()
		r.reclaimOnce(ctx)
	})
	startTicker(ctx, r.interval, "Stopping memory reclaimer", r.reclaimOnce)
}

func (r *MemoryReclaimer) Stop() {
	if r.cancel != nil {
		r.first.Stop()
		r.cancel()
	}
}

// reclaimOnce shrinks downstream caches first (so the freed pages become
// collectable), then hands free heap and idle binary pages back to the OS.
func (r *MemoryReclaimer) reclaimOnce(ctx context.Context) {
	if r.shrink != nil {
		if err := r.shrink(ctx); err != nil {
			slog.Debug("memory reclaim shrink hook failed", "err", err)
		}
	}
	r.reclaim()
}
