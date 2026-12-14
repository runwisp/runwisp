// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/station/stationtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runLog is a run whose log the test writes line by line, like the executor:
// to disk first, then (optionally) published on the bus.
type runLog struct {
	run    *model.Run
	path   string
	writer *executor.LogWriter
	bus    *events.Bus
}

func newRunLog(t *testing.T, h *harness, executionID string) *runLog {
	t.Helper()
	run := finishedRun(executionID, "job")
	run.Status, run.EndReason, run.EndedAt = model.PhaseRunning, nil, nil
	return openRunLog(t, h, run)
}

// openRunLog stores run and opens its log for writing.
func openRunLog(t *testing.T, h *harness, run *model.Run) *runLog {
	t.Helper()
	h.runs.put(run)
	path := logutil.ResolveRunLogPath(h.logDir, run.TaskName, run.ID, run.CreatedAt)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	w, err := executor.NewLogWriter(executor.LogWriterOpts{LogPath: path, LogDir: h.logDir})
	require.NoError(t, err)
	t.Cleanup(func() { _ = w.Close() })
	return &runLog{run: run, path: path, writer: w, bus: h.bus}
}

// write appends lines from..to-1; publish says which of them go on the bus.
func (l *runLog) write(t *testing.T, from, to int64, publish func(n int64) bool) {
	t.Helper()
	for n := from; n < to; n++ {
		text := fmt.Sprintf("line %d", n)
		got, err := l.writer.WriteLineEvent(text, logutil.StreamStdout)
		require.NoError(t, err)
		require.Equal(t, n, got)
		if publish != nil && publish(n) {
			l.bus.Publish(events.EventLogLine, events.LogLineEvent{TaskName: l.run.TaskName, RunID: l.run.ID, LineNum: n, Text: text, Stream: logutil.StreamStdout})
		}
	}
}

// finish ends the run the way the runtime does: stored, then published.
func (l *runLog) finish(h *harness) {
	ended := finishedRun(*l.run.ExecutionID, l.run.TaskName)
	h.runs.put(ended)
	publishRun(h.bus, events.EventRunCompleted, ended)
}

// collectLines gathers log:lines for subscription id until it holds n lines.
func collectLines(t *testing.T, st *stationtest.Station, id string, n int) []protocol.LogLine {
	t.Helper()
	var lines []protocol.LogLine
	for len(lines) < n {
		frame := st.Wait(t, "log:lines", func(e protocol.Envelope) bool { return e.ReplyTo == id })
		var batch protocol.LogLines
		require.NoError(t, json.Unmarshal(frame.Data, &batch))
		require.Nil(t, batch.Gap, "no gap expected")
		lines = append(lines, batch.Lines...)
	}
	return lines
}

func lineNumbers(lines []protocol.LogLine) []int64 {
	out := make([]int64, len(lines))
	for i, l := range lines {
		out[i] = l.N
	}
	return out
}

func TestLogSubscribe_ReplayThenLiveWithoutGapOrOverlap(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	log := newRunLog(t, h, "e1")
	log.write(t, 0, 5, nil)
	h.start(t)

	id := st.Command(t, "log:subscribe", protocol.LogSubscribe{ExecutionID: "e1", FromLine: 0, Follow: true})
	replayed := collectLines(t, st, id, 5)
	assert.Equal(t, []int64{0, 1, 2, 3, 4}, lineNumbers(replayed))

	// Live: line 5 arrives on the bus; 6-8 never do (dropped from a full
	// buffer, say), so the subscription reads them back from disk when 9
	// shows up.
	log.write(t, 5, 10, func(n int64) bool { return n == 5 || n == 9 })
	live := collectLines(t, st, id, 5)
	assert.Equal(t, []int64{5, 6, 7, 8, 9}, lineNumbers(live))
	assert.Equal(t, "line 7", live[2].Text)

	log.write(t, 10, 12, nil) // written, never published, before the run ends
	log.finish(h)
	tail := collectLines(t, st, id, 2)
	assert.Equal(t, []int64{10, 11}, lineNumbers(tail))

	var res protocol.LogSubscribeResult
	require.True(t, st.Result(t, id, &res).Ok)
	assert.Equal(t, protocol.LogSubscribeResult{NextLine: 12, Stopped: protocol.LogSubscribeStopDone}, res)
}

