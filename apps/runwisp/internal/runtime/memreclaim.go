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

// defaultMemReclaimInterval is just under the two minutes after which the Go
// runtime forces a GC on an idle process. Ours replaces that one and also gives
// back the pages the GC touched. It doesn't depend on retention running.
const defaultMemReclaimInterval = 110 * time.Second

// firstMemReclaimDelay is short because startup is an idle daemon's biggest spike,
// but lets the soft-delete purger's boot sweeps finish.
const firstMemReclaimDelay = 15 * time.Second

// memReclaimIntervalEnv is a Go duration ("5m").
const memReclaimIntervalEnv = "RUNWISP_MEM_RECLAIM_INTERVAL"

// MemoryReclaimer periodically returns memory to the OS, so RSS follows what the
// daemon uses rather than the peak left by startup, log streaming or retention.
type MemoryReclaimer struct {
	interval   time.Duration
	firstDelay time.Duration
	reclaim    func()
	// shrink makes a store give its caches back (SQLite's PRAGMA shrink_memory);
	// may be nil.
	shrink func(context.Context) error
	first  *time.Timer
	cancel context.CancelFunc
}

// NewMemoryReclaimer's shrink may be nil.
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

// reclaimOnce shrinks the caches first, so the GC can collect their pages.
func (r *MemoryReclaimer) reclaimOnce(ctx context.Context) {
	if r.shrink != nil {
		if err := r.shrink(ctx); err != nil {
			slog.Debug("memory reclaim shrink hook failed", "err", err)
		}
	}
	r.reclaim()
}
