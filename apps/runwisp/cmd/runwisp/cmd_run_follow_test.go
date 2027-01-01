// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// captureStdout redirects os.Stdout for the duration of fn and returns what was
// written. followRun prints streamed log lines straight to os.Stdout, so this is
// how we assert the run's output actually reached the operator.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()

	old := os.Stdout
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stdout = w
	t.Cleanup(func() { os.Stdout = old })

	done := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()

	fn()
	require.NoError(t, w.Close())
	os.Stdout = old
	return <-done
}

// testFollowPace keeps the stall budget and its backoff small so the tests
// that walk it don't wait out the production pacing.
var testFollowPace = followPace{maxStalls: 5, stallBackoff: time.Millisecond, quietAfter: time.Second}

// TestFollowRun_RetriesEmptyStreamUntilRunIsStreamable reproduces the flaky-exec
// bug: a just-triggered run is handed back before its row is durably persisted
// (persistence is async), so the log-stream SSE handler can't resolve it yet and
// closes the connection with a bare 200 — no line, no Done. followRun must not
// treat that empty stream as "the run produced nothing and ended"; it must keep
// re-opening until the row lands, or it would exit 0 having silently swallowed
// the run's output.
func TestFollowRun_RetriesEmptyStreamUntilRunIsStreamable(t *testing.T) {
	var streamHits atomic.Int32
	const emptyStreamsBeforeReady = 2

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/log/stream"):
			hit := streamHits.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			// The first few opens mimic a not-yet-persisted run: the server
			// resolves nothing and returns an empty stream.
			if int(hit) <= emptyStreamsBeforeReady {
				return
			}
			// Once the row has landed, the stream replays the run off disk.
			fmt.Fprint(w, "event: line\ndata: {\"n\":0,\"stream\":\"stdout\",\"text\":\"alpha-line-1\"}\n\n")
			fmt.Fprint(w, "event: done\ndata: {\"final_line\":0,\"status\":\"ended\"}\n\n")

		case strings.Contains(r.URL.Path, "/runs/"):
			reason := model.ReasonSuccess
			_ = json.NewEncoder(w).Encode(model.Run{ID: "run-1", TaskName: "alpha", Status: model.PhaseEnded, EndReason: &reason})

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := apiclient.New(srv.URL, "")

	var run *model.Run
	var err error
	out := captureStdout(t, func() {
		run, err = followRun(t.Context(), client, "alpha", "run-1", testFollowPace, os.Stdout)
	})

	require.NoError(t, err)
	assert.Equal(t, 0, exitCodeFromRun(run))
	assert.Contains(t, out, "alpha-line-1", "the run's output must not be silently swallowed")
	assert.Greater(t, streamHits.Load(), int32(emptyStreamsBeforeReady),
		"followRun must retry past the empty (not-yet-persisted) streams")
}

// The daemon answers 404 (not an empty 200) for a log stream whose run row has
// not landed yet; followRun must treat that like the empty stream and retry
// rather than abort with an open error.
func TestFollowRun_RetriesNotFoundUntilRunIsStreamable(t *testing.T) {
	var streamHits atomic.Int32
	const notFoundBeforeReady = 2

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/log/stream"):
			if int(streamHits.Add(1)) <= notFoundBeforeReady {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "event: line\ndata: {\"n\":0,\"stream\":\"stdout\",\"text\":\"alpha-line-1\"}\n\n")
			fmt.Fprint(w, "event: done\ndata: {\"final_line\":0,\"status\":\"ended\"}\n\n")

		case strings.Contains(r.URL.Path, "/runs/"):
			reason := model.ReasonSuccess
			_ = json.NewEncoder(w).Encode(model.Run{ID: "run-1", TaskName: "alpha", Status: model.PhaseEnded, EndReason: &reason})

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := apiclient.New(srv.URL, "")

	var run *model.Run
	var err error
	out := captureStdout(t, func() {
		run, err = followRun(t.Context(), client, "alpha", "run-1", testFollowPace, os.Stdout)
	})

	require.NoError(t, err)
	assert.Equal(t, 0, exitCodeFromRun(run))
	assert.Contains(t, out, "alpha-line-1")
	assert.Greater(t, streamHits.Load(), int32(notFoundBeforeReady))
}

// A refused stream (503 past the cap) is not retried as if the run were
// pending: the open error reaches the caller.
func TestFollowRun_StreamRefusalSurfaces(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "too many streams", http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	client := apiclient.New(srv.URL, "")
	var err error
	captureStdout(t, func() {
		_, err = followRun(t.Context(), client, "alpha", "run-1", testFollowPace, os.Stdout)
	})

	var status *apiclient.HTTPStatusError
	require.ErrorAs(t, err, &status)
	assert.Equal(t, http.StatusServiceUnavailable, status.StatusCode)
}

