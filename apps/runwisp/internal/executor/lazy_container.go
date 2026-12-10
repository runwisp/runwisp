// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// containerConnectTimeout bounds the first-connect probe (NewContainerBackend
// pings the daemon). A hung engine — socket accepts but never answers — must
// not block the probe indefinitely, because it runs under l.mu and would wedge
// every other task's container start behind it. A var (not const) so tests can
// shrink it.
var containerConnectTimeout = 10 * time.Second

// LazyContainerBackend defers Docker daemon connection until the first
// execution attempt. This prevents startup failure when the Docker daemon
// is temporarily unavailable.
type LazyContainerBackend struct {
	mu      sync.Mutex
	backend *ContainerBackend
	scope   string
}

// NewLazyContainerBackend returns a Backend that connects to Docker on first
// use. scope is the daemon's fingerprint (see ContainerBackend).
func NewLazyContainerBackend(scope string) Backend {
	return &LazyContainerBackend{scope: scope}
}

func (l *LazyContainerBackend) Start(ctx context.Context, task *model.Task, run *model.Run, def model.ExecutionDef) (*Process, error) {
	b, err := l.ensureConnected(ctx)
	if err != nil {
		return nil, fmt.Errorf("docker backend unavailable: %w", err)
	}
	return b.Start(ctx, task, run, def)
}

// Forget removes a removed task's cached image (ContainerBackend.Forget),
// connecting to the engine first if no run has yet.
func (l *LazyContainerBackend) Forget(ctx context.Context, task *model.Task) {
	b, err := l.ensureConnected(ctx)
	if err != nil {
		slog.Warn("Cannot remove a removed task's image: docker backend unavailable", "task", task.Name, "err", err)
		return
	}
	b.Forget(ctx, task)
}

// Probe connects to Docker or Podman now, so availability can be reported
// before the first run. A success is cached; a failure is retried next time.
func (l *LazyContainerBackend) Probe(ctx context.Context) error {
	if _, err := l.ensureConnected(ctx); err != nil {
		return fmt.Errorf("docker backend unavailable: %w", err)
	}
	return nil
}

func (l *LazyContainerBackend) ensureConnected(ctx context.Context) (*ContainerBackend, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.backend != nil {
		return l.backend, nil
	}
	// The run's ctx carries no deadline of its own (a service run outlives any
	// timeout); the caller's ctx still cancels earlier if the run is stopped.
	probeCtx, cancel := context.WithTimeout(ctx, containerConnectTimeout)
	defer cancel()
	b, err := NewContainerBackend(probeCtx, l.scope)
	if err != nil {
		return nil, err
	}
	l.backend = b
	return b, nil
}
