// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/httprate"
	"github.com/runwisp/runwisp/apps/runwisp/internal/basepath"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server/auth"
	"github.com/runwisp/runwisp/apps/runwisp/internal/ui"
	"github.com/runwisp/runwisp/apps/runwisp/internal/update"
	"github.com/runwisp/runwisp/apps/runwisp/internal/version"
)

type contextKey string

// peerAddrContextKey holds the TCP peer address from before resolveClientIP may
// rewrite r.RemoteAddr.
const peerAddrContextKey contextKey = "peerAddr"

// proxiedContextKey holds whether a proxy relayed the request, so loopback-only
// gates can refuse an internet client behind a proxy on this host.
const proxiedContextKey contextKey = "proxied"

// secureContextKey holds auth.Service.IsSecureRequest's answer, for huma handlers,
// which have no *http.Request.
const secureContextKey contextKey = "secure"

func isSecureCtx(ctx context.Context) bool {
	v, _ := ctx.Value(secureContextKey).(bool)
	return v
}

// Any of forwardedHeaders means a proxy relayed the request, so its peer doesn't
// count as local.
var forwardedHeaders = []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Real-IP", "Forwarded", "CF-Connecting-IP"}

// maxProtectedBodySize is far more than any route's body needs, and keeps a client
// from streaming gigabytes into a handler.
const maxProtectedBodySize = 1 << 20

func maxBodySize(limit int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, limit)
			next.ServeHTTP(w, r)
		})
	}
}

// ReadOnlyMessagePrefix starts the 403 body of every read-only rejection. The API
// client matches only the prefix, so the wording can change between versions
// (before 1.9 it was "read-only session: ...").
const ReadOnlyMessagePrefix = "read-only "

const ReadOnlySessionMessage = ReadOnlyMessagePrefix + "access: this password or token can view but not change anything"

func isSafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return false
}

// authOrLocalTrusted requires a session or API token over TCP and none on the Unix
// socket. The file permissions and the peer UID check already gate the socket, so
// a password there would add no security.
//
// A bearer credential that can't be a session token is an API token guess, and only
// those count towards the apiTokens lockout. So a stale session never locks
// anyone out, and a locked-out IP keeps its sessions. CHAP login has its own
// limiter.
func authOrLocalTrusted(authSvc *auth.Service, apiTokens *failureLimiter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if IsLocalTrusted(r) || authorizeRequest(authSvc, apiTokens, w, r) {
				next.ServeHTTP(w, r)
			}
		})
	}
}

// authorizeRequest reports whether the request may proceed. When it may not, it
// has already written the 401, 403 or 429.
func authorizeRequest(authSvc *auth.Service, apiTokens *failureLimiter, w http.ResponseWriter, r *http.Request) bool {
	// The cookie can carry an API token too, so a guess counts either way.
	token := auth.TokenFromRequest(r)
	apiToken := token != "" && !auth.LooksLikeSessionToken(token)
	if apiToken && apiTokens.refuse(w, r) {
		return false
	}
	readOnly, ok := authSvc.VerifyToken(token)
	if !ok {
		http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
		if apiToken {
			apiTokens.fail(w, r)
		}
		return false
	}
	// A viewer may see everything and change nothing. Checking the method rather
	// than a list of routes means no new route can be missed.
	if readOnly && !isSafeMethod(r.Method) {
		http.Error(w, ReadOnlySessionMessage, http.StatusForbidden)
		return false
	}
	return true
}

// limitCookieAPITokenGuesses puts GET /api/auth/status under the API-token
// lockout. Its cookie may carry an API token, so the route would otherwise confirm
// guesses for free.
func (srv *Server) limitCookieAPITokenGuesses(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(auth.CookieName)
		if srv.opts.NoAuth || err != nil || c.Value == "" || auth.LooksLikeSessionToken(c.Value) {
			next.ServeHTTP(w, r)
			return
		}
		if srv.apiTokenFailures.refuse(w, r) {
			return
		}
		next.ServeHTTP(w, r)
		if _, ok := srv.auth.VerifyToken(c.Value); !ok {
			srv.apiTokenFailures.fail(w, r)
		}
	})
}

const signInBaseKey contextKey = "signInBase"

