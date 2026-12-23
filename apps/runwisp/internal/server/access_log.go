// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5/middleware"
)

// slogAccessLogger routes chi's access lines through slog. Requests below 500 log
// at DEBUG, so polling and SSE stay silent by default; 5xx logs at WARN.
type slogAccessLogger struct{}

// NewLogEntry copies the fields up front, since r may change before Write.
func (slogAccessLogger) NewLogEntry(r *http.Request) middleware.LogEntry {
	return &slogAccessEntry{
		ctx:    r.Context(),
		method: r.Method,
		// Path only, never RequestURI: the query can carry a credential, such as
		// /api/auth/launch-ticket?ticket=…, and the log can be streamed over the
		// API.
		path:   r.URL.Path,
		remote: r.RemoteAddr,
	}
}

type slogAccessEntry struct {
	ctx    context.Context
	method string
	path   string
	remote string
}

// Write ignores chi's `extra`, which no route uses.
func (e *slogAccessEntry) Write(status, bytes int, _ http.Header, elapsed time.Duration, _ interface{}) {
	level := slog.LevelDebug
	if status >= http.StatusInternalServerError {
		level = slog.LevelWarn
	}
	slog.Log(e.ctx, level, "http",
		"method", e.method,
		"path", e.path,
		"status", status,
		"dur", elapsed.Round(time.Microsecond),
		"bytes", bytes,
		"remote", e.remote,
	)
}

// Panic logs at ERROR. chi's Recoverer still sends the 500.
func (e *slogAccessEntry) Panic(v interface{}, _ []byte) {
	slog.Log(e.ctx, slog.LevelError, "http panic",
		"method", e.method,
		"path", e.path,
		"remote", e.remote,
		"err", v,
	)
}
