// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package apiclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetMetricsHistory(t *testing.T) {
	samples := []model.MetricsSample{
		{Timestamp: time.Now().Unix(), CPUUsage: 12.5},
		{Timestamp: time.Now().Unix(), CPUUsage: 13.0},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/system/metrics", r.URL.Path)
		_ = json.NewEncoder(w).Encode(server.MetricsHistoryBody{Items: samples})
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	got, err := c.GetMetricsHistory(t.Context())
	require.NoError(t, err)
	assert.Len(t, got, 2)
}

func TestGetMetricsHistory_Error(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	_, err := c.GetMetricsHistory(t.Context())
	assert.Error(t, err)
}

func TestGetRunSummary(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/runs/summary", r.URL.Path)
		_ = json.NewEncoder(w).Encode(model.RunSummary{Total: 102, Success: 100, Failed: 2})
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	got, err := c.GetRunSummary(t.Context())
	require.NoError(t, err)
	assert.Equal(t, int64(102), got.Total)
	assert.Equal(t, int64(100), got.Success)
	assert.Equal(t, int64(2), got.Failed)
}

func TestGetRunActivity(t *testing.T) {
	since := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/runs/activity", r.URL.Path)
		assert.Equal(t, "2026-01-02T03:00:00Z", r.URL.Query().Get("since"))
		assert.Equal(t, "24", r.URL.Query().Get("hours"))
		_ = json.NewEncoder(w).Encode(model.RunActivity{Since: since, Buckets: []model.RunActivityBucket{{Succeeded: 3, Failed: 1}}})
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	got, err := c.GetRunActivity(t.Context(), since, 24)
	require.NoError(t, err)
	require.Len(t, got.Buckets, 1)
	assert.Equal(t, int64(3), got.Buckets[0].Succeeded)
}

func TestGetDaemonInfo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/daemon", r.URL.Path)
		_ = json.NewEncoder(w).Encode(model.DaemonInfo{Fingerprint: "fp-test"})
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	got, err := c.GetDaemonInfo(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "fp-test", got.Fingerprint)
}

func TestAuthStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/auth/status", r.URL.Path)
		_ = json.NewEncoder(w).Encode(map[string]bool{"authRequired": true})
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	got, err := c.AuthStatus(t.Context())
	require.NoError(t, err)
	assert.True(t, got.AuthRequired)
}

func TestAuthStatus_Error(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	_, err := c.AuthStatus(t.Context())
	assert.Error(t, err)
}

func TestStreamDaemonLogs_DeliversLines(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/daemon/log/stream", r.URL.Path)
		w.Header().Set("Content-Type", "text/event-stream")
		// One valid frame, one malformed data payload (skipped), then another
		// valid frame. After the handler returns, Go closes the body, which
		// terminates the streaming loop in the client goroutine.
		fmt.Fprintln(w, "event: line")
		fmt.Fprintln(w, `data: {"line":"hello"}`)
		fmt.Fprintln(w, "")
		fmt.Fprintln(w, "event: line")
		fmt.Fprintln(w, "data: not-json")
		fmt.Fprintln(w, "")
		fmt.Fprintln(w, "event: line")
		fmt.Fprintln(w, `data: {"line":"world"}`)
		fmt.Fprintln(w, "")
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ch, err := c.StreamDaemonLogs(ctx)
	require.NoError(t, err)

	// Read the two valid lines we expect, then return — defer cancel() shuts
	// down the goroutine.
	readOne := func() string {
		select {
		case line := <-ch:
			return line
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for daemon log line")
			return ""
		}
	}
	assert.Equal(t, "hello", readOne())
	assert.Equal(t, "world", readOne())
}

func TestUnreadNotificationCount(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/notifications/unread-count", r.URL.Path)
		_ = json.NewEncoder(w).Encode(map[string]int{"count": 7})
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	n, err := c.UnreadNotificationCount(t.Context())
	require.NoError(t, err)
	assert.EqualValues(t, 7, n)
}

func TestGetLocalCredentials_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/local/credentials", r.URL.Path)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"password":  "Kj2x9pQ7mN4vL8rT5wYz1c",
			"ephemeral": true,
		})
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	creds, err := c.GetLocalCredentials(t.Context())
	require.NoError(t, err)
	require.NotNil(t, creds)
	assert.Equal(t, "Kj2x9pQ7mN4vL8rT5wYz1c", creds.Password)
	assert.True(t, creds.Ephemeral)
}

func TestGetLocalCredentials_404MapsToUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no shareable password", http.StatusNotFound)
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	creds, err := c.GetLocalCredentials(t.Context())
	assert.Nil(t, creds)
	assert.ErrorIs(t, err, ErrLocalCredentialsUnavailable)
}

func TestGetLocalCredentials_403PropagatesAsHTTPStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not local", http.StatusForbidden)
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	creds, err := c.GetLocalCredentials(t.Context())
	assert.Nil(t, creds)
	require.Error(t, err)
	assert.True(t, IsHTTPStatus(err, http.StatusForbidden),
		"403 must surface as an HTTPStatusError, not ErrLocalCredentialsUnavailable")
	assert.False(t, errors.Is(err, ErrLocalCredentialsUnavailable))
}

func TestIsHTTPStatus(t *testing.T) {
	wrapped := &HTTPStatusError{StatusCode: http.StatusNotFound, Body: "nope"}
	assert.True(t, IsHTTPStatus(wrapped, http.StatusNotFound))
	assert.False(t, IsHTTPStatus(wrapped, http.StatusForbidden))
	assert.False(t, IsHTTPStatus(errors.New("plain"), http.StatusNotFound))
}

func TestMintViewerPassword(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/api/local/viewer-password", r.URL.Path)
		_ = json.NewEncoder(w).Encode(map[string]any{"password": "view-pw", "ephemeral": true})
	}))
	defer srv.Close()

	creds, err := New(srv.URL, "").MintViewerPassword(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "view-pw", creds.Password)
}

func TestMintViewerPassword_StatusMapping(t *testing.T) {
	for status, want := range map[int]error{
		http.StatusNotFound: ErrLocalCredentialsUnavailable,
		http.StatusConflict: ErrAuthDisabled,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "x", status)
		}))
		_, err := New(srv.URL, "").MintViewerPassword(t.Context())
		assert.ErrorIs(t, err, want, "status %d", status)
		srv.Close()
	}
}

func TestSend_ReadOnly403MapsToErrReadOnly(t *testing.T) {
	for name, body := range map[string]string{
		"current daemon": server.ReadOnlySessionMessage,
		"older daemon":   "read-only session: this password can view but not change anything",
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, body, http.StatusForbidden)
			}))
			defer srv.Close()

			_, err := New(srv.URL, "").TriggerRun(t.Context(), "t", nil, "cli")
			assert.ErrorIs(t, err, ErrReadOnly)
			assert.False(t, IsHTTPStatus(err, http.StatusForbidden))
		})
	}
}

func TestSend_Other403StaysAnHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "forbidden", http.StatusForbidden)
	}))
	defer srv.Close()

	_, err := New(srv.URL, "").TriggerRun(t.Context(), "t", nil, "cli")
	assert.NotErrorIs(t, err, ErrReadOnly)
	assert.True(t, IsHTTPStatus(err, http.StatusForbidden))
}
