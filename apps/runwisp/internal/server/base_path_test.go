// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBasePathMountedThroughWholeStack(t *testing.T) {
	s, _, _, _ := setupServerWithOpts(t, func(o *Options) {
		o.BasePath = "/apps/runwisp"
		o.DaemonInfo = &model.DaemonInfo{ExternalURL: "https://example.com"}
	})

	req := httptest.NewRequest(http.MethodGet, "https://example.com/apps/runwisp/health", nil)
	req.RemoteAddr = "203.0.113.4:5678"
	rec := serveReq(s, req)
	assert.Equal(t, http.StatusOK, rec.Code)

	req = httptest.NewRequest(http.MethodGet, "https://example.com/apps/runwisp", nil)
	req.RemoteAddr = "203.0.113.4:5678"
	assert.Equal(t, http.StatusOK, serveReq(s, req).Code, "the bare prefix serves the dashboard")

	req = httptest.NewRequest(http.MethodGet, "https://example.com/health", nil)
	req.RemoteAddr = "203.0.113.4:5678"
	assert.Equal(t, http.StatusNotFound, serveReq(s, req).Code, "an unprefixed public request must not reach the app")

	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9477/health", nil)
	req.RemoteAddr = "127.0.0.1:4567"
	assert.Equal(t, http.StatusOK, serveReq(s, req).Code, "a proxy that strips the prefix connects locally")

	req = httptest.NewRequest(http.MethodGet, "https://example.com/apps/runwisp/api/tasks", nil)
	req.RemoteAddr = "203.0.113.4:5678"
	addAuth(req, s)
	assert.Equal(t, http.StatusOK, serveReq(s, req).Code)

	assert.Equal(t, "/apps/runwisp", s.API().OpenAPI().Servers[0].URL)
	assert.Equal(t, "/apps/runwisp/api/", s.auth.BuildAuthCookie("x", time.Hour, true).Path)
	assert.Equal(t, "http://example.com/apps/runwisp", s.visitBaseURL(httptest.NewRequest(http.MethodPost, "https://example.com/apps/runwisp/api/auth/login", nil)))
}

func TestBasePathLaunchRedirect(t *testing.T) {
	s, _, _, _ := setupServerWithOpts(t, func(o *Options) { o.BasePath = "/apps/runwisp" })
	assert.Equal(t, "/apps/runwisp", s.launchRedirect("/"))
	assert.Equal(t, "/apps/runwisp/tasks/x", s.launchRedirect("/tasks/x"))
	assert.Equal(t, "/apps/runwisp/tasks/x", s.launchRedirect("/apps/runwisp/tasks/x"))
	require.NotNil(t, s)
}