// stashSignInBase keeps the base URL a browser dialled for the login handler. Only
// requests with an Origin header count: the CLI and the remote TUI log in here too
// but never send one, and must not move the notification links to whatever address
// they dialled.
func (srv *Server) stashSignInBase(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "" {
			if base := srv.visitBaseURL(r); base != "" {
				r = r.WithContext(context.WithValue(r.Context(), signInBaseKey, base))
			}
		}
		next.ServeHTTP(w, r)
	})
}

// recordSignIn reports the base URL of a Web UI sign-in, which notification links
// use when external_url is unset.
func (srv *Server) recordSignIn(ctx context.Context) {
	if base, ok := ctx.Value(signInBaseKey).(string); ok && srv.opts.OnSignedInVisit != nil {
		srv.opts.OnSignedInVisit(base)
	}
}

// visitBaseURL returns the scheme://host[:port] the client used, or "". The scheme
// and X-Forwarded-Host count only from a trusted proxy. The result ends up in
// notification links, so anything beyond host[:port] (userinfo, path, quotes,
// markup) is refused.
func (srv *Server) visitBaseURL(r *http.Request) string {
	host := r.Host
	if fwd := r.Header.Get("X-Forwarded-Host"); fwd != "" && isFromTrustedProxy(r, srv.proxies()) {
		host, _, _ = strings.Cut(fwd, ",")
		host = strings.TrimSpace(host)
	}
	host, ok := normalizeVisitHost(host)
	if !ok {
		return ""
	}
	scheme := "http"
	if isSecureCtx(r.Context()) {
		scheme = "https"
	}
	return scheme + "://" + host + srv.basePath
}

// normalizeVisitHost validates and lowercases host[:port]: a DNS-style name, an
// IPv4 literal or a bracketed IPv6 literal without a zone, and a port of 1-65535.
func normalizeVisitHost(hostport string) (string, bool) {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		host = hostport
		if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
			host = host[1 : len(host)-1]
		}
	} else if n, perr := strconv.ParseUint(port, 10, 16); perr != nil || n == 0 {
		return "", false
	}
	if host == "" || len(host) > 253 {
		return "", false
	}
	if strings.HasPrefix(hostport, "[") {
		if !strings.Contains(host, ":") || net.ParseIP(host) == nil {
			return "", false
		}
		return strings.ToLower(hostport), true
	}
	if strings.ContainsFunc(host, notHostnameRune) {
		return "", false
	}
	return strings.ToLower(hostport), true
}

func notHostnameRune(c rune) bool {
	return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_')
}

// savePeerAddr stores the TCP peer address and whether a proxy relayed the
// request. It must run before resolveClientIP, so loopback checks can't be fooled
// by a spoofed X-Forwarded-For.
func (srv *Server) savePeerAddr(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), peerAddrContextKey, r.RemoteAddr)
		ctx = context.WithValue(ctx, proxiedContextKey, isProxiedRequest(r, srv.proxies()))
		ctx = context.WithValue(ctx, secureContextKey, srv.auth.IsSecureRequest(r))
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		// script-src and style-src are deliberately not set here. Every dashboard
		// page has a <meta> CSP with the hashes of its inline bootstrap (see
		// apps/ui/vite.config.ts). A script-src here would intersect with it and
		// break the app, as this header can't know the hashes.
		// concierge.runwisp.com receives the feedback card, only when the
		// operator presses Submit.
		w.Header().Set("Content-Security-Policy",
			"img-src 'self' data:; "+
				"connect-src 'self' ws: wss: "+update.DefaultBaseURL+"; "+
				"font-src 'self'; "+
				"object-src 'none'; "+
				"base-uri 'self'; "+
				"form-action 'self'; "+
				"frame-ancestors 'none'",
		)
		// Only over TLS. On plain HTTP it would pin a scheme the daemon doesn't
		// serve, and lock browsers out of http://localhost for a year.
		if r.TLS != nil {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

// streamHeaders keeps a reverse proxy from buffering SSE streams (paths ending in
// /stream). nginx would otherwise deliver live logs in late bursts.
func streamHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/stream") {
			w.Header().Set("X-Accel-Buffering", "no")
			w.Header().Set("Cache-Control", "no-cache")
		}
		next.ServeHTTP(w, r)
	})
}