func TestLogSubscribe_LimitWithoutFollow(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	log := newRunLog(t, h, "e1")
	log.write(t, 0, 6, nil)
	h.start(t)

	id := st.Command(t, "log:subscribe", protocol.LogSubscribe{ExecutionID: "e1", FromLine: 2, Limit: 2})
	assert.Equal(t, []int64{2, 3}, lineNumbers(collectLines(t, st, id, 2)))
	var res protocol.LogSubscribeResult
	require.True(t, st.Result(t, id, &res).Ok)
	assert.Equal(t, protocol.LogSubscribeResult{NextLine: 4, Stopped: protocol.LogSubscribeStopLimit}, res)
}

// A negative fromLine asks for a tail: the last -fromLine lines on disk.
func TestLogSubscribe_NegativeFromLineIsATail(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	log := newRunLog(t, h, "e1")
	log.write(t, 0, 6, nil)
	h.start(t)

	id := st.Command(t, "log:subscribe", protocol.LogSubscribe{ExecutionID: "e1", FromLine: -2})
	assert.Equal(t, []int64{4, 5}, lineNumbers(collectLines(t, st, id, 2)))
	var res protocol.LogSubscribeResult
	require.True(t, st.Result(t, id, &res).Ok)
	assert.Equal(t, int64(6), res.NextLine)
}

func TestLogSubscribe_CancelEndsWithResult(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	log := newRunLog(t, h, "e1")
	log.write(t, 0, 3, nil)
	h.start(t)

	id := st.Command(t, "log:subscribe", protocol.LogSubscribe{ExecutionID: "e1", Follow: true})
	collectLines(t, st, id, 3)
	st.Send(t, "cancel", "", protocol.Cancel{Command: id})
	var res protocol.LogSubscribeResult
	require.True(t, st.Result(t, id, &res).Ok)
	assert.Equal(t, protocol.LogSubscribeResult{NextLine: 3, Stopped: protocol.LogSubscribeStopCancelled}, res)
}

// A command id still running can't be reused: the second command is refused
// and the first one keeps its cancel.
func TestLogSubscribe_ReusedIDIsRefused(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	log := newRunLog(t, h, "e1")
	log.write(t, 0, 3, nil)
	h.start(t)

	id := st.Command(t, "log:subscribe", protocol.LogSubscribe{ExecutionID: "e1", Follow: true})
	collectLines(t, st, id, 3)
	st.Send(t, "log:subscribe", id, protocol.LogSubscribe{ExecutionID: "e1", Follow: true})
	res := st.Result(t, id, nil)
	require.NotNil(t, res.Error)
	assert.Equal(t, protocol.ErrorCodeInvalid, res.Error.Code)

	st.Send(t, "cancel", "", protocol.Cancel{Command: id})
	var first protocol.LogSubscribeResult
	require.True(t, st.Result(t, id, &first).Ok)
	assert.Equal(t, protocol.LogSubscribeStopCancelled, first.Stopped)
}

func TestLogSubscribe_UnknownExecution(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	h.start(t)

	id := st.Command(t, "log:subscribe", protocol.LogSubscribe{ExecutionID: "nope", Follow: true})
	res := st.Result(t, id, nil)
	require.NotNil(t, res.Error)
	assert.Equal(t, protocol.ErrorCodeNotFound, res.Error.Code)
}

