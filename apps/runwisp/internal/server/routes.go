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
	"github.com/runwisp/runwisp/apps/runwisp/internal/server/auth"
	"github.com/runwisp/runwisp/apps/runwisp/internal/ui"
	"github.com/runwisp/runwisp/apps/runwisp/internal/update"
	"github.com/runwisp/runwisp/apps/runwisp/internal/version"
)

type contextKey string

// peerAddrContextKey stores the original TCP peer address before the
// client-IP middleware can overwrite r.RemoteAddr from headers.
const peerAddrContextKey contextKey = "peerAddr"

// proxiedContextKey stores whether the request reached the daemon through a
// proxy, so that loopback-only gates can refuse a request whose loopback peer is
// just a same-host reverse proxy relaying an internet client.
const proxiedContextKey contextKey = "proxied"

// secureContextKey stores whether savePeerAddr judged this request to have
// arrived over a secure channel (direct TLS, or X-Forwarded-Proto: https from
// a trusted proxy — see auth.Service.IsSecureRequest). Huma auth handlers
// read it via isSecureCtx since they receive a context.Context, not a
// *http.Request, and so cannot inspect r.TLS themselves.
const secureContextKey contextKey = "secure"

func isSecureCtx(ctx context.Context) bool {
	v, _ := ctx.Value(secureContextKey).(bool)
	return v
}

// forwardedHeaders are the hop headers whose presence means "someone relayed
// this". Any one of them disqualifies a peer from counting as local.
var forwardedHeaders = []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Real-IP", "Forwarded", "CF-Connecting-IP"}

// maxProtectedBodySize bounds request bodies on authenticated routes.
// All currently-defined endpoints take parameters in the URL path only;
// 1 MiB is a generous ceiling that keeps a misbehaving (or malicious) client
// from streaming gigabytes into a handler that doesn't actually read the body.
const maxProtectedBodySize = 1 << 20

// maxBodySize wraps the request body in http.MaxBytesReader so handlers that
// happen to call io.Copy / json.Decode see EOF after the limit.
func maxBodySize(limit int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, limit)
			next.ServeHTTP(w, r)
		})
	}
}

// ReadOnlyMessagePrefix starts the 403 body of every read-only rejection. The
// API client matches the prefix, not the whole body, so the wording can change
// without a CLI or TUI on another version losing track of it (daemons before
// 1.9 said "read-only session: ...").
const ReadOnlyMessagePrefix = "read-only "

// ReadOnlySessionMessage is the 403 body a viewer session gets on any write.
const ReadOnlySessionMessage = ReadOnlyMessagePrefix + "access: this password or token can view but not change anything"

// isSafeMethod reports whether method cannot change daemon state.
func isSafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return false
}

// authOrLocalTrusted requires a valid session token on TCP requests and
// skips the check for requests delivered on the Unix socket. Filesystem
// permissions (0600 socket + 0700 datadir) and SO_PEERCRED at accept time
// already gated socket access; running CHAP on top would add no security and
// would force the local CLI/TUI to keep a password around just to talk to the
// daemon that owns its data dir.
//
// A bearer credential that can't be a session token can only be an API token
// guess (config refuses API tokens shaped like a session token), so only those
// count toward the apiTokens lockout. An expired browser cookie or a remote
// CLI's stale session token never does, and a locked-out IP keeps its cookie
// sessions and session tokens; CHAP login has its own limiter.
func authOrLocalTrusted(authSvc *auth.Service, apiTokens *failureLimiter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if IsLocalTrusted(r) || authorizeRequest(authSvc, apiTokens, w, r) {
				next.ServeHTTP(w, r)
			}
		})
	}
}

// authorizeRequest checks the request's session or API token and reports
// whether it may proceed. When it may not, it has already written the 401,
// 403 or 429.
func authorizeRequest(authSvc *auth.Service, apiTokens *failureLimiter, w http.ResponseWriter, r *http.Request) bool {
	// The cookie can carry an API token too (VerifyToken accepts it), so a
	// guess counts whichever way it arrives.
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
	// A viewer session may look at everything and change nothing, so the
	// check is the method, not a per-route list a new route could miss.
	if readOnly && !isSafeMethod(r.Method) {
		http.Error(w, ReadOnlySessionMessage, http.StatusForbidden)
		return false
	}
	return true
}

