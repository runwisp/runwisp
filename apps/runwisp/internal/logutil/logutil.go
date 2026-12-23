// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package logutil reads and writes run logs: the log file, its rotated segment and
// the hidden sidecar next to them (line index, metadata, frame history, chat).
package logutil

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// LogIndexInterval is the number of lines between index entries.
const LogIndexInterval = 1024

// ResolveRunLogPath is {logDir}/{sanitizedTask}/{YYYYMMDD}_{HHMMSS}_{runID}.log.
// The time is UTC, so a host timezone change doesn't move it, and the run ID is
// whole, so two runs in the same second can't share a path.
func ResolveRunLogPath(logDir, taskName, runID string, createdAt time.Time) string {
	sanitized := model.SanitizeTaskName(taskName)
	ts := createdAt.UTC().Format("20060102_150405")
	return filepath.Join(logDir, sanitized, fmt.Sprintf("%s_%s.log", ts, runID))
}

// PrevPath is the segment a rotation moved away, hidden like the sidecar.
func PrevPath(logPath string) string {
	return filepath.Join(filepath.Dir(logPath), "."+filepath.Base(logPath)+".prev")
}

// LogFiles lists every file a run's log owns, in deletion order: the sidecar
// goes last so it stays available while any log segment remains.
func LogFiles(logPath string) []string {
	return []string{PrevPath(logPath), logPath, MetaPath(logPath)}
}

func RemoveLogFiles(logPath string) error {
	if logPath == "" {
		return nil
	}
	for _, p := range LogFiles(logPath) {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// RemoveRunLogs removes a run's log files, then any task directories left
// empty under logDir.
func RemoveRunLogs(logDir, taskName, runID string, createdAt time.Time) error {
	if logDir == "" {
		return nil
	}
	logPath := ResolveRunLogPath(logDir, taskName, runID, createdAt)
	if err := RemoveLogFiles(logPath); err != nil {
		return err
	}
	RemoveEmptyParents(logPath, logDir)
	return nil
}

// RemoveEmptyParents removes empty directories between path and stopAt
// (exclusive), up to the first one it can't remove.
func RemoveEmptyParents(path, stopAt string) {
	dir := filepath.Dir(path)
	absStop, _ := filepath.Abs(stopAt)
	for {
		absDir, _ := filepath.Abs(dir)
		if absDir == absStop || dir == "." || dir == "/" {
			break
		}
		if err := os.Remove(dir); err != nil {
			break
		}
		dir = filepath.Dir(dir)
	}
}
