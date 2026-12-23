// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package jitter computes a start slot for each task within its jitter window. It
// has no cron, clock or state: the same windows always yield the same slots. A
// slot is a deadline, since the runtime gate starts runs early when the box is
// idle.
package jitter

import (
	"cmp"
	"slices"
	"time"
)

// Window is one task's constraint. Phase is the next fire as a time of day (base
// mod 24h); the start may land in [Phase, Phase+Length]. Name breaks ties.
type Window struct {
	Name   string
	Phase  time.Duration
	Length time.Duration
}

// Place returns each window's offset within [0, Length], by name. Every cluster of
// overlapping windows is spread to maximize the smallest gap between starts, so a
// backlog drains evenly. A lone window gets 0. Input order doesn't matter.
func Place(windows []Window) map[string]time.Duration {
	out := make(map[string]time.Duration, len(windows))
	if len(windows) == 0 {
		return out
	}

	ws := slices.Clone(windows)
	// Earliest deadline first, so greedy gives the tightest window the earliest
	// slot.
	slices.SortFunc(ws, func(a, b Window) int {
		return cmp.Or(
			cmp.Compare(a.Phase, b.Phase),
			cmp.Compare(a.Length, b.Length),
			cmp.Compare(a.Name, b.Name),
		)
	})

	for _, cluster := range clusters(ws) {
		spread(cluster, out)
	}
	return out
}

// clusters splits phase-sorted windows into chains of overlapping ranges, so a
// tight window doesn't compress the spread of an unrelated group.
func clusters(ws []Window) [][]Window {
	var groups [][]Window
	cur := []Window{ws[0]}
	end := ws[0].Phase + ws[0].Length
	for _, w := range ws[1:] {
		if w.Phase > end {
			groups = append(groups, cur)
			cur = []Window{w}
			end = w.Phase + w.Length
			continue
		}
		cur = append(cur, w)
		if e := w.Phase + w.Length; e > end {
			end = e
		}
	}
	return append(groups, cur)
}

// spread binary-searches the largest gap for which greedy fits every window of the
// cluster. A gap of 0 always fits.
func spread(ws []Window, out map[string]time.Duration) {
	if len(ws) == 1 {
		out[ws[0].Name] = 0
		return
	}

	minPhase := ws[0].Phase // phase-sorted, so the first is the earliest
	var maxEnd time.Duration
	for _, w := range ws {
		if end := w.Phase + w.Length; end > maxEnd {
			maxEnd = end
		}
	}
	lo, hi := time.Duration(0), maxEnd-minPhase
	for lo < hi {
		mid := lo + (hi-lo+1)/2
		if _, ok := greedy(ws, mid); ok {
			lo = mid
		} else {
			hi = mid - 1
		}
	}

	starts, _ := greedy(ws, lo)
	for i, w := range ws {
		out[w.Name] = starts[i] - w.Phase
	}
}

// greedy puts each window, in order, at the earliest point inside it that is at
// least gap after the previous start; false if one doesn't fit. A suboptimal order
// only leads to a smaller gap, never to a start outside a window.
func greedy(ws []Window, gap time.Duration) ([]time.Duration, bool) {
	starts := make([]time.Duration, len(ws))
	var prev time.Duration
	for i, w := range ws {
		t := w.Phase
		if i > 0 && prev+gap > t {
			t = prev + gap
		}
		if t > w.Phase+w.Length {
			return nil, false
		}
		starts[i] = t
		prev = t
	}
	return starts, true
}
