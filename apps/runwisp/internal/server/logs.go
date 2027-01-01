// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"log/slog"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/sse"
	"github.com/oklog/ulid/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server/logstream"
)

const (
	// LogStreamTimeout caps one SSE connection. Clients reconnect by themselves.
	LogStreamTimeout = 10 * time.Minute

	LogPageDefaultLimit = 1000
	LogPageMaxLimit     = 10000
	// The default tail lives in From's `default:"-1000"` tag, so an absent param
	// differs from an explicit from=0 (the first line). A `from == 0` fallback
	// here would hang scroll-to-top.

	LogStreamReplayDefault = 5000
)

type LogPageInput struct {
	RunID string `path:"runId" minLength:"26" maxLength:"26" pattern:"^[0-9A-HJKMNP-TV-Z]{26}$" doc:"Run ULID"`
	From  int64  `query:"from" default:"-1000" doc:"Anchor line number; 0 is the first line, negative values count from end (default -1000). Pass -50 for the last 50 lines."`
	Limit int64  `query:"limit" minimum:"1" maximum:"10000" doc:"Max lines returned, counted forward from the from line (default 1000)"`
}

// LogLineEntry has the type of the SSE `line` event, so the REST page and the
// stream can't drift apart.
type LogLineEntry logstream.LogLineSSEEvent

type LogPageBody struct {
	Lines          []LogLineEntry `json:"lines" doc:"Returned lines, ascending by n"`
	FirstAvailable int64          `json:"firstAvailable" doc:"Lowest line number still on disk; lines below were rotated away"`
	TotalLines     int64          `json:"totalLines" doc:"Total lines produced across all segments"`
	Truncated      bool           `json:"truncated" doc:"True if rotation has dropped lines below first_available"`
	Finalized      bool           `json:"finalized" doc:"True if the run has ended and the log is final"`
}

type LogPageOutput struct {
	Body LogPageBody
}

type LogRawInput struct {
	RunID string `path:"runId" minLength:"26" maxLength:"26" pattern:"^[0-9A-HJKMNP-TV-Z]{26}$" doc:"Run ULID"`
}

// errInvalidRunID tells a malformed ID from a failed lookup, so callers can answer
// differently.
var errInvalidRunID = errors.New("invalid run id")

// getRunByID needs no task name, since a run ID is unique.
func (srv *Server) getRunByID(ctx context.Context, runIDStr string) (*model.Run, error) {
	if _, err := ulid.Parse(runIDStr); err != nil {
		return nil, errInvalidRunID
	}
	run, err := srv.opts.DB.GetRun(ctx, runIDStr)
	if err != nil {
		return nil, err
	}
	return run, nil
}

// resolveLogPath sends storage failures through mapDomainError, so they are logged
// 500s and not a 404.
func (srv *Server) resolveLogPath(ctx context.Context, runIDStr string) (string, *model.Run, error) {
	run, err := srv.getRunByID(ctx, runIDStr)
	if err != nil {
		if errors.Is(err, errInvalidRunID) {
			return "", nil, huma.Error400BadRequest("Invalid run ID")
		}
		return "", nil, mapDomainError(ctx, err, "Failed to load run")
	}
	return logutil.ResolveRunLogPath(srv.opts.LogDir, run.TaskName, run.ID, run.CreatedAt), run, nil
}

// logLineEntries adds each line's frame-history count; nil frameCounts means 0.
func logLineEntries(lines []logutil.LogLineRecord, frameCounts map[int64]int) []LogLineEntry {
	entries := make([]LogLineEntry, len(lines))
	for i, l := range lines {
		entries[i] = LogLineEntry{
			N:          l.LineNum,
			Ts:         l.UnixMs,
			Stream:     l.Stream,
			Text:       l.Text,
			FrameCount: frameCounts[l.LineNum],
		}
	}
	return entries
}

// runLogTail returns the last n lines. It fills an optional field of a successful
// response, so a read error is only logged.
func (srv *Server) runLogTail(run *model.Run, n int) []LogLineEntry {
	logPath := logutil.ResolveRunLogPath(srv.opts.LogDir, run.TaskName, run.ID, run.CreatedAt)
	lines, _, _, err := logutil.ReadLineRange(logPath, -int64(n), int64(n))
	if err != nil {
		slog.Warn("Failed to read log tail", "path", logPath, "err", err)
		return nil
	}
	return logLineEntries(lines, nil)
}

func (srv *Server) humaGetLogPage(ctx context.Context, input *LogPageInput) (*LogPageOutput, error) {
	logPath, run, err := srv.resolveLogPath(ctx, input.RunID)
	if err != nil {
		return nil, err
	}

	from := input.From
	limit := input.Limit
	if limit <= 0 {
		limit = LogPageDefaultLimit
	}
	if limit > LogPageMaxLimit {
		limit = LogPageMaxLimit
	}

	lines, firstAvailable, totalLines, readErr := logutil.ReadLineRange(logPath, from, limit)
	if readErr != nil {
		slog.Error("Failed to read log line range", "path", logPath, "err", readErr)
		return nil, huma.Error500InternalServerError("Failed to read log")
	}

	// Lets a viewer of a finished run see which lines have a frame history too.
	return &LogPageOutput{Body: LogPageBody{
		Lines:          logLineEntries(lines, logutil.ReadFrameHistoryCounts(logPath)),
		FirstAvailable: firstAvailable,
		TotalLines:     totalLines,
		Truncated:      firstAvailable > 0,
		Finalized:      run.Status.IsTerminal(),
	}}, nil
}

