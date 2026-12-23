// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"time"

	"log/slog"

	"github.com/runwisp/runwisp/apps/runwisp/internal/crashguard"
)

// startTicker calls onTick every interval until ctx is cancelled, then logs
// stopMsg.
func startTicker(ctx context.Context, interval time.Duration, stopMsg string, onTick func(context.Context)) {
	go func() {
		defer crashguard.Guard()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				onTick(ctx)
			case <-ctx.Done():
				slog.Debug(stopMsg)
				return
			}
		}
	}()
}
