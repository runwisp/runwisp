// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package uikit

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSparkline(t *testing.T) {
	tests := []struct {
		name    string
		history []float64
		width   int
		want    string
	}{
		{"empty", nil, 5, "     "},
		{"fewer-than-width-pads-left", []float64{0, 100}, 5, "   ▁█"},
		{"clamps-out-of-range", []float64{-10, 200}, 2, "▁█"},
		{"truncates-to-last-width", []float64{0, 50, 100}, 2, "▄█"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, Sparkline(tt.history, tt.width))
		})
	}
}
