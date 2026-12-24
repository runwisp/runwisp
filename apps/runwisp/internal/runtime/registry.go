// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"maps"
	"sync"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// TaskRegistry owns the daemon's task set and guards it against a concurrent
// reload. A reload never changes a *model.Task in place, it Sets a new pointer, so
// runs in flight keep the definition they captured.
type TaskRegistry struct {
	mu    sync.RWMutex
	tasks map[string]*model.Task
}

// NewTaskRegistry copies the map: the scheduler reads the caller's under its own
// lock, and Go aborts the daemon when a reload writes to it meanwhile.
func NewTaskRegistry(tasks map[string]*model.Task) *TaskRegistry {
	own := make(map[string]*model.Task, len(tasks))
	maps.Copy(own, tasks)
	return &TaskRegistry{tasks: own}
}

func (r *TaskRegistry) Get(name string) (*model.Task, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	task, ok := r.tasks[name]
	return task, ok
}

// Range holds the read lock, so fn must not call back into the registry. It must
// not keep the pointer past a reload. Returning false stops.
func (r *TaskRegistry) Range(fn func(name string, task *model.Task) bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for name, task := range r.tasks {
		if !fn(name, task) {
			return
		}
	}
}

// Snapshot is a shallow copy of the map; the tasks are shared.
func (r *TaskRegistry) Snapshot() map[string]*model.Task {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return maps.Clone(r.tasks)
}

func (r *TaskRegistry) Set(task *model.Task) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tasks[task.Name] = task
}

func (r *TaskRegistry) Delete(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.tasks, name)
}

func (r *TaskRegistry) Len() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.tasks)
}
