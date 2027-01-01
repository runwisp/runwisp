// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package apiclient is the Go client of the daemon's REST API, over the local Unix
// socket or TCP. It reuses the server's own request and response types.
package apiclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/chap"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server/auth"
)

const RequestTimeout = 30 * time.Second

// Client talks to a daemon over TCP (New, NewPinned) or its Unix socket
// (NewUnix). Socket clients skip CHAP and the session token: the daemon trusts
// the socket's file permissions plus a PEERCRED check at accept time.
type Client struct {
	baseURL      string
	password     string
	token        string
	httpClient   *http.Client
	streamClient *http.Client
	local        bool
}

// NormalizeBaseURL gives a base URL one canonical form. Callers that key state
// by daemon URL must use it to match the URL the client talks to.
func NormalizeBaseURL(baseURL string) string {
	return strings.TrimRight(baseURL, "/")
}

// New is a client for a daemon at an http(s) URL. It pins no certificate, so
// over HTTPS it needs one the system trusts; `run --url` uses NewPinned.
func New(baseURL, password string) *Client {
	return &Client{
		baseURL:  NormalizeBaseURL(baseURL),
		password: password,
		httpClient: &http.Client{
			Timeout: RequestTimeout,
		},
		streamClient: &http.Client{},
	}
}

// NewPinned is New plus trust-on-first-use certificate pinning (see verifyPin).
// pins must not be nil. Safe for plain HTTP too, where nothing is verified.
func NewPinned(baseURL, password string, pins CertPinStore) *Client {
	c := New(baseURL, password)
	tr := pinningTransport(c.baseURL, pins)
	c.httpClient.Transport = tr
	c.streamClient.Transport = tr
	return c
}

func NewUnix(socketPath string) *Client {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socketPath)
		},
	}
	// A placeholder host: the dialer always connects to socketPath.
	return &Client{
		baseURL: "http://runwisp",
		local:   true,
		httpClient: &http.Client{
			Timeout:   RequestTimeout,
			Transport: transport,
		},
		streamClient: &http.Client{Transport: transport},
	}
}

// Authenticate runs the CHAP login and keeps the session token. It does nothing
// on a Unix-socket client.
func (c *Client) Authenticate(ctx context.Context) error {
	if c.local {
		return nil
	}

	var challenge server.AuthChallengeBody
	if err := c.doJSON(ctx, http.MethodGet, "/api/auth/challenge", nil, &challenge); err != nil {
		return fmt.Errorf("auth challenge: %w", err)
	}

	body := server.AuthLoginRequest{
		Nonce:    challenge.Nonce,
		Response: chap.Response(c.password, challenge.Nonce),
	}
	var authResult server.AuthLoginBody
	if err := c.doJSON(ctx, http.MethodPost, "/api/auth/login", body, &authResult); err != nil {
		return fmt.Errorf("auth failed: %w", err)
	}

	c.token = authResult.Token
	return nil
}

// SetToken reuses a session token from an earlier login.
func (c *Client) SetToken(token string) {
	c.token = token
}

// Token is the current session token, empty on Unix-socket clients.
func (c *Client) Token() string {
	return c.token
}

func (c *Client) Local() bool { return c.local }

// ReadOnly reports whether the session was opened with the read-only password,
// so the daemon rejects every write.
func (c *Client) ReadOnly() bool {
	return auth.IsViewerToken(c.token)
}

func (c *Client) doJSON(ctx context.Context, method, path string, reqBody, respBody any) error {
	var bodyReader io.Reader
	if reqBody != nil {
		data, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("marshal request: %w", err)
		}
		bodyReader = bytes.NewReader(data)
	}

	resp, err := c.doRequest(ctx, method, path, bodyReader)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if respBody != nil {
		if err := json.NewDecoder(resp.Body).Decode(respBody); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}

	return nil
}

func doJSONAs[T any](ctx context.Context, c *Client, method, path string, reqBody any) (*T, error) {
	var v T
	if err := c.doJSON(ctx, method, path, reqBody, &v); err != nil {
		return nil, err
	}
	return &v, nil
}

func (c *Client) doRequest(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.send(c.httpClient, req)
}

func (c *Client) send(hc *http.Client, req *http.Request) (*http.Response, error) {
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}

	if resp.StatusCode == http.StatusUnauthorized {
		resp.Body.Close()
		return nil, ErrUnauthorized
	}

	if resp.StatusCode == http.StatusTooManyRequests {
		resp.Body.Close()
		return nil, ErrRateLimited
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		resp.Body.Close()
		body := strings.TrimSpace(string(errBody))
		if resp.StatusCode == http.StatusForbidden && strings.HasPrefix(body, server.ReadOnlyMessagePrefix) {
			return nil, ErrReadOnly
		}
		return nil, &HTTPStatusError{StatusCode: resp.StatusCode, Body: body}
	}

	return resp, nil
}

// Call makes any request and returns at most limit bytes of the answer as they
// are. Only ctx ends it, as an operation may hold the request until a run ends.
func (c *Client) Call(ctx context.Context, method, path string, body []byte, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.send(c.streamClient, req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, limit))
}

// HTTPStatusError is a non-2xx response of the daemon.
type HTTPStatusError struct {
	StatusCode int
	Body       string
}

// Error is the daemon's own explanation when the body carries one, so a rejected
// reload reads as the reason. Any other body keeps the status code for context.
func (e *HTTPStatusError) Error() string {
	if detail := e.problemDetail(); detail != "" {
		return detail
	}
	return fmt.Sprintf("API error %d: %s", e.StatusCode, e.Body)
}

func (e *HTTPStatusError) Detail() string {
	if detail := e.problemDetail(); detail != "" {
		return detail
	}
	return e.Body
}

func (e *HTTPStatusError) problemDetail() string {
	var problem struct {
		Detail string `json:"detail"`
		Errors []struct {
			Message  string `json:"message"`
			Location string `json:"location"`
		} `json:"errors"`
	}
	if json.Unmarshal([]byte(e.Body), &problem) != nil {
		return ""
	}
	// A failed validation says what was wrong only in here.
	detail := problem.Detail
	for _, e := range problem.Errors {
		detail += "; " + e.Location + ": " + e.Message
	}
	return detail
}

func IsHTTPStatus(err error, code int) bool {
	se, ok := errors.AsType[*HTTPStatusError](err)
	return ok && se.StatusCode == code
}

// CreateLaunchTicket requests a single-use ticket, redeemed via
// GET /api/auth/launch-ticket?ticket=<ticket>.
func (c *Client) CreateLaunchTicket(ctx context.Context) (string, error) {
	var resp server.LaunchTicketBody
	if err := c.doJSON(ctx, http.MethodPost, "/api/auth/launch-ticket", nil, &resp); err != nil {
		return "", err
	}
	return resp.Ticket, nil
}

var ErrUnauthorized = errors.New("unauthorized")

var ErrReadOnly = errors.New("read-only session")

// ErrRateLimited is a 429. The auth endpoints share one per-IP bucket, so it
// usually means too many failed logins.
var ErrRateLimited = errors.New("rate limited")