// csrfGuard blocks state-changing browser requests from another origin.
// SameSite=Strict doesn't stop other origins of the same site, such as another
// port on localhost. With RUNWISP_AUTH=off there is no cookie to ride on, but any
// page could still fire simple requests at the daemon.
//
// It acts on what the request declares:
//   - with a session cookie, which browsers attach by themselves, it requires a
//     same-origin Origin or Referer; a missing one is refused.
//   - without one, it refuses only a foreign Origin or Sec-Fetch-Site:
//     cross-site. The CLI and curl send neither.
//
// Safe methods, the Unix socket and, with allowBearer, Bearer requests pass. With
// auth off, Authorization may be a proxy's ambient Basic auth, so it exempts
// nothing.
func csrfGuard(allowBearer bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if csrfExempt(r, allowBearer) {
				next.ServeHTTP(w, r)
				return
			}
			// Minting a launch ticket is CSRF-safe: the ticket is in the response,
			// which the same-origin policy hides from an attacker. The remote TUI
			// and CLI mint without an Origin.
			if r.URL.Path == "/api/auth/launch-ticket" {
				next.ServeHTTP(w, r)
				return
			}
			if csrfSourceRejected(r) {
				http.Error(w, "cross-origin request refused", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func csrfExempt(r *http.Request, allowBearer bool) bool {
	if isSafeMethod(r.Method) || IsLocalTrusted(r) {
		return true
	}
	if !allowBearer {
		return false
	}
	return auth.BearerToken(r.Header.Get("Authorization")) != ""
}

func csrfSourceRejected(r *http.Request) bool {
	_, cookieErr := r.Cookie(auth.CookieName)
	if cookieErr == nil {
		return !sameOriginRequest(r)
	}
	return declaredCrossOrigin(r)
}

// sameOriginRequest reports whether Origin, or else Referer, names the host:port
// the request was sent to. Browsers always send one on an unsafe method, so with
// neither it is false.
func sameOriginRequest(r *http.Request) bool {
	src := r.Header.Get("Origin")
	if src == "" {
		src = r.Header.Get("Referer")
	}
	if src == "" {
		return false
	}
	return sourceMatchesRequest(src, r)
}

// declaredCrossOrigin reports whether the request says it came from another
// origin: Sec-Fetch-Site: cross-site, or an Origin (the opaque "null" included)
// that isn't the host it was sent to.
func declaredCrossOrigin(r *http.Request) bool {
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		return true
	}
	origin := r.Header.Get("Origin")
	return origin != "" && !sourceMatchesRequest(origin, r)
}

func sourceMatchesRequest(src string, r *http.Request) bool {
	u, err := url.Parse(src)
	if err != nil || u.Host == "" || u.User != nil || u.Opaque != "" {
		return false
	}
	if !strings.EqualFold(u.Host, r.Host) {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return true
	case "http":
		// A plaintext page on the same host, perhaps injected by a network attacker,
		// must not drive a daemon reached over HTTPS. When the request doesn't look
		// secure we can't know the scheme (a TLS proxy outside trusted_proxies looks
		// like plain HTTP), so either passes.
		return r.TLS == nil && !isSecureCtx(r.Context())
	}
	return false
}

// path prefixes an application path with the configured public mount. Generated
// URLs always use it, regardless of whether the proxy kept or stripped the prefix.
func (srv *Server) path(p string) string {
	return basepath.Join(srv.basePath, p)
}

// mountBasePath strips the public prefix before routing. A proxy that strips it
// itself may forward the unprefixed path, but only from this machine or a
// configured trusted proxy; a direct public request must name the public path.
func (srv *Server) mountBasePath(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if srv.basePath == "" {
			next.ServeHTTP(w, r)
			return
		}
		escaped := r.URL.EscapedPath()
		if _, ok := basepath.Strip(srv.basePath, escaped); ok {
			u := *r.URL
			u.Path = strings.TrimPrefix(r.URL.Path, srv.basePath)
			if u.Path == "" {
				u.Path = "/"
			}
			u.RawPath = ""
			r = r.Clone(r.Context())
			r.URL = &u
			next.ServeHTTP(w, r)
			return
		}
		if !srv.acceptsUnprefixed(r) {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (srv *Server) acceptsUnprefixed(r *http.Request) bool {
	if IsLocalTrusted(r) {
		return true
	}
	if ip := net.ParseIP(hostFromAddr(r.RemoteAddr)); ip != nil && ip.IsLoopback() {
		return true
	}
	return isFromTrustedProxy(r, srv.proxies())
}

func (srv *Server) setupRoutes() error {
	// savePeerAddr MUST be first, before anything rewrites r.RemoteAddr.
	srv.router.Use(srv.savePeerAddr)
	srv.router.Use(srv.mountBasePath)
	srv.router.Use(srv.resolveClientIP)
	srv.router.Use(securityHeaders)
	srv.router.Use(streamHeaders)
	srv.router.Use(middleware.RequestLogger(slogAccessLogger{}))
	srv.router.Use(middleware.Recoverer)
	srv.router.Use(middleware.RequestID)
	// Don't add chi's middleware.RealIP. It trusts X-Forwarded-For from any
	// client, who could then rotate it to get a fresh per-IP bucket on every
	// request and bypass the auth limiters, which key off r.RemoteAddr.
	// resolveClientIP rewrites that only for a trusted proxy.

	// chi requires all global middleware to be registered before this.
	config := huma.DefaultConfig("RunWisp API", version.Version)
	// The API description is Apache-2.0, unlike the daemon, so the Apache
	// packages/* and any client may generate types from it.
	config.Info.License = &huma.License{Name: "Apache-2.0", Identifier: "Apache-2.0"}
	serverURL := fmt.Sprintf("%s://localhost:%d", srv.scheme, srv.opts.Port)
	if srv.basePath != "" {
		serverURL = srv.path("/")
	}
	config.Servers = []*huma.Server{{URL: serverURL}}
	srv.api = humachi.New(srv.router, config)

	srv.router.Get("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	})

	// With metrics_listen set, a separate server in Start() has this route.
	if srv.opts.MetricsEnabled && srv.opts.MetricsListen == "" {
		// Unauthenticated, as Prometheus exporters usually are. Operators who need
		// isolation set [daemon] metrics_listen.
		srv.router.Get("/metrics", srv.handleOpenMetrics)
	}

	// Gated on the Unix socket itself, not the auth group: an app runs handler
	// code with the daemon's trust, which neither a session token nor
	// RUNWISP_AUTH=off may grant over TCP.
	if srv.opts.Apps != nil {
		srv.router.Get("/api/local/app", func(w http.ResponseWriter, r *http.Request) {
			if !IsLocalTrusted(r) {
				http.Error(w, "app connections are only accepted on the Unix socket", http.StatusForbidden)
				return
			}
			srv.opts.Apps.ServeHTTP(w, r)
		})
	}

	// Public, since the UI calls it before it knows whether the caller is signed
	// in. Wrong API tokens in its cookie count towards the lockout.
	srv.router.Group(func(r chi.Router) {
		r.Use(srv.limitCookieAPITokenGuesses)
		srv.registerAuthStatusRoute(r)
	})
	srv.registerAuthRoutes()

	// Public, for a launcher without a password. The handler's loopback gate
	// keeps the paths local.
	srv.registerInstanceRoute()

	// A per-IP cap keeps the nonce store from being flooded.
	srv.router.Group(func(r chi.Router) {
		r.Use(httprate.LimitBy(maxChallengesPerMinute, time.Minute, func(r *http.Request) (string, error) {
			return failureKey(r), nil
		}))
		srv.registerAuthChallengeRoute(r)
	})

	// The handler throttles wrong passwords (srv.logins).
	srv.router.Group(func(r chi.Router) {
		r.Use(srv.stashSignInBase)
		srv.registerLoginRoute(r)
	})

	// Hooks: the token is the credential, checked by the handler even with
	// RUNWISP_AUTH=off. No cookie is read, so no CSRF guard is needed. The
	// limiter counts only rejected tokens.
	srv.router.Group(func(r chi.Router) {
		r.Use(maxBodySize(maxProtectedBodySize))
		r.Use(hookFailureLimiter())
		srv.registerHookRoutes(r)
	})

	// Protected routes. RUNWISP_AUTH=off skips the session gate, but the body
	// cap and the CSRF guard stay.
	srv.router.Group(func(r chi.Router) {
		r.Use(maxBodySize(maxProtectedBodySize))
		r.Use(csrfGuard(!srv.opts.NoAuth))
		if !srv.opts.NoAuth {
			r.Use(authOrLocalTrusted(srv.auth, srv.apiTokenFailures))
		}

		srv.registerProtectedHumaRoutes(r)
	})
	return ui.Mount(srv.router, srv.basePath)
}
