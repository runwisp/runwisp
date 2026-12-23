// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/crashguard"
	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/station/logarchive"
)

const (
	// logStreamInterval is how often a streaming run's new output is shipped.
	// A run that ends sooner never streams: its archive covers it.
	logStreamInterval = 5 * time.Second
	// logChunkMaxBytes caps one chunk's raw size; a firehose ships several per
	// tick.
	logChunkMaxBytes = 4 << 20
	logChunkBatch    = 20
	// logChunkRequestRetry spaces out asking again after a failed request.
	logChunkRequestRetry = 30 * time.Second
	logChunkPutTimeout   = 30 * time.Second
)

// chunkStream is one run's incremental upload, owned by its stream goroutine
// and, once that is gone, by StopStream.
type chunkStream struct {
	executionID string
	path        string
	file        *os.File
	off         int64
	stop        chan struct{}
	done        chan struct{}

	targets  []protocol.UploadTarget // for chunks chunk, chunk+1, ...
	chunk    int                     // next chunk to upload == chunks uploaded so far
	failedAt time.Time               // last failed upload:request
	stopped  bool                    // the station refused more targets, or a fresh one was refused too
	// renewed is set once targets were asked for again after a 401/403; a second
	// one before a chunk goes up stops the stream.
	renewed bool
}

// StartStream ships a running execution's log in chunks if its dispatch asked
// for that. A no-op otherwise.
func (u *LogUploader) StartStream(ctx context.Context, executionID, logFilePath string) {
	if !u.wantsStream(executionID) {
		return
	}
	s := &chunkStream{executionID: executionID, path: logFilePath, stop: make(chan struct{}), done: make(chan struct{})}
	u.mu.Lock()
	if _, running := u.streams[executionID]; running {
		u.mu.Unlock()
		return
	}
	u.streams[executionID] = s
	u.mu.Unlock()
	go u.runStream(ctx, s)
}

func (u *LogUploader) runStream(ctx context.Context, s *chunkStream) {
	defer crashguard.Guard()
	defer close(s.done)
	// The station refuses chunks for good until it has recorded the run, so wait.
	waitCtx, cancel := context.WithCancel(ctx)
	go func() {
		select {
		case <-s.stop:
			cancel()
		case <-waitCtx.Done():
		}
	}()
	err := u.applied(waitCtx, s.executionID)
	cancel()
	if err != nil {
		return
	}
	ticker := time.NewTicker(logStreamInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.stop:
			return
		case <-ticker.C:
			u.flushChunks(ctx, s, false)
		}
	}
}

// StopStream returns how many chunks were uploaded, nil when the run never
// streamed. It ships the tail too, so the chunks hold the whole log should the
// archive fail.
func (u *LogUploader) StopStream(ctx context.Context, executionID string) *int {
	u.mu.Lock()
	s, ok := u.streams[executionID]
	delete(u.streams, executionID)
	u.mu.Unlock()
	if !ok {
		return nil
	}
	close(s.stop)
	<-s.done
	if s.chunk > 0 {
		u.flushChunks(ctx, s, true)
	}
	if s.file != nil {
		_ = s.file.Close()
	}
	return new(s.chunk)
}

// errSegmentSkipped means the log rotated twice since the last read: a segment
// is gone, so the chunks would have a hole.
var errSegmentSkipped = errors.New("log rotated past the held segment")

// flushChunks uploads everything new. A failed upload leaves the offset alone,
// so the next tick retries the chunk.
func (u *LogUploader) flushChunks(ctx context.Context, s *chunkStream, final bool) {
	for !s.stopped {
		data, rotated, err := s.next(final)
		if err != nil {
			s.readFailed(err)
			return
		}
		if len(data) == 0 {
			if !rotated {
				return
			}
			_ = s.file.Close()
			s.file, s.off = nil, 0
			continue
		}
		target, ok := u.nextTarget(ctx, s)
		if !ok {
			return
		}
		putCtx, cancel := context.WithTimeout(ctx, logChunkPutTimeout)
		_, err = logarchive.PutChunk(putCtx, u.httpClient, logarchive.Target{URL: target.URL, Method: target.Method, Headers: target.Headers}, data, u.insecure)
		cancel()
		if err != nil {
			slog.Warn("log chunk upload failed", "executionId", s.executionID, "err", err)
			if !s.renewAfter(err) {
				return
			}
			continue
		}
		s.off += int64(len(data))
		s.chunk++
		s.targets = s.targets[1:]
		s.renewed = false
	}
}

