// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package uikit

import "strings"

var sparklineBlocks = []rune("▁▂▃▄▅▆▇█")

// Sparkline renders the last width samples, each clamped to 0-100. A short history
// is padded with leading spaces.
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
