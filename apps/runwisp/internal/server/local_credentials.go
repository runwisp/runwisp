// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"context"
	"net/http"

	"log/slog"

	"github.com/danielgtaylor/huma/v2"
)

// LocalCredentialsBody holds only a password the daemon made up itself.
type LocalCredentialsBody struct {
	Password  string `json:"password" doc:"Ephemeral password generated in memory at boot. Omitted unless ephemeral=true."`
	Ephemeral bool   `json:"ephemeral" doc:"Always true on success — the endpoint refuses to return env-var-supplied passwords."`
}

// LocalCredentialsOutput sets Cache-Control so nothing in between keeps the value.
type LocalCredentialsOutput struct {
	CacheControl string `header:"Cache-Control"`
	Body         LocalCredentialsBody
}

// handleGetLocalCredentials returns the ephemeral password. It refuses anything
// not on the Unix socket, a valid TCP session included, so the endpoint can't be
// used over the network. An operator's RUNWISP_PASSWORD is never disclosed: that
// is a 404, not an empty field a client could read as "no password".
func (srv *Server) handleGetLocalCredentials(ctx context.Context, _ *struct{}) (*LocalCredentialsOutput, error) {
	if !IsLocalTrustedCtx(ctx) {
		return nil, huma.Error403Forbidden("local-credentials endpoint is only available on the Unix socket")
	}
	// With RUNWISP_AUTH=off a password still exists for the cookie code, but it
	// gates nothing, so don't hand it out as a credential.
	if srv.opts.NoAuth {
		return nil, huma.Error409Conflict("daemon is running with RUNWISP_AUTH=off; there is no password to retrieve")
	}
	if !srv.opts.PasswordEphemeral {
		return nil, huma.Error404NotFound("daemon is configured with RUNWISP_PASSWORD; no shareable password is disclosed")
	}
	slog.Info("Ephemeral password retrieved via socket")
	return &LocalCredentialsOutput{
		CacheControl: "no-store",
		Body: LocalCredentialsBody{
			Password:  srv.auth.Password(),
			Ephemeral: true,
		},
	}, nil
}

func (srv *Server) registerLocalCredentialsRoute(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "getLocalCredentials",
		Method:      http.MethodGet,
		Path:        "/api/local/credentials",
		Summary:     "Retrieve the daemon's ephemeral password (Unix socket only)",
		Description: "Returns the in-memory ephemeral password to a local CLI/TUI client arriving on the Unix socket. " +
			"Always 403 over TCP — even with a valid session token. Always 404 when the daemon is configured with RUNWISP_PASSWORD.",
		Tags: []string{"System"},
	}, srv.handleGetLocalCredentials)
}

// handleMintViewerPassword returns the read-only password, minting one on the
// first call so `runwisp password --viewer` works on a running daemon. Same gates
// as handleGetLocalCredentials; RUNWISP_VIEWER_PASSWORD is never disclosed.
func (srv *Server) handleMintViewerPassword(ctx context.Context, _ *struct{}) (*LocalCredentialsOutput, error) {
	if !IsLocalTrustedCtx(ctx) {
		return nil, huma.Error403Forbidden("local-credentials endpoint is only available on the Unix socket")
	}
	if srv.opts.NoAuth {
		return nil, huma.Error409Conflict("daemon is running with RUNWISP_AUTH=off; there is no password to retrieve")
	}
	if srv.viewerFromEnv {
		return nil, huma.Error404NotFound("daemon is configured with RUNWISP_VIEWER_PASSWORD; no shareable password is disclosed")
	}
	pw, err := srv.auth.MintViewerPassword()
	if err != nil {
		return nil, huma.Error500InternalServerError("Failed to generate viewer password", err)
	}
	slog.Info("Ephemeral read-only password retrieved via socket")
	return &LocalCredentialsOutput{
		CacheControl: "no-store",
		Body:         LocalCredentialsBody{Password: pw, Ephemeral: true},
	}, nil
}

func (srv *Server) registerViewerPasswordRoute(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "mintViewerPassword",
		Method:      http.MethodPost,
		Path:        "/api/local/viewer-password",
		Summary:     "Enable and retrieve the read-only password (Unix socket only)",
		Description: "Returns the in-memory read-only password, generating one on first call. Sessions opened with it can view everything and change nothing. " +
			"Always 403 over TCP. Always 404 when the daemon is configured with RUNWISP_VIEWER_PASSWORD.",
		Tags: []string{"System"},
	}, srv.handleMintViewerPassword)
}
