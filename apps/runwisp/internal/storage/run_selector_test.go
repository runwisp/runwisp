// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"strings"
	"testing"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
)

func TestSearchTerm(t *testing.T) {
	assert.Equal(t, "foo", searchTerm("Foo"))
	assert.Equal(t, "%a_b%", searchTerm("%A_b%"), "wildcard characters are kept as typed")
	assert.Len(t, searchTerm(strings.Repeat("a", maxSearchQueryLength+50)), maxSearchQueryLength)
	// 33 full 3-byte runes take 99 bytes, so a cut at byte 100 would land
	// inside the 34th.
	assert.Equal(t, strings.Repeat("中", 33), searchTerm(strings.Repeat("中", 40)))
}

func TestExceptIDsForSlice_EmptyInputYieldsSentinelOnly(t *testing.T) {
	// Empty input must still produce a one-element slice so sqlc.slice
	// expands to `NOT IN ('')` — matching every real (non-empty) ULID.
	got := exceptIDsForSlice(nil)
	assert.Equal(t, []string{""}, got)
	got = exceptIDsForSlice([]string{})
	assert.Equal(t, []string{""}, got)
}

func TestExceptIDsForSlice_PopulatedInputPrependsSentinel(t *testing.T) {
	got := exceptIDsForSlice([]string{"a", "b"})
	assert.Equal(t, []string{"", "a", "b"}, got)
}

func TestRunSelector_Validate(t *testing.T) {
	// MatchAll with IDs is a misuse — exactly one mode must be active.
	err := model.RunSelector{MatchAll: true, IDs: []string{"a"}}.Validate()
	assert.Error(t, err)

	// Explicit mode with empty IDs is rejected.
	err = model.RunSelector{MatchAll: false}.Validate()
	assert.Error(t, err)

	// Valid explicit selector.
	err = model.RunSelector{IDs: []string{"a"}}.Validate()
	assert.NoError(t, err)

	// Valid MatchAll selector.
	err = model.RunSelector{MatchAll: true}.Validate()
	assert.NoError(t, err)
}