type LogLineHistoryInput struct {
	RunID      string `path:"runId" minLength:"26" maxLength:"26" pattern:"^[0-9A-HJKMNP-TV-Z]{26}$" doc:"Run ULID"`
	LineNumber int64  `path:"lineNumber" minimum:"0" doc:"Anchor line number to fetch frame history for"`
}

// LogLineHistoryBody holds the frames a progress bar or redraw went through,
// oldest first. Each is the whole region at that moment. The final state isn't
// included.
type LogLineHistoryBody struct {
	Frames [][]string `json:"frames" doc:"Prior whole-region frames, oldest first; each frame is one or more rows"`
}

type LogLineHistoryOutput struct {
	Body LogLineHistoryBody
}

func (srv *Server) humaGetLogLineHistory(ctx context.Context, input *LogLineHistoryInput) (*LogLineHistoryOutput, error) {
	logPath, _, err := srv.resolveLogPath(ctx, input.RunID)
	if err != nil {
		return nil, err
	}

	frames, _ := logutil.ReadFrameHistory(logPath, input.LineNumber)
	if frames == nil {
		frames = [][]string{}
	}
	return &LogLineHistoryOutput{Body: LogLineHistoryBody{Frames: frames}}, nil
}

// humaGetLogRaw streams, since a full log can be far larger than the JSON page
// caps.
func (srv *Server) humaGetLogRaw(ctx context.Context, input *LogRawInput) (*huma.StreamResponse, error) {
	logPath, _, err := srv.resolveLogPath(ctx, input.RunID)
	if err != nil {
		return nil, err
	}

	return &huma.StreamResponse{
		Body: func(sctx huma.Context) {
			sctx.SetHeader("Content-Type", "text/plain; charset=utf-8")
			sctx.SetStatus(http.StatusOK)
			if err := streamRawLog(sctx.BodyWriter(), logPath); err != nil {
				// The headers are sent, so this can't become a 500.
				slog.Error("Failed to stream raw log", "path", logPath, "err", err)
			}
		},
	}, nil
}

// streamRawLog sends the rotated segment (.log.prev), if any, and then the current
// one.
func streamRawLog(w io.Writer, logPath string) error {
	if err := copyLogSegment(w, logutil.PrevPath(logPath)); err != nil {
		return err
	}
	return copyLogSegment(w, logPath)
}

// copyLogSegment treats a missing segment as empty: no rotation or no output yet.
func copyLogSegment(w io.Writer, path string) error {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer f.Close()
	_, err = io.Copy(w, f)
	return err
}

// LogStreamInput is validated by huma against these tags.
type LogStreamInput struct {
	RunID       string `path:"runId" minLength:"26" maxLength:"26" pattern:"^[0-9A-HJKMNP-TV-Z]{26}$" doc:"Run ULID"`
	From        int64  `query:"from" default:"-1000" doc:"Anchor line number; 0 is the first line, negative values count from end (default -1000)"`
	ReplayLimit int64  `query:"replayLimit" minimum:"1" maximum:"50000" doc:"Cap on backfilled lines (default 5000)"`
	LastEventID string `header:"Last-Event-ID" doc:"Native SSE resume cursor; takes precedence over the from query"`
}

func (srv *Server) registerLogSSE(api huma.API) {
	sse.Register(api, huma.Operation{
		OperationID: "streamLog",
		Method:      http.MethodGet,
		Path:        "/api/runs/{runId}/log/stream",
		Summary:     "Stream a run's log lines as SSE",
		Description: "Server-Sent Events stream of absolute-line-numbered log entries. Replays history starting at `from` (or `Last-Event-ID + 1`), then follows live output until the run terminates.",
		Tags:        []string{"Logs"},
		Errors:      []int{http.StatusNotFound, http.StatusServiceUnavailable},
		Middlewares: srv.streamGate(api, srv.requireStreamableRun),
	}, map[string]any{
		"line":    logstream.LogLineSSEEvent{},
		"region":  logstream.LogRegionSSEEvent{},
		"rotated": logstream.LogRotatedEvent{},
		"dropped": logstream.LogDroppedEvent{},
		"done":    logstream.LogDoneEvent{},
	}, func(ctx context.Context, input *LogStreamInput, send sse.Sender) {
		ctx, cancelShutdown := srv.withShutdown(ctx)
		defer cancelShutdown()

		run, err := srv.getRunByID(ctx, input.RunID)
		if err != nil {
			if !errors.Is(err, errInvalidRunID) {
				slog.Error("Failed to get run", "run", input.RunID, "err", err)
			}
			return
		}

		logPath := logutil.ResolveRunLogPath(srv.opts.LogDir, run.TaskName, run.ID, run.CreatedAt)

		from := input.From
		if resume, ok := parseResumeID(input.LastEventID); ok {
			from = resume + 1
		}

		replay := input.ReplayLimit
		if replay <= 0 {
			replay = LogStreamReplayDefault
		}

		streamCtx, cancel := context.WithTimeout(ctx, LogStreamTimeout)
		defer cancel()

		logstream.Run(streamCtx, logstream.StreamConfig{
			Send:        send,
			LogPath:     logPath,
			RunID:       run.ID,
			Bus:         srv.opts.EventBus,
			DB:          srv.opts.DB,
			AnchorFrom:  from,
			ReplayLimit: replay,
			RunEnded:    run.Status.IsTerminal(),
		})
	})
}

// parseResumeID reads `Last-Event-ID`; ok is false when it is empty or malformed.
func parseResumeID(raw string) (int64, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}