func TestLogSearch(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	log := newRunLog(t, h, "e1")
	log.write(t, 0, 20, nil)
	h.start(t)

	literal := []protocol.LogSearchTerm{{Parts: []string{"line 1"}, Start: protocol.TermAnchorAny, End: protocol.TermAnchorAny}}
	hits, res := grepResult(t, st, protocol.LogSearch{ExecutionID: "e1", Terms: literal, MaxHits: 3, TimeoutMs: 5000})
	assert.Equal(t, []string{"e1:line 1", "e1:line 10", "e1:line 11"}, hitLines(hits))
	assert.Equal(t, protocol.LogSearchStopMaxHits, res.Stopped)
	assert.Equal(t, int64(12), res.NextLine)

	// Resuming at nextLine finds the rest; a regex matches instead of terms.
	hits, res = grepResult(t, st, protocol.LogSearch{ExecutionID: "e1", Regex: `LINE 1\d`, FromLine: 12, MaxHits: 100, TimeoutMs: 5000})
	assert.Equal(t, []string{"e1:line 12", "e1:line 13", "e1:line 14", "e1:line 15", "e1:line 16", "e1:line 17", "e1:line 18", "e1:line 19"}, hitLines(hits))
	assert.Equal(t, protocol.LogSearchStopDone, res.Stopped)
	assert.Zero(t, res.NextLine)
	assert.Equal(t, protocol.LogSearchProgress{RunsScanned: 1, RunsTotal: 1, BytesScanned: res.Progress.BytesScanned}, *res.Progress)

	// Before-context reaches back past fromLine.
	hits, _ = grepResult(t, st, protocol.LogSearch{ExecutionID: "e1", Regex: `line 12$`, FromLine: 12, Context: 2, MaxHits: 1, TimeoutMs: 5000})
	require.Len(t, hits, 1)
	require.Len(t, hits[0].Before, 2)
	assert.Equal(t, []int64{10, 11}, []int64{hits[0].Before[0].N, hits[0].Before[1].N})

	id := st.Command(t, "log:search", protocol.LogSearch{ExecutionID: "e1", Regex: "(", MaxHits: 1, TimeoutMs: 1000})
	bad := st.Result(t, id, nil)
	require.NotNil(t, bad.Error)
	assert.Equal(t, protocol.ErrorCodeInvalid, bad.Error.Code)

	id = st.Command(t, "log:search", protocol.LogSearch{ExecutionID: "nope", Terms: literal, MaxHits: 1, TimeoutMs: 1000})
	bad = st.Result(t, id, nil)
	require.NotNil(t, bad.Error)
	assert.Equal(t, protocol.ErrorCodeNotFound, bad.Error.Code)
}

// uploadTarget is an upload endpoint that records what it received.
type uploadTarget struct {
	srv *httptest.Server

	mu      sync.Mutex
	method  string
	headers http.Header
	body    string
	puts    int
	// refuse answers this many puts with 403 before accepting again.
	refuse int
}

