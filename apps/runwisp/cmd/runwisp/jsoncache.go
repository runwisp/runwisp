// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"encoding/json"
	"os"
	"path/filepath"

	"log/slog"

	"github.com/runwisp/runwisp/apps/runwisp/internal/datadir"
)

// runwispCacheFile puts name in the per-user OS cache dir, because a remote
// client has no data dir of its own.
func runwispCacheFile(name string) (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "runwisp", name), nil
}

// loadJSONCacheMap returns an empty map for a missing or corrupt file.
func loadJSONCacheMap[V any](path string) map[string]V {
	cache := map[string]V{}
	data, err := os.ReadFile(path)
	if err != nil {
		return cache
	}
	_ = json.Unmarshal(data, &cache)
	return cache
}

// storeJSONCacheEntry read-modify-writes one entry. Failures are only logged:
// these caches are best-effort.
func storeJSONCacheEntry[V any](path, what, key string, entry V) {
	cache := loadJSONCacheMap[V](path)
	cache[key] = entry

	data, err := json.Marshal(cache)
	if err != nil {
		slog.Debug("Skipping "+what+" cache: marshal failed", "err", err)
		return
	}
	if err := datadir.EnsureDir(filepath.Dir(path)); err != nil {
		slog.Debug("Skipping "+what+" cache: cannot create cache dir", "err", err)
		return
	}
	if err := datadir.WriteSecretFile(path, data); err != nil {
		slog.Debug("Skipping "+what+" cache: write failed", "err", err)
	}
}
