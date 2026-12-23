// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package textutil holds small string helpers for the daemon and CLI, free of
// dependencies so any package can import it.
package textutil

import (
	"fmt"
	"strings"
)

func Pluralize(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}

// Count renders "1 task" or "3 tasks".
func Count(n int, singular, plural string) string {
	return fmt.Sprintf("%d %s", n, Pluralize(n, singular, plural))
}

// JoinAnd lists items the way a sentence does: "a", "a and b", "a, b and c".
func JoinAnd(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

// Closest returns the nearest candidate by edit distance, ignoring case, or ""
// past the typo threshold of max(2, len/3). A candidate also scores by its stem
// (before the first "_") plus one, so `retrys` finds retry_attempts.
func Closest(target string, candidates []string) string {
	lowered := strings.ToLower(target)
	threshold := max(2, len(lowered)/3)
	best, bestDist := "", threshold+1
	for _, candidate := range candidates {
		key := strings.ToLower(candidate)
		d := levenshtein(lowered, key)
		if stem, _, ok := strings.Cut(key, "_"); ok {
			d = min(d, levenshtein(lowered, stem)+1)
		}
		if d < bestDist {
			best, bestDist = candidate, d
		}
	}
	return best
}

// levenshtein compares bytes: its inputs are short ASCII keys and names.
func levenshtein(a, b string) int {
	if a == b {
		return 0
	}
	prev := make([]int, len(b)+1)
	curr := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		curr[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			curr[j] = min(prev[j]+1, curr[j-1]+1, prev[j-1]+cost)
		}
		prev, curr = curr, prev
	}
	return prev[len(b)]
}