func newUploadTarget(t *testing.T) *uploadTarget {
	u := &uploadTarget{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		zr, err := gzip.NewReader(r.Body)
		var body []byte
		if err == nil {
			body, _ = io.ReadAll(zr)
		}
		u.mu.Lock()
		defer u.mu.Unlock()
		if u.refuse > 0 {
			u.refuse--
			w.WriteHeader(http.StatusForbidden)
			return
		}
		u.method, u.headers, u.body = r.Method, r.Header.Clone(), string(body)
		u.puts++
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(u.srv.Close)
	return u
}

// answerUploads makes st hand out targets on u for every upload:request.
func answerUploads(st *stationtest.Station, u *uploadTarget, archive bool) {
	st.Answer = func(env protocol.Envelope) (any, *protocol.ErrorInfo) {
		if env.Type != "upload:request" {
			return nil, nil
		}
		var req protocol.UploadRequest
		_ = json.Unmarshal(env.Data, &req)
		res := protocol.UploadRequestResult{Uploads: []protocol.UploadTarget{}}
		switch {
		case req.Purpose == protocol.UploadPurposeLogArchive && archive:
			res.Uploads = append(res.Uploads, protocol.UploadTarget{URL: u.srv.URL + "/logs/" + req.ExecutionID, Method: "PUT", Headers: map[string]string{"X-Sig": "abc"}, Key: "logs/" + req.ExecutionID + ".gz"})
		case req.Purpose == protocol.UploadPurposeLogChunk:
			for i := range 2 {
				chunk := req.FromChunk + i
				res.Uploads = append(res.Uploads, protocol.UploadTarget{Chunk: new(chunk), URL: fmt.Sprintf("%s/chunks/%s/%d", u.srv.URL, req.ExecutionID, chunk), Method: "PUT", Key: fmt.Sprintf("chunk-%d", chunk)})
			}
		}
		return res, nil
	}
}

func TestUpload_ArchiveAfterFinishSendsSecondUpdate(t *testing.T) {
	st := stationtest.New(t)
	st.AutoAck = true
	target := newUploadTarget(t)
	answerUploads(st, target, true)
	h := newHarness(t, st, nil)
	log := newRunLog(t, h, "e1")
	log.write(t, 0, 2, nil)
	require.NoError(t, h.client.uploader.RegisterDispatch(t.Context(), "e1", false))
	h.start(t)

	// The update with the key is stored while the pending record and the log
	// are still there: a crash in between uploads again, never loses the key.
	var keptUntilStored atomic.Bool
	h.client.uploader.emit = func(u *protocol.ExecutionUpdate) {
		_, err := os.Stat(log.path)
		keptUntilStored.Store(h.client.uploader.isPending("e1") && err == nil)
		h.client.appendUpdate(u)
	}
	log.finish(h)
	first := stationtest.Decode[protocol.ExecutionUpdate](t, st, "execution:update", nil)
	assert.Nil(t, first.Log, "the outcome goes out before the upload")
	req := stationtest.Decode[protocol.UploadRequest](t, st, "upload:request", nil)
	assert.Equal(t, protocol.UploadRequest{ExecutionID: "e1", Purpose: protocol.UploadPurposeLogArchive}, req)
	second := stationtest.Decode[protocol.ExecutionUpdate](t, st, "execution:update", nil)
	require.NotNil(t, second.Log)
	assert.Equal(t, "logs/e1.gz", second.Log.Key)
	assert.Positive(t, second.Log.Bytes)
	assert.Equal(t, protocol.ExecutionStatusFinished, second.Status)
	assert.Equal(t, first.Reason, second.Reason)
	assert.True(t, keptUntilStored.Load())

	target.mu.Lock()
	assert.Equal(t, "PUT", target.method)
	assert.Equal(t, "abc", target.headers.Get("X-Sig"))
	assert.Empty(t, target.headers.Get("Content-Encoding"), "a target's headers are sent exactly")
	assert.Contains(t, target.body, "line 1")
	target.mu.Unlock()
	// Right after the update is stored.
	require.Eventually(t, func() bool {
		_, statErr := os.Stat(log.path)
		pending, err := h.db.ListPendingLogUploads(t.Context())
		return errors.Is(statErr, os.ErrNotExist) && err == nil && len(pending) == 0
	}, stationtest.WaitTimeout, 10*time.Millisecond, "an archived log is removed locally, and no longer pending")
}

// The station answers upload:request for a run it hasn't recorded with a final
// not_found, so the archive waits until the station acked the run's update.
func TestUpload_ArchiveWaitsForTheRunsUpdateAck(t *testing.T) {
	st := stationtest.New(t)
	target := newUploadTarget(t)
	answerUploads(st, target, true)
	h := newHarness(t, st, nil)
	log := newRunLog(t, h, "e1")
	log.write(t, 0, 2, nil)
	require.NoError(t, h.client.uploader.RegisterDispatch(t.Context(), "e1", false))
	// A dispatched run is tracked until its finished update is stored, which
	// keeps the welcome's RetryPending off it; without this the test races it.
	h.client.tracker.TrackRunning("e1")
	h.start(t)

	log.finish(h)
	update := stationtest.Decode[protocol.ExecutionUpdate](t, st, "execution:update", nil)
	assert.Never(t, func() bool { return st.Count("upload:request") > 0 }, 300*time.Millisecond, 10*time.Millisecond,
		"no upload:request before the update is acked")

	st.Send(t, "ack", "", protocol.Ack{Seq: update.Seq})
	req := stationtest.Decode[protocol.UploadRequest](t, st, "upload:request", nil)
	assert.Equal(t, "e1", req.ExecutionID)
}

// A busy station gets asked again with backoff on the same connection.
func TestUpload_BusyArchiveRetriedWithoutReconnect(t *testing.T) {
	st := stationtest.New(t)
	st.AutoAck = true
	target := newUploadTarget(t)
	answerUploads(st, target, true)
	answer := st.Answer
	var busy atomic.Bool
	st.Answer = func(env protocol.Envelope) (any, *protocol.ErrorInfo) {
		if env.Type == "upload:request" && !busy.Swap(true) {
			return nil, &protocol.ErrorInfo{Code: protocol.ErrorCodeBusy, Message: "try again shortly", Retryable: true}
		}
		return answer(env)
	}
	h := newHarness(t, st, nil)
	log := newRunLog(t, h, "e1")
	log.write(t, 0, 2, nil)
	require.NoError(t, h.client.uploader.RegisterDispatch(t.Context(), "e1", false))
	h.start(t)

	log.finish(h)
	archived := stationtest.Decode[protocol.ExecutionUpdate](t, st, "execution:update", func(u protocol.ExecutionUpdate) bool { return u.Log != nil })
	assert.Equal(t, "logs/e1.gz", archived.Log.Key)
	assert.Equal(t, 2, st.Count("upload:request"))
	assert.Equal(t, 1, st.Count("hello"), "no reconnect")
	assertRemoved(t, log.path)
}

// An archive that couldn't be uploaded while the daemon was disconnected (or
// down) uploads after the next welcome.
func TestUpload_PendingArchiveRetriedAfterWelcome(t *testing.T) {
	st := stationtest.New(t)
	st.AutoAck = true
	target := newUploadTarget(t)
	answerUploads(st, target, true)
	h := newHarness(t, st, nil)
	log := newRunLog(t, h, "e1")
	log.write(t, 0, 2, nil)
	require.NoError(t, h.client.uploader.RegisterDispatch(t.Context(), "e1", false))
	h.runs.put(finishedRun("e1", "job"))

	// Not connected: the station can't hand out a target, the archive waits.
	assert.False(t, h.client.uploader.Archive(t.Context(), finishedRun("e1", "job"), nil))
	assert.FileExists(t, log.path)

	h.client.Recover(t.Context(), nil)
	h.start(t)
	stationtest.Decode[protocol.UploadRequest](t, st, "upload:request", nil)
	archived := stationtest.Decode[protocol.ExecutionUpdate](t, st, "execution:update", func(u protocol.ExecutionUpdate) bool { return u.Log != nil })
	assert.Equal(t, "logs/e1.gz", archived.Log.Key)
	assertRemoved(t, log.path)
}

func TestUpload_DeclinedArchiveKeepsTheLog(t *testing.T) {
	st := stationtest.New(t)
	st.AutoAck = true
	target := newUploadTarget(t)
	answerUploads(st, target, false)
	h := newHarness(t, st, nil)
	log := newRunLog(t, h, "e1")
	log.write(t, 0, 2, nil)
	require.NoError(t, h.client.uploader.RegisterDispatch(t.Context(), "e1", false))
	h.start(t)

	log.finish(h)
	stationtest.Decode[protocol.UploadRequest](t, st, "upload:request", nil)
	require.Eventually(t, func() bool {
		pending, err := h.db.ListPendingLogUploads(t.Context())
		return err == nil && len(pending) == 0
	}, stationtest.WaitTimeout, 10*time.Millisecond)
	assert.FileExists(t, log.path)
	// The outcome update is queued separately from the upload request, so wait
	// for it instead of assuming it already arrived.
	stationtest.Decode[protocol.ExecutionUpdate](t, st, "execution:update", nil)
	assert.Equal(t, 1, st.Count("execution:update"), "a declined archive sends no second update")
	assert.Zero(t, target.puts)
}

// A batch shorter than asked for is used up, then the stream asks again from
// the next chunk.
func TestLogStream_ShortBatchAsksAgain(t *testing.T) {
	st := stationtest.New(t)
	target := newUploadTarget(t)
	answerUploads(st, target, false)
	h := newHarness(t, st, nil)
	log := newRunLog(t, h, "e1")
	log.write(t, 0, 3, nil)
	h.start(t)

	s := &chunkStream{executionID: "e1", path: log.path}
	defer closeStream(s)
	h.client.uploader.flushChunks(t.Context(), s, false)
	req := stationtest.Decode[protocol.UploadRequest](t, st, "upload:request", nil)
	assert.Equal(t, protocol.UploadRequest{ExecutionID: "e1", Purpose: protocol.UploadPurposeLogChunk, Count: logChunkBatch}, req)
	assert.Equal(t, 1, s.chunk)
	require.Len(t, s.targets, 1, "the second target is kept for the next chunk")

	log.write(t, 3, 4, nil)
	h.client.uploader.flushChunks(t.Context(), s, false)
	assert.Equal(t, 2, s.chunk)
	log.write(t, 4, 5, nil)
	h.client.uploader.flushChunks(t.Context(), s, false)
	assert.Equal(t, 3, s.chunk, "the short batch ran out, so the stream asked again")
	assert.Equal(t, 2, st.Count("upload:request"))
	assert.False(t, s.stopped)
}

// An empty batch stops the stream for good.
func TestLogStream_EmptyBatchStops(t *testing.T) {
	st := stationtest.New(t)
	st.Answer = func(protocol.Envelope) (any, *protocol.ErrorInfo) {
		return protocol.UploadRequestResult{Uploads: []protocol.UploadTarget{}}, nil
	}
	h := newHarness(t, st, nil)
	log := newRunLog(t, h, "e1")
	log.write(t, 0, 3, nil)
	h.start(t)

	s := &chunkStream{executionID: "e1", path: log.path, chunk: 7}
	defer closeStream(s)
	h.client.uploader.flushChunks(t.Context(), s, false)
	assert.True(t, s.stopped)
	h.client.uploader.flushChunks(t.Context(), s, false)
	assert.Equal(t, 1, st.Count("upload:request"))
}

// A target that answers 403 (an expired link) makes the stream ask for fresh
// targets from the same chunk; a fresh one refused too stops it.
func TestLogStream_RefusedTargetIsRenewedOnce(t *testing.T) {
	st := stationtest.New(t)
	target := newUploadTarget(t)
	answerUploads(st, target, false)
	h := newHarness(t, st, nil)
	log := newRunLog(t, h, "e1")
	log.write(t, 0, 3, nil)
	h.start(t)

	s := &chunkStream{executionID: "e1", path: log.path}
	defer closeStream(s)
	target.mu.Lock()
	target.refuse = 1
	target.mu.Unlock()
	h.client.uploader.flushChunks(t.Context(), s, false)
	assert.Equal(t, 1, s.chunk, "the renewed target took chunk 0")
	assert.Equal(t, 2, st.Count("upload:request"))

	target.mu.Lock()
	target.refuse = 2
	target.mu.Unlock()
	log.write(t, 3, 4, nil)
	h.client.uploader.flushChunks(t.Context(), s, false)
	assert.True(t, s.stopped)
	assert.Equal(t, 1, s.chunk)
	assert.Equal(t, 3, st.Count("upload:request"))
}

// A target for another chunk than the one being sent is never used.
func TestLogStream_MismatchedTargetIsDropped(t *testing.T) {
	st := stationtest.New(t)
	target := newUploadTarget(t)
	st.Answer = func(protocol.Envelope) (any, *protocol.ErrorInfo) {
		return protocol.UploadRequestResult{Uploads: []protocol.UploadTarget{{Chunk: new(5), URL: target.srv.URL, Method: "PUT", Key: "c5"}}}, nil
	}
	h := newHarness(t, st, nil)
	log := newRunLog(t, h, "e1")
	log.write(t, 0, 3, nil)
	h.start(t)

	s := &chunkStream{executionID: "e1", path: log.path}
	defer closeStream(s)
	h.client.uploader.flushChunks(t.Context(), s, false)
	assert.Zero(t, s.chunk)
	assert.Empty(t, s.targets)
	assert.False(t, s.stopped)
	target.mu.Lock()
	assert.Zero(t, target.puts)
	target.mu.Unlock()
}

func closeStream(s *chunkStream) {
	if s.file != nil {
		_ = s.file.Close()
	}
}

// serviceRunLog is a running run of an instance of service "web", created at
// minute m, with lines lines already written. No dispatch created it, so it
// has no execution id: the station knows it by its run id.
func serviceRunLog(t *testing.T, h *harness, id string, instance, m int, lines int64) *runLog {
	t.Helper()
	created := time.Date(2026, 3, 4, 5, m, 0, 0, time.UTC)
	l := openRunLog(t, h, &model.Run{ID: id, TaskName: "web", InstanceIndex: instance, Status: model.PhaseRunning, CreatedAt: created, StartedAt: &created})
	l.write(t, 0, lines, nil)
	return l
}

func newServiceHarness(t *testing.T) (*stationtest.Station, *harness) {
	t.Helper()
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	h.runner.tasks["web"] = &model.Task{Name: "web", Kind: model.KindService, Instances: 2}
	h.runner.tasks["job"] = &model.Task{Name: "job"}
	return st, h
}

// A service instance's run is an execution named by its run id, task and
// instance; a local run of an ordinary task stays off the station.
func TestServiceRun_ReportedAsExecution(t *testing.T) {
	st, h := newServiceHarness(t)
	h.start(t)

	started := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	publishRun(h.bus, events.EventRunStarted, &model.Run{ID: "cli-run", TaskName: "job", Status: model.PhaseRunning, StartedAt: &started})
	publishRun(h.bus, events.EventRunStarted, &model.Run{ID: "r1", TaskName: "web", InstanceIndex: 1, Status: model.PhaseRunning, StartedAt: &started})

	up := stationtest.Decode[protocol.ExecutionUpdate](t, st, "execution:update", nil)
	assert.Equal(t, protocol.ExecutionUpdate{Seq: 1, ExecutionID: "r1", TaskName: "web", Instance: new(1), Status: protocol.ExecutionStatusRunning, StartedAt: started.UnixMilli()}, up)
	assert.Equal(t, 1, st.Count("execution:update"), "the CLI run is not reported")
	assert.True(t, h.client.tracker.Known("r1"))
	assert.True(t, h.client.uploader.isPending("r1"), "its log is archived when it ends")
}

func TestLogSubscribe_ServiceRunByRunID(t *testing.T) {
	st, h := newServiceHarness(t)
	serviceRunLog(t, h, "r1", 0, 1, 3)
	h.runs.put(&model.Run{ID: "cli-run", TaskName: "job", Status: model.PhaseRunning})
	h.start(t)

	id := st.Command(t, "log:subscribe", protocol.LogSubscribe{ExecutionID: "r1", Limit: 3})
	assert.Equal(t, []int64{0, 1, 2}, lineNumbers(collectLines(t, st, id, 3)))
	require.True(t, st.Result(t, id, nil).Ok)

	id = st.Command(t, "log:subscribe", protocol.LogSubscribe{ExecutionID: "cli-run"})
	res := st.Result(t, id, nil)
	require.NotNil(t, res.Error, "a run no dispatch created is a service's or nobody's")
	assert.Equal(t, protocol.ErrorCodeNotFound, res.Error.Code)
}

// A service's logUpload decides what its runs upload: none keeps the log here
// and asks the station nothing; archive uploads it once the run ends.
func TestServiceRun_FollowsLogUpload(t *testing.T) {
	st, h := newServiceHarness(t)
	h.start(t)
	started := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

	h.client.handler.setServiceLogUpload("web", protocol.LogUploadNone)
	publishRun(h.bus, events.EventRunStarted, &model.Run{ID: "r1", TaskName: "web", Status: model.PhaseRunning, StartedAt: &started})
	stationtest.Decode[protocol.ExecutionUpdate](t, st, "execution:update", nil)
	assert.False(t, h.client.uploader.isPending("r1"), "logUpload none: nothing is archived")

	h.client.handler.setServiceLogUpload("web", protocol.LogUploadArchive)
	publishRun(h.bus, events.EventRunStarted, &model.Run{ID: "r2", TaskName: "web", Status: model.PhaseRunning, StartedAt: &started})
	stationtest.Decode[protocol.ExecutionUpdate](t, st, "execution:update", nil)
	assert.True(t, h.client.uploader.isPending("r2"))
	assert.False(t, h.client.uploader.wantsStream("r2"), "logUpload archive: no chunks while it runs")
}

// After a drop_old rotation the archive holds the `.prev` segment and the
// current one, names the line it starts at, and every local file of the run
// goes once it is uploaded.
func TestUpload_ArchiveAfterRotationIncludesPrevSegment(t *testing.T) {
	st := stationtest.New(t)
	st.AutoAck = true
	target := newUploadTarget(t)
	answerUploads(st, target, true)
	h := newHarness(t, st, nil)
	log := newRunLog(t, h, "e1")
	require.NoError(t, log.writer.Close())
	w, err := executor.NewLogWriter(executor.LogWriterOpts{LogPath: log.path, LogDir: h.logDir, MaxSize: 512, Overflow: model.LogOverflowDropOld})
	require.NoError(t, err)
	for n := range 300 {
		_, err := w.WriteLineEvent(fmt.Sprintf("line %d", n), logutil.StreamStdout)
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())
	meta := logutil.ReadLogMeta(log.path)
	require.Positive(t, meta.PrevStart, "two rotations, so .prev starts past line 0")
	first, _, _, err := logutil.ReadLineRange(log.path, meta.PrevStart, 1)
	require.NoError(t, err)
	require.Len(t, first, 1)
	prev, err := os.ReadFile(logutil.PrevPath(log.path))
	require.NoError(t, err)
	cur, err := os.ReadFile(log.path)
	require.NoError(t, err)
	require.NoError(t, h.client.uploader.RegisterDispatch(t.Context(), "e1", false))
	h.start(t)

	log.finish(h)
	archived := stationtest.Decode(t, st, "execution:update", func(u protocol.ExecutionUpdate) bool { return u.Log != nil })
	assert.Equal(t, meta.PrevStart, archived.Log.FirstLine)
	target.mu.Lock()
	assert.Equal(t, string(prev)+string(cur), target.body)
	head, _, _ := strings.Cut(target.body, "\n")
	assert.True(t, strings.HasSuffix(head, first[0].Text), "the archive starts at line firstLine: %q", head)
	target.mu.Unlock()
	assertRemoved(t, log.path, logutil.PrevPath(log.path), logutil.MetaPath(log.path))
}

// assertRemoved waits for an archived run's local log files to go: they are
// removed right after the update carrying the archive is stored.
func assertRemoved(t *testing.T, paths ...string) {
	t.Helper()
	require.Eventually(t, func() bool {
		for _, p := range paths {
			if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
				return false
			}
		}
		return true
	}, stationtest.WaitTimeout, 10*time.Millisecond, "an archived run keeps no local log file")
}

