// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package afterfunc is the injectable timer seam shared by components that
// arm cancellable one-shot timers (the jitter gate, notification coalescing).
package afterfunc

import "time"

type Stopper interface {
	Stop() bool
}

type Func func(d time.Duration, fn func()) Stopper

func Real(d time.Duration, fn func()) Stopper { return time.AfterFunc(d, fn) }