// readFailed logs a failed read. A skipped segment stops the stream: the
// archive holds what is still on disk.
func (s *chunkStream) readFailed(err error) {
	if errors.Is(err, errSegmentSkipped) {
		slog.Info("log rotated faster than it streamed; leaving the rest to the archive", "executionId", s.executionID)
		s.stopped = true
		return
	}
	slog.Debug("log stream read failed", "executionId", s.executionID, "err", err)
}

// renewAfter reports whether to ask for fresh targets now. Only a first 401/403
// (an expired or revoked link) does; a second in a row stops the stream, and
// anything else is retried with the same target.
func (s *chunkStream) renewAfter(err error) bool {
	if !authRefused(err) {
		return false
	}
	s.targets = nil
	if s.renewed {
		s.stopped = true
		return false
	}
	s.renewed = true
	return true
}

func authRefused(err error) bool {
	perm, ok := errors.AsType[*logarchive.PermanentError](err)
	return ok && (perm.StatusCode == http.StatusUnauthorized || perm.StatusCode == http.StatusForbidden)
}

// next reads the next chunk. Unless final it ends at a complete line; only a
// line longer than a whole chunk is cut. rotated means the path now names
// another file: the held handle still reads the old one to its end first.
func (s *chunkStream) next(final bool) ([]byte, bool, error) {
	if s.file == nil {
		f, err := os.Open(s.path)
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		s.file = f
	}
	rotated := false
	want := int64(logChunkMaxBytes)
	if held, err := s.file.Stat(); err == nil {
		if rotated, err = s.rotated(held); err != nil {
			return nil, true, err
		}
		// Size the buffer to what is there: most ticks find a few lines or none.
		want = min(want, held.Size()-s.off)
	}
	if want <= 0 {
		return nil, rotated, nil
	}
	buf := make([]byte, want)
	n, err := s.file.ReadAt(buf, s.off)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, rotated, err
	}
	buf = buf[:n]
	if !final {
		if end := bytes.LastIndexByte(buf, '\n') + 1; end > 0 || (!rotated && n < logChunkMaxBytes) {
			buf = buf[:end]
		}
	}
	return buf, rotated, nil
}

// rotated reports whether the log path names another file than held. If held
// isn't .prev either, it was rotated twice: errSegmentSkipped.
func (s *chunkStream) rotated(held os.FileInfo) (bool, error) {
	cur, err := os.Stat(s.path)
	if err != nil || os.SameFile(held, cur) {
		return false, nil
	}
	if prev, err := os.Stat(logutil.PrevPath(s.path)); err != nil || !os.SameFile(held, prev) {
		return true, errSegmentSkipped
	}
	return true, nil
}

// nextTarget returns the target for the next chunk, asking for a batch when
// none is left. An empty batch or a final refusal stops the stream.
func (u *LogUploader) nextTarget(ctx context.Context, s *chunkStream) (protocol.UploadTarget, bool) {
	s.dropMismatched()
	if len(s.targets) == 0 && !s.stopped && time.Since(s.failedAt) >= logChunkRequestRetry {
		res, err := u.ask(ctx, protocol.UploadRequest{ExecutionID: s.executionID, Purpose: protocol.UploadPurposeLogChunk, FromChunk: s.chunk, Count: logChunkBatch})
		switch se, isStation := errors.AsType[*StationError](err); {
		case err == nil:
			s.targets = res.Uploads
			s.stopped = len(res.Uploads) == 0
			if s.dropMismatched(); len(s.targets) == 0 {
				s.failedAt = time.Now()
			}
		case isStation && !se.Retryable:
			s.stopped = true
		default:
			s.failedAt = time.Now()
		}
	}
	if len(s.targets) == 0 {
		return protocol.UploadTarget{}, false
	}
	return s.targets[0], true
}

func (s *chunkStream) dropMismatched() {
	for len(s.targets) > 0 && (s.targets[0].Chunk == nil || *s.targets[0].Chunk != s.chunk) {
		s.targets = s.targets[1:]
	}
}
