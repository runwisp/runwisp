// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package logutil

// Frame history holds the earlier states of a settled progress bar or redraw,
// one `f` sidecar record per commit group:
//
// 	{"n":<anchor>,"frames":[["row0","row1",...],...]}
//
// anchor is the group's first committed line and each frame is the whole region;
// the final state is not repeated. It is best-effort: losing it never affects
// the log itself.

type frameHistoryEntry struct {
	N      int64      `json:"n"`
	Frames [][]string `json:"frames"`
}

// ReadFrameHistory returns the frames recorded for the group anchored at line n.
func ReadFrameHistory(logPath string, n int64) ([][]string, bool) {
	frames, ok := ReadSidecar(logPath).Frames[n]
	return frames, ok
}

// ReadFrameHistoryCounts maps each anchor line to its number of frames.
func ReadFrameHistoryCounts(logPath string) map[int64]int {
	frames := ReadSidecar(logPath).Frames
	counts := make(map[int64]int, len(frames))
	for anchor, f := range frames {
		counts[anchor] = len(f)
	}
	return counts
}
