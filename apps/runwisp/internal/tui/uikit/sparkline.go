// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package uikit

import "strings"

// sparklineBlocks are the block-height levels of a sparkline, lowest to highest.
var sparklineBlocks = []rune("▁▂▃▄▅▆▇█")

// Sparkline renders the last width samples of history as a single-line
// block-character sparkline (▁▂▃▄▅▆▇█), each value clamped to 0-100 and
// mapped onto the block levels. Missing leading samples render as spaces, so
// a short history starts part way across.
func Sparkline(history []float64, width int) string {
	start := max(len(history)-width, 0)
	var b strings.Builder
	b.WriteString(strings.Repeat(" ", max(width-(len(history)-start), 0)))
	for _, val := range history[start:] {
		val = min(max(val, 0), 100)
		b.WriteRune(sparklineBlocks[int(val/100*float64(len(sparklineBlocks)-1))])
	}
	return b.String()
}