// A chunk ends at a line end even when a whole chunk's worth is waiting.
func TestLogStream_ChunkNeverSplitsALine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.log")
	line := strings.Repeat("x", 999) + "\n"
	require.NoError(t, os.WriteFile(path, []byte(strings.Repeat(line, logChunkMaxBytes/len(line)+10)), 0o600))
	s := &chunkStream{path: path}
	t.Cleanup(func() { _ = s.file.Close() })

	data, _, err := s.next(false)
	require.NoError(t, err)
	assert.Len(t, data, logChunkMaxBytes/len(line)*len(line))
	assert.Equal(t, byte('\n'), data[len(data)-1])
}

// One rotation is drained from .prev; a second one before the next read
// skipped a segment, so the stream stops rather than leave a hole.
func TestLogStream_SecondRotationStopsTheStream(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.log")
	prev := logutil.PrevPath(path)
	rotate := func(next string) {
		require.NoError(t, os.Rename(path, prev))
		require.NoError(t, os.WriteFile(path, []byte(next), 0o600))
	}
	require.NoError(t, os.WriteFile(path, []byte("a1\n"), 0o600))
	s := &chunkStream{path: path}
	t.Cleanup(func() { _ = s.file.Close() })
	data, _, err := s.next(false)
	require.NoError(t, err)
	s.off += int64(len(data))

	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, _ = f.WriteString("a2\n")
	_ = f.Close()
	rotate("b1\n")
	data, rotated, err := s.next(false)
	require.NoError(t, err)
	assert.True(t, rotated)
	assert.Equal(t, "a2\n", string(data), "the held segment drains from .prev")

	rotate("c1\n")
	_, _, err = s.next(false)
	require.ErrorIs(t, err, errSegmentSkipped, "b1 is gone")

	// A zero uploader: asking it for a target would panic.
	(&LogUploader{}).flushChunks(t.Context(), s, false)
	assert.True(t, s.stopped, "the archive carries the rest")
	assert.Zero(t, s.chunk, "no chunk went up")
}

