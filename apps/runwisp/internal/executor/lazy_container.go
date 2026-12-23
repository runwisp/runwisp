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

// containerConnectTimeout bounds the first connect. It runs under l.mu, so a
// hung engine would block every other task's container start behind it. A var
// so tests can shrink it.
var containerConnectTimeout = 10 * time.Second

// LazyContainerBackend connects to Docker on first use, so the daemon boots
// without it.
type LazyContainerBackend struct {
	mu      sync.Mutex
	backend *ContainerBackend
	scope   string
}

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

// Forget removes a removed task's cached image.
func (l *LazyContainerBackend) Forget(ctx context.Context, task *model.Task) {
	b, err := l.ensureConnected(ctx)
	if err != nil {
		slog.Warn("Cannot remove a removed task's image: docker backend unavailable", "task", task.Name, "err", err)
		return
	}
	b.Forget(ctx, task)
}

// Probe connects to Docker or Podman now. Success is cached; a failure is
// retried next time.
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
	// The run's ctx may carry no deadline of its own.
	probeCtx, cancel := context.WithTimeout(ctx, containerConnectTimeout)
	defer cancel()
	b, err := NewContainerBackend(probeCtx, l.scope)
	if err != nil {
		return nil, err
	}
	l.backend = b
	return b, nil
}
