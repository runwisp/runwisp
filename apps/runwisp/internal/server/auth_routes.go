// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/httprate"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server/auth"
)

// This file adapts internal/server/auth to HTTP.

// registerAuthStatusRoute's r carries limitCookieAPITokenGuesses, since the cookie
// it checks may hold an API token.
func (srv *Server) registerAuthStatusRoute(r chi.Router) {
	huma.Register(srv.subAPI(r), op("getAuthStatus", http.MethodGet, "/api/auth/status", "Check whether the caller is authenticated", "Auth"), srv.humaAuthStatus)
}

// registerAuthRoutes registers the public auth routes that need no limiter. A
// launch ticket can't be guessed: it has about 256 bits, and only an authenticated
// session can mint one.
func (srv *Server) registerAuthRoutes() {
	huma.Register(srv.api, huma.Operation{
		OperationID: "redeemLaunchTicket",
		Method:      http.MethodGet,
		Path:        "/api/auth/launch-ticket",
		Summary:     "Redeem a single-use launch ticket and start a browser session",
		Description: "Consumes the ticket, sets the session cookie, and redirects (303) to the " +
			"`redirect` query parameter (a same-origin path; defaults to \"/\", and falls back to " +
			"\"/\" if the value is unsafe).",
		Tags: []string{"Auth"},
	}, srv.humaRedeemLaunchTicket)
}

func (srv *Server) humaAuthStatus(_ context.Context, input *AuthStatusInput) (*AuthStatusOutput, error) {
	// With RUNWISP_AUTH=off the UI reads authRequired=false and skips the login.
	readOnly, ok := srv.auth.VerifyToken(input.Token)
	return &AuthStatusOutput{Body: AuthStatusBody{
		AuthRequired:  !srv.opts.NoAuth,
		Authenticated: srv.opts.NoAuth || ok,
		ReadOnly:      ok && readOnly,
	}}, nil
}

// subAPI returns a huma API on r, a sub-router with its own middleware, that
// shares the main OpenAPI document.
func (srv *Server) subAPI(r chi.Router) huma.API {
	cfg := huma.DefaultConfig("", "")
	cfg.OpenAPI = srv.api.OpenAPI()
	return humachi.New(r, cfg)
}

// registerAuthChallengeRoute's r carries a per-IP request cap.
func (srv *Server) registerAuthChallengeRoute(r chi.Router) {
	huma.Register(srv.subAPI(r), op("getAuthChallenge", http.MethodGet, "/api/auth/challenge", "Mint a single-use CHAP challenge nonce", "Auth"), srv.humaAuthChallenge)
}

// registerLoginRoute's r carries stashSignInBase.
func (srv *Server) registerLoginRoute(r chi.Router) {
	huma.Register(srv.subAPI(r), huma.Operation{
		OperationID: "login",
		Method:      http.MethodPost,
		Path:        "/api/auth/login",
		Summary:     "Exchange a signed CHAP challenge response for a session",
		Description: "The first few wrong passwords from a client cost nothing; after that " +
			"each one doubles the wait before the next try, up to 90 seconds. Trying too soon " +
			"gets 429 with `Retry-After`. A successful operator login clears the count and sets " +
			"the `runwisp_device` cookie; logins carrying it are counted per browser instead of per " +
			"IP and never wait behind logins from other clients. While the daemon is busy " +
			"checking other logins, the request waits up to 10 seconds, then gets 503 with " +
			"`Retry-After`.",
		Tags:         []string{"Auth"},
		MaxBodyBytes: auth.MaxRequestBodySize,
		Errors:       []int{http.StatusTooManyRequests, http.StatusServiceUnavailable},
	}, srv.humaLogin)
}

// humaAuthChallenge mints a nonce. The route's per-IP cap keeps the nonce store
// from being flooded.
func (srv *Server) humaAuthChallenge(_ context.Context, _ *struct{}) (*AuthChallengeOutput, error) {
	nonce, err := srv.auth.IssueChallenge()
	if err != nil {
		return nil, huma.Error500InternalServerError("Failed to generate challenge", err)
	}
	return &AuthChallengeOutput{Body: AuthChallengeBody{Nonce: nonce}}, nil
}