// TestFollowRun_RereadsNonTerminalRowAfterDone is the regression test for the
// exec --json stale-status bug seen from the client side: the stream says done
// while the run row still reads "running". A non-terminal row means a write that
// has not landed yet, never the truth — trusting it yields a nil end_reason,
// which reads as success, so a run that failed with exit 7 would exit 0.
// followRun must re-read until the terminal row is visible.
func TestFollowRun_RereadsNonTerminalRowAfterDone(t *testing.T) {
	var runHits atomic.Int32
	const staleReadsBeforeTerminal = 2

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/log/stream"):
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "event: done\ndata: {\"final_line\":-1,\"status\":\"ended\"}\n\n")

		case strings.Contains(r.URL.Path, "/runs/"):
			run := model.Run{ID: "run-1", TaskName: "alpha", Status: model.PhaseRunning}
			if runHits.Add(1) > staleReadsBeforeTerminal {
				reason := model.ReasonFailed
				run.Status = model.PhaseEnded
				run.EndReason = &reason
				run.Exit = new(7)
			}
			_ = json.NewEncoder(w).Encode(run)

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	final, err := followRun(t.Context(), apiclient.New(srv.URL, ""), "alpha", "run-1", testFollowPace, os.Stdout)
	require.NoError(t, err)
	require.NotNil(t, final)
	assert.Equal(t, model.PhaseEnded, final.Status, "a non-terminal row after done must be re-read")
	assert.Equal(t, 7, exitCodeFromRun(final), "a failed run must not be reported as exit 0")
}

// TestFollowRunLog_QuietStreamDoesNotSpendStallBudget is the regression test
// for giving up on a quiet run: the server closes every log stream after
// LogStreamTimeout, so a run that prints nothing for that long yields an empty
// stream too. Counting those as stalls made `runwisp run` abandon a run silent
// for maxStalls × LogStreamTimeout (~8h), read the still-running row, and
// exit 0. A stream that stayed open past quietAfter was live and must just be
// re-opened.
func TestFollowRunLog_QuietStreamDoesNotSpendStallBudget(t *testing.T) {
	pace := testFollowPace
	pace.quietAfter = 5 * time.Millisecond
	var streamHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if int(streamHits.Add(1)) <= pace.maxStalls+5 {
			w.(http.Flusher).Flush()
			time.Sleep(2 * pace.quietAfter) // a live connection with nothing to say
			return
		}
		fmt.Fprint(w, "event: line\ndata: {\"n\":0,\"stream\":\"stdout\",\"text\":\"finally\"}\n\n")
		fmt.Fprint(w, "event: done\ndata: {\"finalLine\":0,\"status\":\"ended\"}\n\n")
	}))
	defer srv.Close()

	var got []string
	done, err := followRunLog(t.Context(), apiclient.New(srv.URL, ""), "task", "run-1", 0, pace, func(l server.LogLineEntry) {
		got = append(got, l.Text)
	})
	require.NoError(t, err)
	assert.True(t, done, "a quiet run must be followed until it ends")
	assert.Equal(t, []string{"finally"}, got)
}

// TestFollowRunLog_ReopensAfterConnectionCutMidStream covers a reverse proxy
// (or NAT) cutting a live stream part-way through: the body ends with a read
// error instead of a clean close. followRunLog promises to ride out transport
// blips, so it must re-open from the next unseen line rather than abort the run
// follow (which would drop the exit code of a run that is still going).
func TestFollowRunLog_ReopensAfterConnectionCutMidStream(t *testing.T) {
	var streamHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if streamHits.Add(1) == 1 {
			fmt.Fprint(w, "event: line\ndata: {\"n\":0,\"stream\":\"stdout\",\"text\":\"one\"}\n\n")
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler) // cut the connection without ending the chunked body
		}
		assert.Equal(t, "1", r.URL.Query().Get("from"), "resume from the next unseen line")
		fmt.Fprint(w, "event: line\ndata: {\"n\":1,\"stream\":\"stdout\",\"text\":\"two\"}\n\n")
		fmt.Fprint(w, "event: done\ndata: {\"finalLine\":1,\"status\":\"ended\"}\n\n")
	}))
	defer srv.Close()

	var got []string
	done, err := followRunLog(t.Context(), apiclient.New(srv.URL, ""), "task", "run-1", 0, testFollowPace, func(l server.LogLineEntry) {
		got = append(got, l.Text)
	})
	require.NoError(t, err)
	assert.True(t, done)
	assert.Equal(t, []string{"one", "two"}, got)
}

