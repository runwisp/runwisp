// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/runwisp/runwisp/apps/runwisp/internal/basepath"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
)

// detectedURL is the Web UI base URL of the latest sign-in, used for notification
// links when external_url is unset, and persisted across restarts. Readers load
// url lock-free; only Observe takes writeMu, so the write never blocks them.
type detectedURL struct {
	db *storage.SQLiteDatabase

	url     atomic.Value // string
	writeMu sync.Mutex
}

// loadDetectedURL only logs a read failure, which costs links until the next
// sign-in.
func loadDetectedURL(ctx context.Context, db *storage.SQLiteDatabase) *detectedURL {
	d := &detectedURL{db: db}
	u, _, err := db.GetConfigValue(ctx, storage.ConfigKeyDetectedExternalURL)
	if err != nil {
		slog.Warn("Failed to load the detected Web UI address", "err", err)
	}
	d.url.Store(u)
	return d
}

// Load returns "" when no sign-in has been seen. Safe on a nil receiver.
func (d *detectedURL) Load() string {
	if d == nil {
		return ""
	}
	u, _ := d.url.Load().(string)
	return u
}

// Observe records the base URL of a sign-in. writeMu keeps concurrent sign-ins
// from persisting out of order.
func (d *detectedURL) Observe(u string) {
	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	if u == d.Load() {
		return
	}
	d.url.Store(u)
	slog.Info("Detected the Web UI address from a sign-in", "url", u)
	if err := d.db.SetConfigValue(context.Background(), storage.ConfigKeyDetectedExternalURL, u); err != nil {
		slog.Warn("Failed to persist the detected Web UI address", "err", err)
	}
}

func externalURLFor(cfg *config.Config, detected *detectedURL, basePath string) func() string {
	return func() string {
		if u := cfg.Daemon.ExternalURL; u != "" {
			return basepath.ExternalURL(u, basePath)
		}
		return basepath.ExternalURL(detected.Load(), basePath)
	}
}

func validateExternalURLBasePath(externalURL, basePath string) error {
	if externalURL == "" || basePath == "" {
		return nil
	}
	p, err := basepath.URLPath(externalURL)
	if err != nil || (p != "" && p != basePath) {
		return fmt.Errorf("daemon.external_url path must match RUNWISP_BASE_PATH %q (use the origin alone or include the same path)", basePath)
	}
	return nil
}
