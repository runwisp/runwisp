// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package notify

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/backoff"
)

// BackoffConfig controls outbound retry behavior. A zero field falls back to
// DefaultBackoff's value for it.
type BackoffConfig struct {
	InitialInterval time.Duration
	MaxInterval     time.Duration
	MaxElapsedTime  time.Duration
	Multiplier      float64
}

func DefaultBackoff() BackoffConfig {
	return BackoffConfig{
		InitialInterval: time.Second,
		MaxInterval:     time.Minute,
		MaxElapsedTime:  5 * time.Minute,
		Multiplier:      2.0,
	}
}

// orDefaults fills unset fields, so an omitted setting never means "retry
// forever".
func (c BackoffConfig) orDefaults() BackoffConfig {
	d := DefaultBackoff()
	return BackoffConfig{
		InitialInterval: cmp.Or(c.InitialInterval, d.InitialInterval),
		MaxInterval:     cmp.Or(c.MaxInterval, d.MaxInterval),
		MaxElapsedTime:  cmp.Or(c.MaxElapsedTime, d.MaxElapsedTime),
		Multiplier:      cmp.Or(c.Multiplier, d.Multiplier),
	}
}

// ParseRetryAfterHeader returns the Retry-After delay, 0 when it is absent,
// malformed or in the past.
func ParseRetryAfterHeader(h http.Header) time.Duration {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

// clampRetryAfter caps a delay the remote asked for, so a hostile or
// misconfigured endpoint can't stall a channel's worker and everything queued
// behind it.
func clampRetryAfter(d time.Duration, cfg BackoffConfig) time.Duration {
	limit := cfg.MaxInterval
	if limit <= 0 {
		limit = cfg.MaxElapsedTime
	}
	if limit > 0 && d > limit {
		return limit
	}
	return d
}

func IsPermanentHTTPStatus(code int) bool {
	return code >= 400 && code < 500 &&
		code != http.StatusRequestTimeout && code != http.StatusTooManyRequests
}

type permanentError struct{ err error }

func (e *permanentError) Error() string { return e.err.Error() }
func (e *permanentError) Unwrap() error { return e.err }

// Permanent wraps err so RetryWithBackoff gives up at once and returns err
// itself.
func Permanent(err error) error { return &permanentError{err: err} }

type retryOverrideKey struct{}

// SetNextRetryInterval makes RetryWithBackoff wait d, once, before its next
// attempt (e.g. for Retry-After). ctx is the one it passed to op. A no-op for d
// <= 0 or any other ctx.
func SetNextRetryInterval(ctx context.Context, d time.Duration) {
	if override, ok := ctx.Value(retryOverrideKey{}).(*time.Duration); ok && d > 0 {
		*override = d
	}
}

type stopRetriesKey struct{}

// withStopRetries returns a ctx under which RetryWithBackoff gives up instead
// of waiting once stop closes. The attempt in flight still finishes.
func withStopRetries(ctx context.Context, stop <-chan struct{}) context.Context {
	return context.WithValue(ctx, stopRetriesKey{}, stop)
}

// RetryWithBackoff runs op until it succeeds, returns a Permanent error, ctx
// ends, retries are stopped, or the next wait would exceed cfg.MaxElapsedTime.
// op may call SetNextRetryInterval with the ctx it gets.
func RetryWithBackoff(ctx context.Context, cfg BackoffConfig, op func(ctx context.Context) error) error {
	cfg = cfg.orDefaults()
	curve := backoff.Exponential{Initial: cfg.InitialInterval, Max: cfg.MaxInterval, Multiplier: cfg.Multiplier, Jitter: 0.5}
	stop, _ := ctx.Value(stopRetriesKey{}).(<-chan struct{}) // nil blocks forever
	var override time.Duration
	rctx := context.WithValue(ctx, retryOverrideKey{}, &override)
	start := time.Now()
	for {
		err := op(rctx)
		if err == nil {
			return nil
		}
		if perm, ok := errors.AsType[*permanentError](err); ok {
			return perm.err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		delay := curve.Next()
		if override > 0 {
			delay, override = override, 0
		}
		if time.Since(start)+delay > cfg.MaxElapsedTime {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-stop:
			return err
		case <-time.After(delay):
		}
	}
}

type redactedError struct {
	err    error
	secret string
}

// Error leaves the message alone when there is no secret (an auth-less relay):
// replacing "" would mangle it.
func (r *redactedError) Error() string {
	if r.secret == "" {
		return r.err.Error()
	}
	return strings.ReplaceAll(r.err.Error(), r.secret, "[redacted]")
}
func (r *redactedError) Unwrap() error { return r.err }

// RedactError hides secret in err's message but keeps the Unwrap chain, so
// errors.Is still sees a cancelled ctx.
func RedactError(err error, secret string) error { return &redactedError{err: err, secret: secret} }
