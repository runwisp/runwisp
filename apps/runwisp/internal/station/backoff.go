// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/backoff"
)

const (
	reconnectBaseDelay      = 500 * time.Millisecond
	reconnectMaxDelay       = 30 * time.Second
	reconnectMultiplier     = 2.0
	reconnectJitterFraction = 0.20
	// minStableSessionDuration is how long a session must last to reset the
	// reconnect backoff. A shorter one is a flap, so the backoff keeps growing.
	minStableSessionDuration = reconnectMaxDelay
)

func newTasksSyncBackoff() *backoff.Exponential {
	return &backoff.Exponential{
		Initial:    time.Second,
		Max:        30 * time.Second,
		Multiplier: 2,
		Jitter:     reconnectJitterFraction,
	}
}

// newReconnectBackoff never gives up while the daemon runs.
func newReconnectBackoff() *backoff.Exponential {
	return &backoff.Exponential{
		Initial:    reconnectBaseDelay,
		Max:        reconnectMaxDelay,
		Multiplier: reconnectMultiplier,
		Jitter:     reconnectJitterFraction,
	}
}
