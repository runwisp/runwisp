// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package notify

import (
	"path"
	"strings"
)

// Predicate decides whether a rule matches. Pure functions only, no I/O.
type Predicate func(*Event) bool

func MatchAll() Predicate { return func(*Event) bool { return true } }

// MatchFailure is the predicate behind the built-in failure route, so a task's
// `failures` policy also decides what is notified.
func MatchFailure() Predicate { return func(ev *Event) bool { return ev.IsFailure } }

// MatchOutcomes matches Outcome() tokens, the same ones a task's `failures`
// list uses.
func MatchOutcomes(tokens ...string) Predicate {
	if len(tokens) == 0 {
		return MatchAll()
	}
	set := make(map[string]struct{}, len(tokens))
	for _, t := range tokens {
		set[t] = struct{}{}
	}
	return func(ev *Event) bool {
		_, ok := set[ev.Outcome()]
		return ok
	}
}

// MatchTaskGlob matches the task name with path.Match. A blank pattern matches
// everything.
func MatchTaskGlob(pattern string) Predicate {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return MatchAll()
	}
	return func(ev *Event) bool {
		ok, err := path.Match(pattern, ev.TaskName)
		return err == nil && ok
	}
}

func And(preds ...Predicate) Predicate {
	if len(preds) == 0 {
		return MatchAll()
	}
	return func(ev *Event) bool {
		for _, p := range preds {
			if !p(ev) {
				return false
			}
		}
		return true
	}
}
