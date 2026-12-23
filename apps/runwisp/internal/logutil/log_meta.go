// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package logutil

import "path/filepath"

// LogMeta is the rotation state that keeps line numbers and byte offsets right
// across tail-mode rotations.
type LogMeta struct {
	RotatedLines int64 `json:"rl"`
	RotatedBytes int64 `json:"rb"`
	// PrevStart is the absolute line `.prev` starts at. It is above 0 from the
	// second rotation on, so readers must number `.prev` from here, not from 0.
	PrevStart  int64 `json:"ps,omitempty"`
	FinalLines int64 `json:"fl,omitempty"`
	Finalized  bool  `json:"fin,omitempty"`
}

// MetaPath is a log's sidecar file, hidden so `ls` shows only the logs.
func MetaPath(logPath string) string {
	return filepath.Join(filepath.Dir(logPath), "."+filepath.Base(logPath)+".meta")
}

// ReadLogMeta returns the zero value when no metadata was written yet or the
// sidecar is missing or corrupt.
func ReadLogMeta(logPath string) LogMeta {
	return ReadSidecar(logPath).Meta
}