// limitCookieAPITokenGuesses puts a public route that checks the session cookie
// (GET /api/auth/status) under the same API-token lockout as the protected
// routes. The cookie may carry an API token, so without it the route would
// confirm API token guesses for free.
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

// signInBaseKey carries a browser auth request's Web UI base URL from
// stashSignInBase to the login handler, which only sees the request context.
const signInBaseKey contextKey = "signInBase"

// stashSignInBase puts the base URL a browser dialled into the request context
// when it is well-formed. Only requests with an Origin header qualify: the
// password login is shared with `--url` CLI calls and the remote TUI, whose Go
// client never sends one, while a browser always does on a fetch POST. Those
// clients must not move the link base to whatever address they dialled (often
// localhost). Mounted on the rate-limited auth group only, so ordinary API
// traffic never pays for it.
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

// recordSignIn reports a successful Web UI sign-in's base URL so notification
// links can point there when external_url is unset.
func (srv *Server) recordSignIn(ctx context.Context) {
	if base, ok := ctx.Value(signInBaseKey).(string); ok && srv.opts.OnSignedInVisit != nil {
		srv.opts.OnSignedInVisit(base)
	}
}

// visitBaseURL returns the scheme://host[:port] a client used to reach the
// daemon, or "" when that host is not a plain hostname or IP literal. The
// scheme and X-Forwarded-Host are only taken from a trusted proxy; anyone else
// gets the raw Host header, which is what their browser dialled. The result
// ends up in notification links, so anything beyond host[:port] (userinfo,
// path, query, quotes, markup) is refused.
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
	return scheme + "://" + host
}

// normalizeVisitHost validates host[:port] and lowercases it. The host must be
// a DNS-style name (letters, digits, '-', '.', '_'), an IPv4 literal, or a
// bracketed IPv6 literal without a zone; a port, if present, is 1-65535.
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

// savePeerAddr captures the original TCP peer address into context, along with
// whether the request was relayed by a proxy. Must be registered before the
// client-IP middleware so that security-critical loopback checks
// (isLocalCtx) use the real connection address instead of the
// potentially-spoofed X-Real-IP / X-Forwarded-For value.
func (srv *Server) savePeerAddr(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), peerAddrContextKey, r.RemoteAddr)
		ctx = context.WithValue(ctx, proxiedContextKey, isProxiedRequest(r, srv.proxies()))
		ctx = context.WithValue(ctx, secureContextKey, srv.auth.IsSecureRequest(r))
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// securityHeaders adds standard security headers to every response.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		// CSP: script-src and style-src are intentionally NOT set here. The Svelte
		// dashboard ships a per-page <meta> CSP (hash mode — see apps/ui/vite.config.ts)
		// that pins script-src to 'self' plus the hashes of SvelteKit's own inline
		// bootstrap, so no 'unsafe-inline' for scripts is needed and an injected
		// inline <script> in the page body cannot execute. Setting script-src in
		// this header too would intersect with the meta and break the app (the
		// header can't carry the per-build hashes). This header covers everything
		// else and applies to non-HTML responses (JSON/SSE) that carry no meta.
		// concierge.runwisp.com is the Web UI feedback card's endpoint; the
		// browser only calls it when the operator presses Submit.
		w.Header().Set("Content-Security-Policy",
			"img-src 'self' data:; "+
				"connect-src 'self' ws: wss: "+update.DefaultBaseURL+"; "+
				"font-src 'self'; "+
				"object-src 'none'; "+
				"base-uri 'self'; "+
				"form-action 'self'; "+
				"frame-ancestors 'none'",
		)
		// HSTS only over TLS: sending it on a plain-HTTP response would pin a
		// scheme the daemon isn't serving (and a loopback dev daemon would brick
		// http://localhost in the browser for a year).
		if r.TLS != nil {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

// streamHeaders stops a reverse proxy from buffering the SSE streams (every
// one ends in /stream). nginx holds a proxied response until its buffer fills
// unless told otherwise, so live logs would arrive in one late burst.
func streamHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/stream") {
			w.Header().Set("X-Accel-Buffering", "no")
			w.Header().Set("Cache-Control", "no-cache")
		}
		next.ServeHTTP(w, r)
	})
}

