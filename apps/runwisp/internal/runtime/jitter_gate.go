// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"cmp"
	"slices"
	"sync"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/afterfunc"
)

// heldRun is a jittered fire not triggered yet. slot is its deadline and the
// release order. horizon is the task's window length: a gate run older than that
// no longer blocks the task.
type heldRun struct {
	taskName string
	tick     time.Time         // cron tick, backdated onto the run's CreatedAt
	slot     time.Time         // deadline = tick + spread offset
	horizon  time.Duration     // window length for the "free for this task" check
	timer    afterfunc.Stopper // breach timer; nil once triggered
}

// jitterGate aims at one jittered run in flight across the daemon. A fire starts
// when the gate frees for it or at its slot, whichever is first: back-to-back when
// the box is idle, spread out when it isn't. Only jittered cron runs take part.
//
// Lock order: gateMu, then the manager's mu (trigger takes it), never the reverse,
// so onComplete is called only after the manager lock is released. trigger may
// also take the scheduler's mutex, which is a leaf.
type jitterGate struct {
	now     func() time.Time
	after   afterfunc.Func
	trigger func(taskName string, tick time.Time) (runID string, started bool)

	mu       sync.Mutex
	pending  []*heldRun         // ordered by slot then name (EDF)
	inflight map[string]gateRun // runID → gate-triggered run
	closed   bool
}

// gateRun is a gate-triggered run in flight. While start is before slot, the run
// was pulled forward and a same-tick peer can take its slot over (see swapSlot).
type gateRun struct {
	start time.Time
	slot  time.Time
}

func newJitterGate(now func() time.Time, trigger func(string, time.Time) (string, bool)) *jitterGate {
	return &jitterGate{
		now:      now,
		after:    afterfunc.Real,
		trigger:  trigger,
		inflight: make(map[string]gateRun),
	}
}

// submit starts a fire at once if the gate is free, or holds it with a timer set
// to its slot. tick becomes CreatedAt.
func (g *jitterGate) submit(taskName string, tick, slot time.Time, window time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return
	}

	h := &heldRun{taskName: taskName, tick: tick, slot: slot, horizon: window}
	if !g.freeFor(window) {
		g.swapSlot(h)
	}
	g.insert(h)

	// Arm the timer before advancing: advance stops it if it pulls h forward.
	delay := max(h.slot.Sub(g.now()), 0)
	h.timer = g.after(delay, func() { g.breach(taskName) })

	g.advance()
}

// swapSlot fixes a race between fires of one tick, which arrive in no particular
// order. If a later-slot fire found the gate idle and started, an earlier-slot
// peer would breach at once and two runs would start at the tick. So the peer
// takes over the slot the started run no longer needs (capped at its own window)
// and hands it its own. A fire from a later tick may take one over too. The lock
// must be held.
func (g *jitterGate) swapSlot(h *heldRun) {
	id := ""
	for rid, r := range g.inflight {
		if r.start.Before(r.slot) && r.slot.After(h.slot) &&
			(id == "" || r.slot.After(g.inflight[id].slot)) {
			id = rid
		}
	}
	if id == "" {
		return
	}
	r := g.inflight[id]
	r.slot, h.slot = h.slot, minTime(r.slot, h.tick.Add(h.horizon))
	g.inflight[id] = r
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func cmpHeld(a, b *heldRun) int {
	return cmp.Or(a.slot.Compare(b.slot), cmp.Compare(a.taskName, b.taskName))
}

// insert keeps pending in cmpHeld order. The lock must be held.
func (g *jitterGate) insert(h *heldRun) {
	i, _ := slices.BinarySearchFunc(g.pending, h, cmpHeld)
	g.pending = slices.Insert(g.pending, i, h)
}

// advance starts every pending fire the gate is free for, earliest slot first.
// Each start usually blocks the rest, so one run is released at a time. The lock
// must be held.
func (g *jitterGate) advance() {
	for len(g.pending) > 0 {
		h := g.pending[0]
		if !g.freeFor(h.horizon) {
			return
		}
		g.pending = g.pending[1:]
		if h.timer != nil {
			h.timer.Stop()
		}
		g.fire(h)
	}
}

// breach starts a held fire at its slot though the gate is congested. It may lose
// a race with advance or shutdown, hence the "still pending" check. Takes the
// lock.
func (g *jitterGate) breach(taskName string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return
	}
	h, ok := g.remove(taskName)
	if !ok {
		return
	}
	g.fire(h)
}

// fire triggers the run and tracks it if it started or queued. A refused or
// rejected run is not tracked, since it never reaches onComplete. The lock must be
// held.
func (g *jitterGate) fire(h *heldRun) {
	runID, started := g.trigger(h.taskName, h.tick)
	if !started {
		return
	}
	g.inflight[runID] = gateRun{start: g.now(), slot: h.slot}
}

// freeFor reports whether every gate run has finished or is older than horizon.
// The lock must be held.
func (g *jitterGate) freeFor(horizon time.Duration) bool {
	now := g.now()
	for _, r := range g.inflight {
		if now.Sub(r.start) < horizon {
			return false
		}
	}
	return true
}

// remove drops the pending entry and stops its timer. The lock must be held.
func (g *jitterGate) remove(taskName string) (*heldRun, bool) {
	for i, h := range g.pending {
		if h.taskName == taskName {
			g.pending = slices.Delete(g.pending, i, i+1)
			if h.timer != nil {
				h.timer.Stop()
			}
			return h, true
		}
	}
	return nil, false
}

// onComplete is called for every finished run and ignores those the gate didn't
// trigger. Takes the lock; the manager lock must already be released.
func (g *jitterGate) onComplete(runID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.inflight[runID]; !ok {
		return
	}
	delete(g.inflight, runID)
	if len(g.inflight) == 0 {
		g.advance()
	}
}

// shutdown drops every pending fire, so no held task starts a run once the daemon
// shuts down. Takes the lock.
func (g *jitterGate) shutdown() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = true
	for _, h := range g.pending {
		if h.timer != nil {
			h.timer.Stop()
		}
	}
	g.pending = nil
}
