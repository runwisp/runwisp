// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/httprate"
)

// tokenMaxFailures rejected tokens per IP within tokenFailureWindow lock that IP
// out. Valid tokens never count, so a working caller isn't throttled. Hook tokens
// and API tokens each have their own failureLimiter.
const (
	tokenMaxFailures   = 20
	tokenFailureWindow = time.Minute
)

// failureLimiter counts rejected credentials per client IP. A locked-out IP is
// refused even with a valid credential, or the lockout wouldn't stop guessing.
// r.RemoteAddr is the client: resolveClientIP already rewrote it behind a trusted
// proxy.
type failureLimiter struct {
	rl   *httprate.RateLimiter
	what string // the credential, for the 429 body and the log line
}

func newFailureLimiter(what string) *failureLimiter {
	return &failureLimiter{rl: httprate.NewRateLimiter(tokenMaxFailures, tokenFailureWindow), what: what}
}

func failureKey(r *http.Request) string {
	return httprate.CanonicalizeIP(hostFromAddr(r.RemoteAddr))
}

// failures is the count as the counter itself sees it, rounded. OnLimit stops
// counting once the rounded rate reaches the cap, so comparing the raw rate would
// leave a band (19.5 to 20) in which every attempt is free.
func (l *failureLimiter) failures(key string) float64 {
	_, rate, err := l.rl.Status(key)
	if err != nil {
		return 0
	}
	return math.Round(rate)
}

// refuse answers 429 and returns true when r's IP is locked out.
func (l *failureLimiter) refuse(w http.ResponseWriter, r *http.Request) bool {
	if l.failures(failureKey(r)) < tokenMaxFailures {
		return false
	}
	w.Header().Set("Retry-After", strconv.Itoa(int(tokenFailureWindow.Seconds())))
	http.Error(w, "Too many failed "+l.what+" attempts", http.StatusTooManyRequests)
	return true
}

// fail counts a rejection after the response is written: OnLimit is the only
// public increment, and the headers it sets no longer matter then. Only the
// failure that locks the IP out is logged, never the credential.
func (l *failureLimiter) fail(w http.ResponseWriter, r *http.Request) {
	key := failureKey(r)
	before := l.failures(key)
	l.rl.OnLimit(w, r, key)
	if before < tokenMaxFailures && l.failures(key) >= tokenMaxFailures {
		slog.Warn("Too many failed "+l.what+" attempts; refusing this client's "+l.what+"s for a while",
			"client", key, "failures", tokenMaxFailures, "window", tokenFailureWindow)
	}
}