// csrfGuard blocks cross-origin state-changing browser requests. SameSite=Strict
// already stops classic cross-*site* requests, but not cross-*origin* ones from
// the same site — another port on localhost, or a compromised sibling subdomain
// — so a same-site page could otherwise POST /api/tasks/{name}/run using the
// victim's cookie. With RUNWISP_AUTH=off there is no cookie to ride on, but a
// cross-site page can still fire body-less simple requests at the daemon, so a
// request that declares a foreign origin is refused whether or not it carries
// a session cookie.
//
// Browsers always send Origin (or Sec-Fetch-Site) on cross-origin unsafe
// requests, so the guard acts on what the request declares:
//   - a session cookie requires a same-origin Origin/Referer, since the cookie is
//     attached automatically and a missing source is itself suspicious;
//   - without one, a request is refused only when its Origin names another
//     host or Sec-Fetch-Site says cross-site. Headless clients (CLI, curl,
//     apiclient) send neither and keep working under RUNWISP_AUTH=off.
//
// It is inert for safe methods (GET/HEAD/OPTIONS), local-trusted requests on
// the Unix socket (CLI/TUI), and explicit Bearer requests when session auth
// is enabled. In auth-off mode, Authorization may be ambient proxy/basic auth, so
// it does not exempt a browser request. Headless clients without browser source
// headers keep working in either mode.
func csrfGuard(allowBearer bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if csrfExempt(r, allowBearer) {
				next.ServeHTTP(w, r)
				return
			}
			// Launch-ticket mint is CSRF-safe on its own: its only effect is
			// returning a short-lived ticket in the response body, which the
			// browser's same-origin policy stops a cross-origin attacker from
			// reading. The remote-TUI/CLI hand-off mints it without a browser Origin.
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

// sameOriginRequest reports whether the request's Origin (or, as a fallback,
// Referer) names the same host:port the request was sent to. A state-changing
// browser request always carries one of the two; their absence on a
// cookie-authenticated unsafe method is itself suspicious and is refused.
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

// declaredCrossOrigin reports whether the request itself says it came from
// another origin: Sec-Fetch-Site: cross-site, or an Origin (including the
// opaque "null") that doesn't name the host it was sent to. A request with
// neither header is not a browser cross-origin request.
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
		// A plaintext page on the same host (e.g. script injected by a network
		// attacker) must not drive a daemon that is reached over HTTPS. When the
		// request does not look secure the scheme is unknowable (a TLS proxy
		// outside trusted_proxies looks like plain HTTP), so either one passes.
		return r.TLS == nil && !isSecureCtx(r.Context())
	}
	return false
}

