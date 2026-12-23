// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/proxycidr"
)

// proxySet is the parsed [daemon] trusted_proxies list; nil trusts no proxy.
type proxySet []*net.IPNet

func (srv *Server) proxies() proxySet {
	if p := srv.trustedProxies.Load(); p != nil {
		return *p
	}
	return nil
}

// SetTrustedProxies keeps the current set on a parse error.
func (srv *Server) SetTrustedProxies(cidrs []string) error {
	p, err := parseTrustedProxies(cidrs)
	if err != nil {
		return err
	}
	srv.trustedProxies.Store(&p)
	return nil
}

// SetAPITokens applies [daemon] api_tokens and viewer_api_tokens on a reload.
func (srv *Server) SetAPITokens(operator, viewer []string) {
	srv.auth.SetAPITokens(operator, viewer)
}

func (p proxySet) contains(ip net.IP) bool {
	for _, n := range p {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// parseTrustedProxies takes CIDR ranges or bare IPs. Config validated them already,
// but a catch-all (0.0.0.0/0) from a hand-built list would let any client spoof
// X-Forwarded-For past every IP-based check, so it is refused here too.
func parseTrustedProxies(cidrs []string) (proxySet, error) {
	var set proxySet
	for _, raw := range cidrs {
		cidr, err := proxycidr.Normalize(raw)
		if err != nil {
			return nil, err
		}
		if cidr == "" {
			continue
		}
		_, ipNet, err := net.ParseCIDR(cidr)
		if err != nil {
			return nil, err
		}
		set = append(set, ipNet)
	}
	return set, nil
}

// clientIPFromForwarded returns the client behind trusted proxies, or "" when the
// header has nothing usable. It walks X-Forwarded-For from the right and takes the
// first address that isn't a trusted proxy, since whatever is left of that comes
// from the client. Private addresses count as clients: a LAN host isn't a proxy.
func clientIPFromForwarded(xff []string, trusted proxySet) string {
	var hops []string
	for _, v := range xff {
		hops = append(hops, strings.Split(v, ",")...)
	}
	for i := len(hops) - 1; i >= 0; i-- {
		hop := strings.TrimSpace(hops[i])
		ip := net.ParseIP(hop)
		if ip == nil {
			return "" // a malformed hop is untrustworthy: fall back to the peer
		}
		if !trusted.contains(ip) || i == 0 {
			return ip.String()
		}
	}
	return ""
}

type clientIPKey struct{}

// resolveClientIP rewrites r.RemoteAddr to the real client when the TCP peer is a
// trusted proxy, and ignores the headers otherwise. savePeerAddr has already
// stored the raw peer for the checks that must not trust a header.
func (srv *Server) resolveClientIP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if trusted := srv.proxies(); isFromTrustedProxy(r, trusted) {
			if ip := clientIPFromForwarded(r.Header.Values("X-Forwarded-For"), trusted); ip != "" {
				_, port, _ := net.SplitHostPort(r.RemoteAddr)
				r.RemoteAddr = net.JoinHostPort(ip, port)
			}
		} else if hasForwardedHeader(r) {
			srv.proxyWarn.Do(func() {
				peer := hostFromAddr(r.RemoteAddr)
				slog.Warn("Request has proxy headers but its peer is not in trusted_proxies. "+
					"If RunWisp is behind a reverse proxy, every client shares the proxy's address "+
					"for login throttling and logs. Add the proxy to [daemon] trusted_proxies.",
					"peer", peer)
				srv.announceUntrustedProxy(context.WithoutCancel(r.Context()), peer)
			})
		}
		ctx := context.WithValue(r.Context(), clientIPKey{}, hostFromAddr(r.RemoteAddr))
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// isProxiedRequest reports whether the request looks relayed: it carries a hop
// header, or its peer is a trusted proxy.
//
// A loopback peer doesn't prove a local client, since nginx, Caddy or a Cloudflare
// Tunnel on this host forwards internet requests from loopback. Gates for local
// processes must therefore refuse proxied requests too.
//
// The headers are a heuristic: a bare `proxy_pass` sends none, but every common
// proxy sets at least one, and the local launcher probe sets none.
func isProxiedRequest(r *http.Request, trusted proxySet) bool {
	return hasForwardedHeader(r) || isFromTrustedProxy(r, trusted)
}

func hasForwardedHeader(r *http.Request) bool {
	return slices.ContainsFunc(forwardedHeaders, func(h string) bool { return r.Header.Get(h) != "" })
}

// isFromTrustedProxy uses the peer address savePeerAddr stored, so a header can't
// fake a trusted proxy.
func isFromTrustedProxy(r *http.Request, trusted proxySet) bool {
	if len(trusted) == 0 {
		return false
	}
	addr := r.RemoteAddr
	if peer, ok := r.Context().Value(peerAddrContextKey).(string); ok {
		addr = peer
	}
	ip := net.ParseIP(hostFromAddr(addr))
	return ip != nil && trusted.contains(ip)
}
