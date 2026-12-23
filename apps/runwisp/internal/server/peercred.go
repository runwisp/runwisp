// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"context"
	"net"
	"net/http"

	"log/slog"
)

// localTrustedKey tags conns from the Unix listener whose peer UID was verified to
// be the daemon's own.
type localTrustedKey struct{}

// IsLocalTrusted reports whether r came over the Unix socket from the daemon's own
// UID. Only that skips the session token; loopback TCP needs one.
func IsLocalTrusted(r *http.Request) bool {
	return IsLocalTrustedCtx(r.Context())
}

// IsLocalTrustedCtx is for huma handlers. Only this package can construct
// localTrustedKey, so nothing else can forge the flag.
func IsLocalTrustedCtx(ctx context.Context) bool {
	v, _ := ctx.Value(localTrustedKey{}).(bool)
	return v
}

// isLocalCtx reports whether the request came from this machine: over the Unix
// socket, or from a loopback peer that no proxy relayed. It uses the address
// savePeerAddr stored, so a spoofed X-Forwarded-For can't fake loopback.
//
// The proxied check is essential: behind a reverse proxy on the same host every
// internet request has a loopback peer, and the paths this gates must never reach
// the network.
func isLocalCtx(ctx context.Context) bool {
	if IsLocalTrustedCtx(ctx) {
		return true
	}
	if proxied, _ := ctx.Value(proxiedContextKey).(bool); proxied {
		return false
	}
	addr, _ := ctx.Value(peerAddrContextKey).(string)
	ip := net.ParseIP(hostFromAddr(addr))
	return ip != nil && ip.IsLoopback()
}

// hostFromAddr returns addr unchanged when it isn't "host:port".
func hostFromAddr(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	return host
}

// peercredListener closes conns whose peer UID isn't selfUID, before ConnContext
// can tag them as local-trusted. So a wrong mode on the socket file can't leak the
// bypass.
type peercredListener struct {
	net.Listener
	selfUID uint32
}

func (l *peercredListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		uc, ok := c.(*net.UnixConn)
		if !ok {
			slog.Warn("non-unix conn on unix listener; closing", "addr", c.RemoteAddr())
			_ = c.Close()
			continue
		}
		uid, err := peerUID(uc)
		if err != nil {
			slog.Warn("PEERCRED lookup failed; closing socket conn", "err", err)
			_ = c.Close()
			continue
		}
		if uid != l.selfUID {
			slog.Warn("rejected unix socket conn from foreign uid", "peer_uid", uid, "self_uid", l.selfUID)
			_ = c.Close()
			continue
		}
		return c, nil
	}
}