func (srv *Server) setupRoutes() error {
	// savePeerAddr MUST be first: captures the raw TCP peer address before the
	// client-IP middleware can overwrite r.RemoteAddr.
	srv.router.Use(srv.savePeerAddr)
	srv.router.Use(srv.resolveClientIP)
	srv.router.Use(securityHeaders)
	srv.router.Use(streamHeaders)
	srv.router.Use(middleware.RequestLogger(slogAccessLogger{}))
	srv.router.Use(middleware.Recoverer)
	srv.router.Use(middleware.RequestID)
	// NOTE: we deliberately do NOT use chi's middleware.RealIP. It trusts
	// X-Forwarded-For / X-Real-IP / True-Client-IP from *any* client, which
	// would let a remote attacker rotate those headers to mint a fresh
	// per-IP bucket on every request and bypass the auth rate limiter
	// (the auth limiters below key off r.RemoteAddr). resolveClientIP above
	// rewrites r.RemoteAddr from XFF only when the immediate peer is in the
	// operator's trusted-proxy set, and then takes the rightmost hop that is not
	// itself a trusted proxy, so a client cannot choose its own bucket. Do not
	// re-add middleware.RealIP.

	// Create huma API after all global middleware is registered (chi requirement)
	config := huma.DefaultConfig("RunWisp API", version.Version)
	// The API description is Apache-2.0, unlike the daemon, so the Apache
	// packages/* (and any client) may generate types from it.
	config.Info.License = &huma.License{Name: "Apache-2.0", Identifier: "Apache-2.0"}
	config.Servers = []*huma.Server{{URL: fmt.Sprintf("%s://localhost:%d", srv.scheme, srv.opts.Port)}}
	srv.api = humachi.New(srv.router, config)

	// Health check (raw chi — trivial, no benefit from huma)
	srv.router.Get("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	})

	// OpenMetrics scrape endpoint. Off by default; when enabled without a
	// dedicated [daemon] metrics_listen it mounts here, parallel to /health.
	// A non-empty metrics_listen routes scrapes to a separate http.Server
	// stood up in Start(), so we deliberately do NOT mount on the main mux.
	if srv.opts.MetricsEnabled && srv.opts.MetricsListen == "" {
		// Unauthenticated, per the Prometheus exposition convention (node_exporter,
		// etcd, cAdvisor et al. all serve /metrics without auth). Operators who
		// need isolation bind a dedicated [daemon] metrics_listen (etcd's
		// --listen-metrics-urls model) or front it with a reverse proxy.
		srv.router.Get("/metrics", srv.handleOpenMetrics)
	}

	// App connections. Gated on the Unix socket itself, not the auth group: an
	// app runs handler code with the daemon's trust, which neither a JWT nor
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

	// Public auth status endpoint, outside the protected group (the UI calls it
	// before it knows whether the caller is authenticated). Wrong API tokens in
	// its cookie count toward the protected routes' lockout.
	srv.router.Group(func(r chi.Router) {
		r.Use(srv.limitCookieAPITokenGuesses)
		srv.registerAuthStatusRoute(r)
	})
	srv.registerAuthRoutes()

	// Public identity endpoint. Outside the authOrLocalTrusted group so a
	// password-less launcher can query it on a port conflict; the handler's own
	// loopback gate keeps its datadir/config/socket paths local-only.
	srv.registerInstanceRoute()

	// Challenge: a plain per-IP request cap against nonce-store flooding.
	srv.router.Group(func(r chi.Router) {
		r.Use(httprate.LimitBy(maxChallengesPerMinute, time.Minute, func(r *http.Request) (string, error) {
			return failureKey(r), nil
		}))
		srv.registerAuthChallengeRoute(r)
	})

	// Login: wrong passwords are throttled per IP by the handler (srv.logins).
	srv.router.Group(func(r chi.Router) {
		r.Use(srv.stashSignInBase)
		srv.registerLoginRoute(r)
	})

	// Hooks: /api/hooks/<session route>, authenticated by the unit's
	// hook_tokens. Outside the protected group: the token is the credential,
	// checked by the handler (also with RUNWISP_AUTH=off). No cookie is read,
	// so no CSRF guard is needed. The limiter counts rejected tokens only,
	// never successful calls.
	srv.router.Group(func(r chi.Router) {
		r.Use(maxBodySize(maxProtectedBodySize))
		r.Use(hookFailureLimiter())
		srv.registerHookRoutes(r)
	})

	// Protected routes. With RUNWISP_AUTH=off the session gate is skipped entirely
	// — an explicit operator opt-in, warned about loudly at startup — but the
	// body-size cap stays in place.
	srv.router.Group(func(r chi.Router) {
		r.Use(maxBodySize(maxProtectedBodySize))
		r.Use(csrfGuard(!srv.opts.NoAuth))
		if !srv.opts.NoAuth {
			r.Use(authOrLocalTrusted(srv.auth, srv.apiTokenFailures))
		}

		// Huma operations (registered on the chi sub-router group)
		srv.registerProtectedHumaRoutes(r)
	})
	return ui.Mount(srv.router)
}