// A daemon skips ahead for a client that reads too slowly, and a run that printed
// a lot before we connected starts at its tail. The stored log has the rest.
func TestFollowRunLog_FillsGapsFromTheStoredLog(t *testing.T) {
	const firstOnDisk, total = 2, 12
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/stream") {
			from, _ := strconv.Atoi(r.URL.Query().Get("from"))
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			page := server.LogPageBody{FirstAvailable: firstOnDisk, TotalLines: total}
			for n := max(from, firstOnDisk); n < total && len(page.Lines) < min(limit, 3); n++ { // small pages
				page.Lines = append(page.Lines, server.LogLineEntry{N: int64(n), Text: strconv.Itoa(n)})
			}
			_ = json.NewEncoder(w).Encode(page)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: line\ndata: {\"n\":8,\"text\":\"8\"}\n\n")
		fmt.Fprint(w, "event: line\ndata: {\"n\":10,\"text\":\"10\"}\n\n")
		fmt.Fprint(w, "event: dropped\ndata: {\"after\":11,\"count\":2}\n\n")
		fmt.Fprint(w, "event: done\ndata: {\"finalLine\":10,\"status\":\"ended\"}\n\n")
	}))
	defer srv.Close()

	var got []string
	done, err := followRunLog(t.Context(), apiclient.New(srv.URL, ""), "task", "run-1", 0, testFollowPace, func(l server.LogLineEntry) {
		got = append(got, l.Text)
	})
	require.NoError(t, err)
	assert.True(t, done)
	assert.Equal(t, []string{"2", "3", "4", "5", "6", "7", "8", "9", "10", "11"}, got)
}

// interruptedFollow follows a run and interrupts it once the log
// stream is open.
func interruptedFollow(t *testing.T, stream http.HandlerFunc, run func() model.Run, stop func(context.Context) error) (code int, out, logs string) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/log/stream") {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			cancel()
			stream(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(run())
	}))
	defer srv.Close()

	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	var err error
	out = captureStdout(t, func() {
		code, err = followToOutcome(ctx, apiclient.New(srv.URL, ""), "alpha", "run-1", " --url https://ci.example.com", true, stop)
	})
	require.NoError(t, err)
	return code, out, buf.String()
}

// Ctrl+C used to leave the run going and exit 0.
func TestFollowToOutcome_InterruptStopsTheRun(t *testing.T) {
	stopped := make(chan struct{})
	code, out, _ := interruptedFollow(t,
		func(w http.ResponseWriter, _ *http.Request) {
			<-stopped
			_, _ = io.WriteString(w, "event: line\ndata: {\"n\":0,\"stream\":\"stdout\",\"text\":\"cleaning up\"}\n\nevent: done\ndata: {}\n\n")
		},
		func() model.Run {
			return model.Run{ID: "run-1", TaskName: "alpha", Status: model.PhaseEnded, EndReason: new(model.ReasonStopped)}
		},
		func(context.Context) error {
			close(stopped)
			return nil
		})
	assert.Equal(t, exitInterrupted, code)
	assert.Contains(t, out, `"endReason": "stopped"`)
}

func TestFollowToOutcome_InterruptThatCannotStop(t *testing.T) {
	code, out, logs := interruptedFollow(t,
		func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() },
		func() model.Run { return model.Run{ID: "run-1", TaskName: "alpha", Status: model.PhaseRunning} },
		func(context.Context) error { return errors.New("manual_trigger is off") })
	assert.Equal(t, exitInterrupted, code)
	assert.Contains(t, out, `"status": "running"`)
	assert.Contains(t, logs, "manual_trigger is off")
	assert.Contains(t, logs, "runwisp stop run-1 --url https://ci.example.com")
}

func TestPathArgs_OnlyWhatWasTyped(t *testing.T) {
	var f Flags
	cmd := &cobra.Command{Use: "run"}
	cmd.Flags().StringVar(&f.CfgFile, "config", "", "")
	cmd.Flags().StringVar(&f.DataDir, "data", "/default", "")
	assert.Empty(t, pathArgs(cmd))

	require.NoError(t, cmd.ParseFlags([]string{"--config", "my jobs.toml"}))
	assert.Equal(t, " --config 'my jobs.toml'", pathArgs(cmd))
}

func TestReportUnfinished_LostStreamIsNotSuccess(t *testing.T) {
	code, err := reportUnfinished("alpha", &model.Run{ID: "run-1", Status: model.PhaseRunning}, "", false)
	require.NoError(t, err)
	assert.Equal(t, 1, code)
}
