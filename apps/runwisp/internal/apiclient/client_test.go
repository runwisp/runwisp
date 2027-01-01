// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package apiclient

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil/await"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEncodeRunsParams(t *testing.T) {
	tests := []struct {
		name   string
		params RunsParams
		want   map[string]string
	}{
		{
			name:   "empty params",
			params: RunsParams{},
			want:   map[string]string{},
		},
		{
			name: "all fields",
			params: RunsParams{
				Limit:         10,
				Offset:        20,
				Status:        "running",
				TaskName:      "my-task",
				SortField:     "createdAt",
				SortDirection: "desc",
			},
			want: map[string]string{
				"limit":         "10",
				"offset":        "20",
				"status":        "running",
				"taskName":      "my-task",
				"sortField":     "createdAt",
				"sortDirection": "desc",
			},
		},
		{
			name:   "partial fields",
			params: RunsParams{Limit: 5, Status: "completed"},
			want:   map[string]string{"limit": "5", "status": "completed"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := encodeRunsParams(tt.params)
			assert.Equal(t, len(tt.want), len(got))
			for k, v := range tt.want {
				assert.Equal(t, v, got.Get(k), "param %s", k)
			}
		})
	}
}

func TestAuthenticate(t *testing.T) {
	nonce := "test-nonce-123"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/challenge":
			json.NewEncoder(w).Encode(map[string]string{"nonce": nonce})
		case "/api/auth/login":
			var body map[string]string
			json.NewDecoder(r.Body).Decode(&body)
			if body["nonce"] != nonce {
				http.Error(w, "bad nonce", http.StatusBadRequest)
				return
			}
			json.NewEncoder(w).Encode(map[string]string{"token": "token-xyz"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := New(srv.URL, "my-password")
	assert.Empty(t, c.Token())

	err := c.Authenticate(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "token-xyz", c.Token())
}

func TestSetTokenSkipsHandshake(t *testing.T) {
	var sawAuth bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/challenge", "/api/auth/login":
			sawAuth = true
			http.Error(w, "should not authenticate", http.StatusInternalServerError)
		case "/api/tasks/my-task/run":
			assert.Equal(t, "Bearer cached-token", r.Header.Get("Authorization"))
			json.NewEncoder(w).Encode(model.Run{ID: "new-run"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	c.SetToken("cached-token")
	assert.Equal(t, "cached-token", c.Token())

	run, err := c.TriggerRun(t.Context(), "my-task", nil, "")
	require.NoError(t, err)
	assert.Equal(t, "new-run", run.ID)
	assert.False(t, sawAuth, "a seeded token must not trigger a CHAP handshake")
}

func TestTokenReturnsMintedValue(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/challenge":
			json.NewEncoder(w).Encode(map[string]string{"nonce": "n"})
		case "/api/auth/login":
			json.NewEncoder(w).Encode(map[string]string{"token": "fresh-token"})
		}
	}))
	defer srv.Close()

	c := New(srv.URL, "pw")
	require.NoError(t, c.Authenticate(t.Context()))
	assert.Equal(t, "fresh-token", c.Token())
}

func TestAuthenticate_ChallengeError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "server error", http.StatusInternalServerError)
	}))
	defer srv.Close()

	c := New(srv.URL, "pw")
	err := c.Authenticate(t.Context())
	assert.ErrorContains(t, err, "auth challenge")
}

func TestAuthenticate_AuthError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/challenge":
			json.NewEncoder(w).Encode(map[string]string{"nonce": "n"})
		case "/api/auth/login":
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
	}))
	defer srv.Close()

	c := New(srv.URL, "pw")
	err := c.Authenticate(t.Context())
	assert.ErrorIs(t, err, ErrUnauthorized)
}

func TestAuthenticate_RateLimited(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "rate limited", http.StatusTooManyRequests)
	}))
	defer srv.Close()

	c := New(srv.URL, "pw")
	err := c.Authenticate(t.Context())
	assert.ErrorIs(t, err, ErrRateLimited)
}

func TestListTasks(t *testing.T) {
	tasks := []model.TaskResponse{
		{Task: model.Task{Name: "task-1"}},
		{Task: model.Task{Name: "task-2"}},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/tasks", r.URL.Path)
		json.NewEncoder(w).Encode(server.TasksResponseBody{Items: tasks})
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	got, err := c.ListTasks(t.Context())
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, "task-1", got[0].Name)
	assert.Equal(t, "task-2", got[1].Name)
}

func TestListRuns(t *testing.T) {
	resp := server.RunsResponseBody{
		Items: []model.Run{{ID: "run-1"}, {ID: "run-2"}},
		Total: 42,
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/runs", r.URL.Path)
		assert.Equal(t, "10", r.URL.Query().Get("limit"))
		json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	runs, total, err := c.ListRuns(t.Context(), RunsParams{Limit: 10})
	require.NoError(t, err)
	assert.Len(t, runs, 2)
	assert.Equal(t, int64(42), total)
}

func TestTriggerRun(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "POST", r.Method)
		assert.Equal(t, "/api/tasks/my-task/run", r.URL.Path)
		json.NewEncoder(w).Encode(model.Run{ID: "new-run"})
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	run, err := c.TriggerRun(t.Context(), "my-task", nil, "")
	require.NoError(t, err)
	assert.Equal(t, "new-run", run.ID)
}