// A line too long for a log:lines frame on its own is cut and marked
// truncated rather than failing the subscription.
func TestLogSubscription_CutsALineOverTheBudget(t *testing.T) {
	sub := &logSubscription{budget: 1000}
	require.True(t, sub.add(protocol.LogLine{N: 3, Text: strings.Repeat("<", 1000)}))
	require.Len(t, sub.batch, 1)
	line := sub.batch[0]
	assert.True(t, line.Truncated)
	raw, err := json.Marshal(line.Text)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(raw)-2+lineFrameOverhead, sub.budget)
	assert.Equal(t, int64(4), sub.next)
}

// jsonTextCut's size is never below what encoding/json writes.
func TestJSONTextCut_BoundsTheEncoding(t *testing.T) {
	for _, s := range []string{"plain", `a"b\c`, "<&>", "\x01\t\n", " é\xff", ""} {
		cut, n := jsonTextCut(s, 1<<20)
		assert.Equal(t, s, cut)
		raw, err := json.Marshal(s)
		require.NoError(t, err)
		assert.GreaterOrEqual(t, n, len(raw)-2, "%q", s)
	}
}

func TestLogSubscribe_TooManyInFlightIsBusy(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	newRunLog(t, h, "e1")
	h.start(t)

	for range maxAsyncCommands {
		st.Command(t, "log:subscribe", protocol.LogSubscribe{ExecutionID: "e1", Follow: true})
	}
	id := st.Command(t, "log:subscribe", protocol.LogSubscribe{ExecutionID: "e1", Follow: true})
	res := st.Result(t, id, nil)
	require.NotNil(t, res.Error)
	assert.Equal(t, protocol.ErrorCodeBusy, res.Error.Code)
}
