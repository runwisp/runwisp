// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package fakeclock holds the hand-driven time fakes. It needs only the
// standard library and afterfunc, so even packages testutil imports can use it.
package fakeclock

import (
	"sync"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/afterfunc"
)

// Clock is a controllable time source; pass its Now method as the clock.
type Clock struct {
	mu  sync.Mutex
	now time.Time
}

func New(t time.Time) *Clock { return &Clock{now: t} }

func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// Timers is an afterfunc.Func whose callbacks run when the test calls FireAll.
type Timers struct {
	mu     sync.Mutex
	timers []*timer
}

// timer's stopped is guarded by the parent's lock, so a Stop from inside a
// callback never races the firing loop.
type timer struct {
	owner   *Timers
	delay   time.Duration
	fn      func()
	stopped bool
}

func (t *timer) Stop() bool {
	t.owner.mu.Lock()
	defer t.owner.mu.Unlock()
	was := t.stopped
	t.stopped = true
	return !was
}

func (m *Timers) After(d time.Duration, fn func()) afterfunc.Stopper {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := &timer{owner: m, delay: d, fn: fn}
	m.timers = append(m.timers, t)
	return t
}

func (m *Timers) Pending() int { return len(m.Armed()) }

func (m *Timers) Armed() []time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []time.Duration
	for _, t := range m.timers {
		if !t.stopped {
			out = append(out, t.delay)
		}
	}
	return out
}

// FireAll runs the armed callbacks in arming order, without the lock held, so
// they can arm or stop other timers.
func (m *Timers) FireAll() {
	m.mu.Lock()
	var due []*timer
	for _, t := range m.timers {
		if !t.stopped {
			t.stopped = true
			due = append(due, t)
		}
	}
	m.mu.Unlock()
	for _, t := range due {
		t.fn()
	}
}
