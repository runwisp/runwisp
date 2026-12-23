// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// fileDigest is one file's content hash, or the fact that it didn't exist: a
// file that appears later is a change too.
type fileDigest struct {
	path   string
	exists bool
	sum    [sha256.Size]byte
}

func digestFile(path string) fileDigest {
	data, err := os.ReadFile(path)
	if err != nil {
		return fileDigest{path: path}
	}
	return fileDigest{path: path, exists: true, sum: sha256.Sum256(data)}
}

// Snapshot records the on-disk identity of every config input when a config
// became live, so the daemon can tell the operator about edits that aren't live
// yet (config_stale). The mutex guards Stale against a concurrent Refresh.
type Snapshot struct {
	mu       sync.Mutex
	pins     snapshotPins
	loadedAt time.Time
}

// snapshotPins keeps the two glob sets apart because they expand by different
// rules: include_cron only sees what crond would read. A plain glob would count
// /etc/cron.d/.placeholder and report a change forever.
type snapshotPins struct {
	files []fileDigest
	root  string
	// globs are the include patterns, bootMatched what they matched at load.
	globs       []string
	bootMatched []string
	// The same for include_cron, with the crond-eligibility filter applied.
	cronGlobs []string
	bootCron  []string
	// cronFiles are also hashed in files; CronChanged uses them to name the
	// crontabs among the changed inputs.
	cronFiles []string
}

func NewSnapshot(path string, cfg *Config, now time.Time) *Snapshot {
	return &Snapshot{pins: snapshotInputs(path, cfg), loadedAt: now}
}

// Refresh re-pins the snapshot after a successful reload.
func (s *Snapshot) Refresh(path string, cfg *Config, now time.Time) {
	pins := snapshotInputs(path, cfg)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pins = pins
	s.loadedAt = now
}

func snapshotInputs(path string, cfg *Config) snapshotPins {
	var pins snapshotPins
	var paths []string
	if !cfg.fromDocument {
		paths = append(paths, path)
	}
	pins.root = path
	if abs, err := filepath.Abs(path); err == nil {
		pins.root = abs
	}
	paths = append(paths, cfg.watchFiles...)
	pins.globs = cfg.includeGlobs
	pins.bootMatched = slices.Sorted(slices.Values(cfg.includeFiles))
	pins.cronGlobs = cfg.cronGlobs
	pins.bootCron = slices.Sorted(slices.Values(cfg.cronMatched))
	pins.cronFiles = cfg.cronFiles

	seen := make(map[string]struct{}, len(paths))
	pins.files = make([]fileDigest, 0, len(paths))
	for _, p := range paths {
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		pins.files = append(pins.files, digestFile(p))
	}
	return pins
}

// LoadedAt is when this config became the live one.
func (s *Snapshot) LoadedAt() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadedAt
}

// pinned copies the pins under the lock. Refresh replaces the slices wholesale
// and never mutates them, so the copy is safe to read without it.
func (s *Snapshot) pinned() snapshotPins {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pins
}

// Stale reports whether any watched file, or what the include globs match,
// differs from the last pin. It reads the disk per call instead of using a
// watcher: the daemon never reacts on its own.
func (s *Snapshot) Stale() bool {
	pins := s.pinned()
	for _, f := range pins.files {
		if digestFile(f.path) != f {
			return true
		}
	}
	if len(pins.globs) > 0 && !slices.Equal(globMatches(pins.globs, pins.root, false), pins.bootMatched) {
		return true
	}
	if len(pins.cronGlobs) > 0 && !slices.Equal(globMatches(pins.cronGlobs, pins.root, true), pins.bootCron) {
		return true
	}
	return false
}

// CronChanged names the crontabs that differ from the last pin, sorted,
// including ones that joined or left an include_cron glob. Like Stale it never
// reloads anything.
func (s *Snapshot) CronChanged() []string {
	pins := s.pinned()
	var changed []string
	for _, f := range pins.files {
		if slices.Contains(pins.cronFiles, f.path) && digestFile(f.path) != f {
			changed = append(changed, f.path)
		}
	}
	if len(pins.cronGlobs) > 0 {
		now := globMatches(pins.cronGlobs, pins.root, true)
		for _, p := range now {
			if !slices.Contains(pins.bootCron, p) {
				changed = append(changed, p)
			}
		}
		for _, p := range pins.bootCron {
			if !slices.Contains(now, p) {
				changed = append(changed, p)
			}
		}
	}
	slices.Sort(changed)
	return slices.Compact(changed)
}

// globMatches returns the sorted, deduplicated matches the way the loader
// computed them, or it would differ from the boot set forever. A bad pattern
// yields no matches rather than an error.
func globMatches(globs []string, root string, crond bool) []string {
	seen := make(map[string]struct{})
	var matched []string
	for _, g := range globs {
		matched = appendGlobHits(matched, globHits(g, crond), root, seen)
	}
	slices.Sort(matched)
	return matched
}

func globHits(pattern string, crond bool) []string {
	hits, err := filepath.Glob(pattern)
	if err != nil {
		return nil
	}
	if crond && hasGlobMeta(pattern) {
		hits, _ = partitionCrondEligible(hits, nil)
	}
	return hits
}