func (srv *Server) humaLogin(ctx context.Context, input *AuthLoginInput) (*AuthLoginOutput, error) {
	client := httprate.CanonicalizeIP(clientIPFromCtx(ctx))
	deviceID, knownDevice := srv.auth.DeviceID(input.Device)
	if knownDevice {
		client = "device:" + deviceID
	}
	done, retryAfter := srv.logins.acquire(client)
	if done == nil {
		secs := strconv.Itoa(int(math.Ceil(retryAfter.Seconds())))
		return nil, huma.ErrorWithHeaders(
			huma.NewError(http.StatusTooManyRequests, "Too many wrong passwords, try again in "+secs+"s"),
			http.Header{"Retry-After": {secs}},
		)
	}
	release := srv.logins.checkSlot(ctx, knownDevice)
	if release == nil {
		done(loginUnchecked)
		return nil, huma.ErrorWithHeaders(
			huma.Error503ServiceUnavailable("Too many logins in progress, try again shortly"),
			http.Header{"Retry-After": {"5"}},
		)
	}
	defer release()
	token, readOnly, err := srv.auth.Login(input.Body.Nonce, input.Body.Response)
	if errors.Is(err, auth.ErrInvalidNonce) {
		done(loginUnchecked)
		return nil, huma.Error401Unauthorized("Invalid or expired challenge")
	}
	if err != nil {
		done(loginWrongPassword)
		return nil, huma.Error401Unauthorized("Invalid password")
	}
	secure := isSecureCtx(ctx)
	cookies := []http.Cookie{srv.auth.BuildAuthCookie(token, auth.SessionDuration, secure)}
	if readOnly {
		// A viewer login neither resets the count nor earns a device cookie: either
		// would give a viewer fresh guesses at the operator password.
		done(loginViewer)
	} else {
		done(loginSucceeded)
		// Operator only: the base URL is a daemon-wide setting, which a read-only
		// session must not change.
		srv.recordSignIn(ctx)
		cookies = append(cookies, srv.auth.BuildDeviceCookie(srv.auth.IssueDeviceToken(), secure))
	}
	cookies = append(cookies, srv.auth.LegacyCookies(secure)...)
	return &AuthLoginOutput{
		SetCookie: cookies,
		Body:      AuthLoginBody{Token: token, ReadOnly: readOnly},
	}, nil
}

// registerCreateLaunchTicketRoute must go on the protected group, which is the
// mint gate (see humaCreateLaunchTicket).
func (srv *Server) registerCreateLaunchTicketRoute(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "createLaunchTicket",
		Method:      http.MethodPost,
		Path:        "/api/auth/launch-ticket",
		Summary:     "Mint a single-use launch ticket",
		Description: "The ticket can be redeemed via GET /api/auth/launch-ticket?ticket=<ticket>.",
		Tags:        []string{"Auth"},
	}, srv.humaCreateLaunchTicket)
}

// humaCreateLaunchTicket mints a launch ticket. The protected group is the gate:
// the caller is on the Unix socket or holds a valid session, so the ticket only
// hands on a session the caller could get anyway.
func (srv *Server) humaCreateLaunchTicket(_ context.Context, _ *struct{}) (*LaunchTicketMintOutput, error) {
	ticket, err := srv.auth.CreateLaunchTicket()
	if err != nil {
		return nil, huma.Error500InternalServerError("Failed to create launch ticket", err)
	}
	return &LaunchTicketMintOutput{Body: LaunchTicketBody{Ticket: ticket}}, nil
}

// humaRedeemLaunchTicket trades a ticket for a session cookie and redirects to the
// UI. Cross-origin requests are fine, since a remote operator's browser redeems
// what the remote TUI minted; the single-use, short-lived ticket is the
// protection. `redirect` must be a same-origin path, or this would be an open
// redirect.
func (srv *Server) humaRedeemLaunchTicket(ctx context.Context, input *LaunchTicketRedeemInput) (*LaunchTicketRedeemOutput, error) {
	if !srv.auth.ConsumeLaunchTicket(input.Ticket) {
		return nil, huma.Error401Unauthorized("Invalid or expired launch ticket")
	}

	// Not recorded as a sign-in: the local TUI redeems its tickets at localhost,
	// and every notification link would point there.
	token := srv.auth.IssueToken(auth.SessionDuration)
	secure := isSecureCtx(ctx)
	return &LaunchTicketRedeemOutput{
		Status:    http.StatusSeeOther,
		Location:  srv.launchRedirect(sanitizeLaunchRedirect(input.Redirect)),
		SetCookie: append([]http.Cookie{srv.auth.BuildAuthCookie(token, auth.SessionDuration, secure)}, srv.auth.LegacyCookies(secure)...),
	}, nil
}

func (srv *Server) launchRedirect(target string) string {
	if srv.basePath == "" {
		return target
	}
	if target == "/" {
		return srv.basePath
	}
	if target == srv.basePath || strings.HasPrefix(target, srv.basePath+"/") {
		return target
	}
	return srv.path(target)
}

// sanitizeLaunchRedirect returns target if it is a safe same-origin absolute path,
// else "/". It must have no scheme or host and start with a single "/".
//
// Backslashes are refused: browsers turn "/\evil.com" into "//evil.com", an open
// redirect, while url.Parse sees no host. So are control characters, as browsers
// strip tabs and newlines from "/\t/evil.com". Both are checked on the decoded
// path, which catches "/%5Cevil.com" and "/%09/evil.com" too.
func sanitizeLaunchRedirect(target string) string { //NOSONAR: taint sanitized — url.Parse rejects scheme/host, backslashes rejected, only path is returned
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "" || u.Host != "" {
		return "/"
	}
	p := u.Path
	if p == "" || p[0] != '/' || strings.ContainsRune(p, '\\') || strings.ContainsFunc(p, unicode.IsControl) || (len(p) >= 2 && p[1] == '/') {
		return "/"
	}
	return p
}
