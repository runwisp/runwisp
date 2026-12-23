// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"sync"

	"github.com/runwisp/runwisp/apps/runwisp/internal/crashguard"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// RunPersistenceHook stores a run transition. Shutdown cancels ctx, so a write in
// progress can't hang the daemon on a wedged DB. A write that hasn't started never
// sees a cancelled ctx (see worker).
type RunPersistenceHook func(ctx context.Context, run *model.Run, isNew bool)

type persistTask struct {
	run   *model.Run
	isNew bool
	// write is set for a write that isn't a run transition.
	write func(ctx context.Context)
	// done marks a Flush sentinel, which the worker closes. The channel is FIFO
	// with a single worker, so reaching it proves every earlier task was applied.
	done chan struct{}
}

// PersistenceCoordinator stores run state on one worker goroutine, fed by a
// buffered channel, so callers don't wait for I/O.
type PersistenceCoordinator struct {
	hook   RunPersistenceHook
	ch     chan persistTask
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func NewPersistenceCoordinator(bufferSize int) *PersistenceCoordinator {
	ctx, cancel := context.WithCancel(context.Background())
	pc := &PersistenceCoordinator{
		ch:     make(chan persistTask, bufferSize),
		ctx:    ctx,
		cancel: cancel,
	}
	pc.wg.Add(1)
	go pc.worker(ctx)
	return pc
}

func (pc *PersistenceCoordinator) BindHook(hook RunPersistenceHook) {
	pc.hook = hook
}

func (pc *PersistenceCoordinator) PersistNew(run *model.Run) {
	if pc.hook != nil {
		pc.enqueue(persistTask{run: run.Copy(), isNew: true})
	}
}

func (pc *PersistenceCoordinator) PersistExisting(run *model.Run) {
	if pc.hook != nil {
		pc.enqueue(persistTask{run: run.Copy(), isNew: false})
	}
}

// Persist enqueues a write that isn't a run transition, in order with the others.
func (pc *PersistenceCoordinator) Persist(write func(ctx context.Context)) {
	pc.enqueue(persistTask{write: write})
}

// Flush blocks until everything enqueued before it has been applied. It returns at
// once when the coordinator is shutting down.
func (pc *PersistenceCoordinator) Flush() {
	done := make(chan struct{})
	select {
	case <-pc.ctx.Done():
		return
	case pc.ch <- persistTask{done: done}:
	}
	select {
	case <-pc.ctx.Done():
	case <-done:
	}
}

// Shutdown applies what is pending, then stops the worker.
func (pc *PersistenceCoordinator) Shutdown() {
	pc.cancel()
	pc.wg.Wait()
}

func (pc *PersistenceCoordinator) enqueue(task persistTask) {
	select {
	case <-pc.ctx.Done():
		return
	case pc.ch <- task:
	}
}

func (pc *PersistenceCoordinator) worker(ctx context.Context) {
	defer crashguard.Guard()
	defer pc.wg.Done()
	// For tasks that start once ctx is already cancelled, in the drain loop below
	// or when select picks one in that instant. Giving them the cancelled ctx
	// would drop data and bound nothing.
	drainCtx := context.WithoutCancel(ctx)
	for {
		select {
		case task := <-pc.ch:
			applyCtx := ctx
			if ctx.Err() != nil {
				applyCtx = drainCtx
			}
			pc.apply(applyCtx, task)
		case <-ctx.Done():
			for {
				select {
				case task := <-pc.ch:
					pc.apply(drainCtx, task)
				default:
					return
				}
			}
		}
	}
}

func (pc *PersistenceCoordinator) apply(ctx context.Context, task persistTask) {
	if task.done != nil {
		close(task.done)
		return
	}
	if task.write != nil {
		task.write(ctx)
		return
	}
	pc.hook(ctx, task.run, task.isNew)
}
