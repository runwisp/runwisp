// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"context"
	"errors"
	"net/http"
	"sync"

	"github.com/danielgtaylor/huma/v2"
)

// A browser tab holds one app stream and at times a log tail, so these leave room
// for several tabs.
const (
	maxConcurrentStreams = 128
	maxStreamsPerIP      = 16
)

// streamLimiter keeps one client from using up the daemon's file descriptors and
// goroutines with open streams.
type streamLimiter struct {
	maxGlobal int
	maxPerIP  int

	mu    sync.Mutex
	total int
	perIP map[string]int
}

func newStreamLimiter(maxGlobal, maxPerIP int) *streamLimiter {
	return &streamLimiter{
		maxGlobal: maxGlobal,
		maxPerIP:  maxPerIP,
		perIP:     make(map[string]int),
	}
}

// acquire reserves a stream slot; the caller must call release when ok. Unix
// socket conns are exempt from the per-IP cap: they have no peer address, so all
// local clients would share one bucket.
func (l *streamLimiter) acquire(ctx context.Context) (release func(), ok bool) {
	ip := clientIPFromCtx(ctx)
	exempt := IsLocalTrustedCtx(ctx)

	l.mu.Lock()
	defer l.mu.Unlock()

	if l.total >= l.maxGlobal {
		return nil, false
	}
	if !exempt && l.perIP[ip] >= l.maxPerIP {
		return nil, false
	}

	l.total++
	if !exempt {
		l.perIP[ip]++
	}

	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.total--
		if exempt {
			return
		}
		if l.perIP[ip] <= 1 {
			delete(l.perIP, ip)
		} else {
			l.perIP[ip]--
		}
	}, true
}

// clientIPFromCtx returns the IP resolveClientIP found, which a client can't
// rotate to dodge a per-IP limit.
func clientIPFromCtx(ctx context.Context) string {
	ip, _ := ctx.Value(clientIPKey{}).(string)
	return ip
}

// streamGate must sit on every SSE route. huma sends the 200 before the stream
// callback runs, so a refusal has to come earlier: 503 past the stream cap, then
// the route's own check. The slot is held until the stream ends.
func (srv *Server) streamGate(api huma.API, check func(huma.Context) huma.StatusError) huma.Middlewares {
	return huma.Middlewares{func(hctx huma.Context, next func(huma.Context)) {
		release, ok := srv.streams.acquire(hctx.Context())
		if !ok {
			_ = huma.WriteErr(api, hctx, http.StatusServiceUnavailable, "Too many open streams; close some and retry")
			return
		}
		defer release()
		if check != nil {
			if err := check(hctx); err != nil {
				_ = huma.WriteErr(api, hctx, err.GetStatus(), err.Error())
				return
			}
		}
		next(hctx)
	}}
}

// requireStreamableRun answers 404 for an unknown run. A malformed ID is left to
// huma's validation.
func (srv *Server) requireStreamableRun(hctx huma.Context) huma.StatusError {
	ctx := hctx.Context()
	_, err := srv.getRunByID(ctx, hctx.Param("runId"))
	if err == nil || errors.Is(err, errInvalidRunID) {
		return nil
	}
	return mapDomainError(ctx, err, "Failed to load run")
}
