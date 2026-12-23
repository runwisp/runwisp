// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"sync"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
)

const (
	// appEventRingSize covers minutes of events, far more than a reconnect takes.
	appEventRingSize = 1024
	// appSubBufSize only has to hold a burst that arrives while the pump is
	// sending. On overflow the connection is dropped and replays on reconnect.
	appSubBufSize = 64
)

// seqEvent's id becomes the SSE `id:` field, from which a browser resumes.
type seqEvent struct {
	id int
	ev events.Event
}

// appSub is one live SSE connection. dead is closed once when it falls behind, so
// the client reconnects and replays instead of silently losing events.
type appSub struct {
	ch         chan seqEvent
	dead       chan struct{}
	overflowed bool // guards the single close(dead); touched only under appEventLog.mu
	// resync: the client's cursor can't be satisfied (another boot, or evicted
	// from the ring), so it must refetch its state. Set at subscribe only.
	resync bool
}

// appEventLog is the SSE stream's only bus consumer. It numbers events, keeps the
// last appEventRingSize in a ring and fans them out, so a reconnecting client can
// replay what it missed.
type appEventLog struct {
	mu   sync.Mutex
	seq  int
	ring []seqEvent
	subs map[*appSub]struct{}
}

// newAppEventLog seeds ids with the boot time in microseconds, so ids of different
// boots don't collide and nothing has to be stored. That is ~1.8e15, below JS's
// 2^53.
func newAppEventLog(now func() time.Time) *appEventLog {
	return &appEventLog{seq: int(now().UnixMicro()), subs: make(map[*appSub]struct{})}
}

// ingest runs on the publisher's goroutine, so it must never block: a full
// subscriber is disconnected, not waited for.
//
// The fan-out MUST share one lock with the ring append. Otherwise a concurrent
// subscribe could get an event both from the ring and live.
func (l *appEventLog) ingest(ev events.Event) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.seq++
	e := seqEvent{id: l.seq, ev: ev}

	l.ring = append(l.ring, e)
	if len(l.ring) > appEventRingSize {
		// ponytail: reslice ring; append reallocates periodically so memory
		// stays bounded to ~2x the window. Fixed-array head/count only if
		// profiling ever shows the churn matters.
		l.ring = l.ring[1:]
	}

	for s := range l.subs {
		if s.overflowed {
			continue
		}
		select {
		case s.ch <- e:
		default:
			s.overflowed = true
			close(s.dead)
		}
	}
}

// subscribe copies the ring past lastEventID and registers the subscriber under
// one lock, so every retained event arrives exactly once, replayed or live.
//
// lastEventID <= 0 means a new client: live events only, no replay. When the
// cursor can't be satisfied (sub.resync), replay is what the ring still holds and
// the caller must tell the client to refetch.
//
// unsub never closes sub.ch, so ingest can't send on a closed channel.
func (l *appEventLog) subscribe(lastEventID int) (replay []seqEvent, sub *appSub, unsub func()) {
	l.mu.Lock()
	defer l.mu.Unlock()

	sub = &appSub{ch: make(chan seqEvent, appSubBufSize), dead: make(chan struct{})}

	if lastEventID > 0 {
		// Ids are contiguous, so the oldest retained one is seq-len(ring)+1. A cursor
		// ahead of the head (another boot, or bogus) or more than one behind the
		// oldest means events were lost.
		oldest := l.seq - len(l.ring) + 1
		sub.resync = lastEventID > l.seq || lastEventID < oldest-1
		for _, e := range l.ring {
			if e.id > lastEventID {
				replay = append(replay, e) // fresh slice; does not alias l.ring
			}
		}
	}

	l.subs[sub] = struct{}{}

	unsub = func() {
		l.mu.Lock()
		delete(l.subs, sub)
		l.mu.Unlock()
	}
	return replay, sub, unsub
}