func TestStopRun(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "POST", r.Method)
		assert.Equal(t, "/api/runs/run-1/stop", r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	err := c.StopRun(t.Context(), "run-1")
	assert.NoError(t, err)
}

func TestGetRun(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/runs/run-1", r.URL.Path)
		json.NewEncoder(w).Encode(model.Run{ID: "run-1", TaskName: "my-task"})
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	run, err := c.GetRun(t.Context(), "run-1")
	require.NoError(t, err)
	assert.Equal(t, "run-1", run.ID)
}

func TestGetSystemStats(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/system", r.URL.Path)
		json.NewEncoder(w).Encode(model.SystemStats{CPUUsage: 42.5, Version: "1.0"})
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	stats, err := c.GetSystemStats(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 42.5, stats.CPUUsage)
	assert.Equal(t, "1.0", stats.Version)
}

func TestHealthCheck(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/health", r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	err := c.HealthCheck(t.Context())
	assert.NoError(t, err)
}

func TestDoJSON_Unauthorized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	err := c.doJSON(t.Context(), "GET", "/api/tasks", nil, nil)
	assert.ErrorIs(t, err, ErrUnauthorized)
}

func TestDoJSON_ServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "internal error", http.StatusInternalServerError)
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	err := c.doJSON(t.Context(), "GET", "/api/tasks", nil, nil)
	assert.ErrorContains(t, err, "500")
}

func TestDoJSON_AuthHeaderSent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer my-token", r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	c.token = "my-token"
	err := c.doJSON(t.Context(), "GET", "/api/test", nil, nil)
	assert.NoError(t, err)
}

func TestGetLogRaw(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/runs/run-1/log/raw", r.URL.Path)
		fmt.Fprintln(w, "line 1")
		fmt.Fprintln(w, "line 2")
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	body, err := c.GetLogRaw(t.Context(), "run-1")
	require.NoError(t, err)
	defer body.Close()
	data, err := io.ReadAll(body)
	require.NoError(t, err)
	assert.Equal(t, "line 1\nline 2\n", string(data))
}

func TestStreamRunEvents(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/events/stream", r.URL.Path)
		assert.Equal(t, "", r.URL.RawQuery, "a fresh subscribe must not send a resume cursor")
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintln(w, "id: 5")
		fmt.Fprintln(w, "event: run.created")
		fmt.Fprintln(w, `data: {"type":"run.created","timestamp":"2025-01-01T00:00:00Z","data":{}}`)
		fmt.Fprintln(w, "")
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ch, err := c.StreamRunEvents(ctx, "")
	require.NoError(t, err)

	evt := <-ch
	assert.Equal(t, "run.created", evt.Type)
	assert.Equal(t, "5", evt.ID, "the id: line must be captured so a reconnect can resume from it")
}

// TestStreamRunEvents_ResumesFromLastEventID guards against a reconnect
// silently losing every event that fired during the gap: the client must
// forward the caller's last-seen event ID as the lastEventId query param so
// the server's replay ring resumes instead of starting live-only.
func TestStreamRunEvents_ResumesFromLastEventID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "42", r.URL.Query().Get("lastEventId"))
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	_, err := c.StreamRunEvents(ctx, "42")
	require.NoError(t, err)
}

func TestBaseURL(t *testing.T) {
	c := New("http://localhost:9477/", "")
	assert.Equal(t, "http://localhost:9477", c.baseURL)
}

func TestNewUnix_LocalShortCircuitsAuth(t *testing.T) {
	c := NewUnix("/tmp/runwisp-test.sock")
	assert.True(t, c.local, "NewUnix client must be flagged as local")
	// Authenticate is a no-op on the local path; it must not error even
	// without a daemon at the socket path.
	require.NoError(t, c.Authenticate(t.Context()))
}

// TestNewUnix_DialsSocket exercises the Unix-socket transport against a real
// HTTP handler bound to a socket file. It is the smoke test that proves the
// custom dialer, the URL placeholder host, and the JSON round-trip all
// cooperate correctly.
func TestNewUnix_DialsSocket(t *testing.T) {
	dir := t.TempDir()
	socketPath := filepath.Join(dir, "runwisp.sock")

	ln, err := net.Listen("unix", socketPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	handler := http.NewServeMux()
	handler.HandleFunc("/api/system", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(model.SystemStats{CPUUsage: 7.0, Version: "test"})
	})
	srv := &http.Server{Handler: handler}
	go srv.Serve(ln)
	t.Cleanup(func() { _ = srv.Close() })

	c := NewUnix(socketPath)
	stats, err := c.GetSystemStats(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "test", stats.Version)
	assert.Equal(t, 7.0, stats.CPUUsage)
}

func TestRestartTask(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/api/tasks/my-task/restart", r.URL.Path)
		assert.Equal(t, "cli", r.URL.Query().Get("via"))
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	err := c.RestartTask(t.Context(), "my-task", "cli")
	assert.NoError(t, err)
}

