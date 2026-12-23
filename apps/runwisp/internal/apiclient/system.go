// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package apiclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
)

func (c *Client) GetSystemStats(ctx context.Context) (*model.SystemStats, error) {
	return doJSONAs[model.SystemStats](ctx, c, http.MethodGet, "/api/system", nil)
}

func (c *Client) GetMetricsHistory(ctx context.Context) ([]model.MetricsSample, error) {
	var resp server.MetricsHistoryBody
	if err := c.doJSON(ctx, http.MethodGet, "/api/system/metrics", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Items, nil
}

func (c *Client) GetRunSummary(ctx context.Context) (*model.RunSummary, error) {
	return doJSONAs[model.RunSummary](ctx, c, http.MethodGet, "/api/runs/summary", nil)
}

func (c *Client) GetRunActivity(ctx context.Context, since time.Time, hours int) (*model.RunActivity, error) {
	q := url.Values{"since": {since.UTC().Format(time.RFC3339)}, "hours": {strconv.Itoa(hours)}}
	return doJSONAs[model.RunActivity](ctx, c, http.MethodGet, "/api/runs/activity?"+q.Encode(), nil)
}

func (c *Client) GetDaemonInfo(ctx context.Context) (*model.DaemonInfo, error) {
	return doJSONAs[model.DaemonInfo](ctx, c, http.MethodGet, "/api/daemon", nil)
}

// GetInstanceInfo asks which daemon holds the port and where it lives. It needs
// no login over loopback; whatever else holds the port gives an error, which
// the caller reads as "not a RunWisp daemon".
func (c *Client) GetInstanceInfo(ctx context.Context) (*model.InstanceInfo, error) {
	return doJSONAs[model.InstanceInfo](ctx, c, http.MethodGet, "/api/daemon/identity", nil)
}

// Reload has the daemon re-read runwisp.toml and returns the applied diff. A
// rejected reload is an error.
func (c *Client) Reload(ctx context.Context) (*model.ReloadResult, error) {
	return doJSONAs[model.ReloadResult](ctx, c, http.MethodPost, "/api/daemon/reload", nil)
}

// AuthStatus reports whether the daemon wants a login, so a client doesn't
// prompt for a password under RUNWISP_AUTH=off.
func (c *Client) AuthStatus(ctx context.Context) (server.AuthStatusBody, error) {
	var body server.AuthStatusBody
	if err := c.doJSON(ctx, http.MethodGet, "/api/auth/status", nil, &body); err != nil {
		return server.AuthStatusBody{}, err
	}
	return body, nil
}

func (c *Client) HealthCheck(ctx context.Context) error {
	resp, err := c.doRequest(ctx, http.MethodGet, "/health", nil)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

func (c *Client) StreamDaemonLogs(ctx context.Context) (<-chan string, error) {
	return streamSSE(ctx, c, "/api/daemon/log/stream", 64, func(f sseFrame) (string, bool) {
		var payload struct {
			Line string `json:"line"`
		}
		err := json.Unmarshal([]byte(f.data), &payload)
		return payload.Line, f.event != "" && err == nil
	}, nil)
}

// ErrLocalCredentialsUnavailable: the daemon got its password from
// RUNWISP_PASSWORD and won't disclose it.
var ErrLocalCredentialsUnavailable = errors.New("no ephemeral password to disclose")

// ErrAuthDisabled: the daemon runs with RUNWISP_AUTH=off, so there is no
// password to look for.
var ErrAuthDisabled = errors.New("daemon runs with authentication disabled")

// GetLocalCredentials fetches the ephemeral password over the local socket, or
// fails with ErrLocalCredentialsUnavailable or ErrAuthDisabled.
func (c *Client) GetLocalCredentials(ctx context.Context) (*server.LocalCredentialsBody, error) {
	return c.localCredentials(ctx, http.MethodGet, "/api/local/credentials")
}

// MintViewerPassword fetches the read-only password over the local socket,
// creating a random one if none is set. ErrLocalCredentialsUnavailable means
// the daemon was given RUNWISP_VIEWER_PASSWORD.
func (c *Client) MintViewerPassword(ctx context.Context) (*server.LocalCredentialsBody, error) {
	return c.localCredentials(ctx, http.MethodPost, "/api/local/viewer-password")
}

func (c *Client) localCredentials(ctx context.Context, method, path string) (*server.LocalCredentialsBody, error) {
	var body server.LocalCredentialsBody
	if err := c.doJSON(ctx, method, path, nil, &body); err != nil {
		if IsHTTPStatus(err, http.StatusNotFound) {
			return nil, ErrLocalCredentialsUnavailable
		}
		if IsHTTPStatus(err, http.StatusConflict) {
			return nil, ErrAuthDisabled
		}
		return nil, err
	}
	return &body, nil
}
