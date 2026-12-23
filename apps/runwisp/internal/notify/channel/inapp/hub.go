// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package inapp is the in-app notification sink: it folds repeats (Coalescer),
// persists them, and fans updates out to the TUI and Web UI (Hub).
package inapp

import (
	"sync"

	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
)

// Update is what SSE clients get. Notification is the row's current state, zero
// for a count-only update. UnreadCount is read from the database after the
// change.
type Update struct {
	Type         string
	Notification storage.Notification
	UnreadCount  int64
}

const (
	UpdateTypeCreated            = "notification.created"
	UpdateTypeUpdated            = "notification.updated"
	UpdateTypeUnreadCountChanged = "notification.unreadCountChanged"
)

type Subscriber struct {
	ch chan Update
}

func (s *Subscriber) Channel() <-chan Update { return s.ch }

// Hub is an in-memory pub/sub for SSE clients. A slow subscriber loses its
// oldest updates; pages recover by reloading over REST.
type Hub struct {
	mu      sync.RWMutex
	subs    map[*Subscriber]struct{}
	bufSize int
}

// NewHub takes the channel capacity per subscriber.
func NewHub(bufSize int) *Hub {
	return &Hub{
		subs:    make(map[*Subscriber]struct{}),
		bufSize: bufSize,
	}
}

func (h *Hub) Subscribe() (*Subscriber, func()) {
	s := &Subscriber{ch: make(chan Update, h.bufSize)}
	h.mu.Lock()
	h.subs[s] = struct{}{}
	h.mu.Unlock()
	return s, func() {
		h.mu.Lock()
		delete(h.subs, s)
		close(s.ch)
		h.mu.Unlock()
	}
}

// Publish never drops the newest update, only a full subscriber's oldest,
// because each carries the current UnreadCount.
//
// It sends under the read lock, so that unsubscribe can't close the channel
// meanwhile: a send on a closed channel panics even in a select with default.
// Nothing here blocks, so the lock is never held for long.
func (h *Hub) Publish(u Update) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for s := range h.subs {
		events.SendDropOldest(s.ch, u, nil)
	}
}