func TestRestartTask_Error(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	err := c.RestartTask(t.Context(), "missing-task", "cli")
	assert.Error(t, err)
}

func TestStopTask(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/api/tasks/my-task/stop", r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	err := c.StopTask(t.Context(), "my-task")
	assert.NoError(t, err)
}

func TestStopTask_Unauthorized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	err := c.StopTask(t.Context(), "my-task")
	assert.ErrorIs(t, err, ErrUnauthorized)
}

func TestStartTask(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/api/tasks/my-task/start", r.URL.Path)
		assert.Equal(t, "cli", r.URL.Query().Get("via"))
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	err := c.StartTask(t.Context(), "my-task", "cli")
	assert.NoError(t, err)
}

func TestDeleteRun(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodDelete, r.Method)
		assert.Equal(t, "/api/runs/run-1", r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	err := c.DeleteRun(t.Context(), "run-1")
	assert.NoError(t, err)
}

func TestDeleteRun_Error(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	err := c.DeleteRun(t.Context(), "run-1")
	assert.Error(t, err)
}

func TestCreateLaunchTicket(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/api/auth/launch-ticket", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"ticket": "my-ticket-abc"})
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	ticket, err := c.CreateLaunchTicket(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "my-ticket-abc", ticket)
}

func TestCreateLaunchTicket_Error(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "forbidden", http.StatusForbidden)
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	ticket, err := c.CreateLaunchTicket(t.Context())
	assert.Error(t, err)
	assert.Empty(t, ticket)
}

func TestGetLogPage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/api/runs/run-1/log", r.URL.Path)
		assert.Equal(t, "-100", r.URL.Query().Get("from"))
		assert.Equal(t, "50", r.URL.Query().Get("limit"))
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(server.LogPageBody{
			TotalLines: 5,
			Finalized:  true,
			Lines: []server.LogLineEntry{
				{N: 1, Text: "hello"},
			},
		})
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	page, err := c.GetLogPage(t.Context(), "run-1", -100, 50)
	require.NoError(t, err)
	assert.Equal(t, int64(5), page.TotalLines)
	assert.True(t, page.Finalized)
	require.Len(t, page.Lines, 1)
	assert.Equal(t, "hello", page.Lines[0].Text)
}

func TestGetLogPage_NoLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "0", r.URL.Query().Get("from"))
		assert.Empty(t, r.URL.Query().Get("limit"), "limit must be omitted when <= 0")
		json.NewEncoder(w).Encode(server.LogPageBody{TotalLines: 2})
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	page, err := c.GetLogPage(t.Context(), "run-1", 0, 0)
	require.NoError(t, err)
	assert.Equal(t, int64(2), page.TotalLines)
}

func TestGetLogPage_Error(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "server error", http.StatusInternalServerError)
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	_, err := c.GetLogPage(t.Context(), "run-1", -100, 50)
	assert.Error(t, err)
}

// TestHealthCheck_CancelledByContext proves doRequest (the shared helper
// behind doJSON/doRequest) actually honors a caller's context, matching the
// SSE-backed methods (doSSE takes a ctx and threads it through via
// http.NewRequestWithContext). A call against a server that never responds
// must return promptly once its context is cancelled, instead of blocking
// for the fixed 30s httpClient.Timeout set in New.
func TestHealthCheck_CancelledByContext(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release // held open until the test explicitly lets it go
	}))
	defer func() {
		close(release)
		srv.Close()
	}()

	c := New(srv.URL, "")

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- c.HealthCheck(ctx)
	}()

	// Give the request time to actually reach the (stalled) handler before
	// cancelling, so this exercises real in-flight cancellation rather than a
	// pre-cancelled context that never dials out.
	time.Sleep(50 * time.Millisecond)
	cancel()

	err := await.Recv(t, done, 2*time.Second, "HealthCheck did not return promptly after its context was cancelled")
	assert.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
}

// A rejected reload printed `API error 400: {"title":"Bad Request",...}`. The
// daemon's problem-details detail is the message; any other body keeps the code.
func TestHTTPStatusErrorUsesProblemDetail(t *testing.T) {
	problem := &HTTPStatusError{StatusCode: 400, Body: `{"title":"Bad Request","status":400,"detail":"tls cannot change on reload; restart the daemon"}`}
	assert.Equal(t, "tls cannot change on reload; restart the daemon", problem.Error())
	assert.Equal(t, problem.Error(), problem.Detail())

	invalid := &HTTPStatusError{StatusCode: 422, Body: `{"detail":"validation failed","errors":[{"message":"expected integer","location":"query.limit","value":"x"}]}`}
	assert.Equal(t, "validation failed; query.limit: expected integer", invalid.Error())

	plain := &HTTPStatusError{StatusCode: 502, Body: "bad gateway"}
	assert.Equal(t, "API error 502: bad gateway", plain.Error())
	assert.Equal(t, "bad gateway", plain.Detail())

	empty := &HTTPStatusError{StatusCode: 500}
	assert.Equal(t, "API error 500: ", empty.Error())
}
