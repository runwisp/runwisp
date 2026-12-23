// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"time"

	"log/slog"

	"github.com/runwisp/runwisp/apps/runwisp/internal/netguard"
)

// DebugAddrEnv opts into the pprof server, e.g. RUNWISP_DEBUG_ADDR=127.0.0.1:6060.
const DebugAddrEnv = "RUNWISP_DEBUG_ADDR"

// debugServer is an opt-in, loopback-only pprof endpoint. It must not ride on the
// REST server: profiles expose process memory, and that surface is untrusted.
type debugServer struct {
	srv  *http.Server
	addr string // actual bound address (host:port), resolved after Listen
}

// startDebugServer returns nil when the env var is unset. A non-loopback address
// is refused with a warning.
func startDebugServer() *debugServer {
	addr, ok := os.LookupEnv(DebugAddrEnv)
	if !ok || addr == "" {
		return nil
	}
	if !isLoopbackAddr(addr) {
		slog.Warn("ignoring "+DebugAddrEnv+": only loopback addresses may serve the pprof endpoint", "addr", addr)
		return nil
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		slog.Warn("failed to start pprof debug server", "addr", addr, "err", err)
		return nil
	}

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			slog.Warn("pprof debug server stopped", "err", serveErr)
		}
	}()
	slog.Warn("pprof debug server enabled — exposes process memory; loopback only", "addr", ln.Addr().String())
	return &debugServer{srv: srv, addr: ln.Addr().String()}
}

// Close is safe on a nil receiver, for when the server was never started.
func (d *debugServer) Close() {
	if d == nil || d.srv == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := d.srv.Shutdown(ctx); err != nil {
		slog.Debug("pprof debug server shutdown error", "err", err)
	}
}

// isLoopbackAddr rejects an empty host, which binds all interfaces.
func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	return err == nil && netguard.IsLoopbackHost(host)
}
