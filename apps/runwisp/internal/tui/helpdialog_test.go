// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import "testing"

// One long key combo sizes the whole key column, and the descriptions squeezed
// beside it wrap on every row, so combos stay short.
func TestHelpKeyColumnLeavesRoomForDescriptions(t *testing.T) {
	if w := helpKeyColWidth(false); w > 20 {
		t.Fatalf("key column is %d cells; split the longest combo into rows", w)
	}
}
