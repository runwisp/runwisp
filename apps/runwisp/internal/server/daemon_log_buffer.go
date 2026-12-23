// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"strings"
	"sync"
)

// DaemonLogBuffer is a ring of the daemon's latest log lines with live
// subscribers. Safe for concurrent use.
type DaemonLogBuffer struct {
	mu          sync.Mutex
	lines       []string
	head        int // next write position
	count       int
	capacity    int
	subscribers map[int]chan string
	nextSubID   int
}

func NewDaemonLogBuffer(capacity int) *DaemonLogBuffer {
	return &DaemonLogBuffer{
		lines:       make([]string, capacity),
		capacity:    capacity,
		subscribers: make(map[int]chan string),
	}
}

// Write splits its input on newlines.
func (b *DaemonLogBuffer) Write(p []byte) (int, error) {
	raw := strings.TrimRight(string(p), "\r\n")
	if raw == "" {
		return len(p), nil
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}

		b.lines[b.head] = line
		b.head = (b.head + 1) % b.capacity
		if b.count < b.capacity {
			b.count++
		}

		for _, ch := range b.subscribers {
			select {
			case ch <- line:
			default:
			}
		}
	}

	return len(p), nil
}

func (b *DaemonLogBuffer) linesLocked(n int) []string {
	if n > b.count {
		n = b.count
	}
	if n == 0 {
		return nil
	}

	result := make([]string, n)
	start := (b.head - n + b.capacity) % b.capacity
	for i := range n {
		result[i] = b.lines[(start+i)%b.capacity]
	}
	return result
}

// SubscribeWithBacklog subscribes and copies the last n lines under one lock, so no
// line is missed or delivered twice.
func (b *DaemonLogBuffer) SubscribeWithBacklog(n int) (int, []string, <-chan string) {
	b.mu.Lock()
	defer b.mu.Unlock()

	id := b.nextSubID
	b.nextSubID++
	ch := make(chan string, 64)
	b.subscribers[id] = ch
	return id, b.linesLocked(n), ch
}

func (b *DaemonLogBuffer) Unsubscribe(id int) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if ch, ok := b.subscribers[id]; ok {
		delete(b.subscribers, id)
		close(ch)
	}
}
