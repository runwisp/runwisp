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
	// logChunkMaxBytes caps one chunk's raw size; a firehose ships several
	// chunks per tick instead of one huge upload.
	logChunkMaxBytes = 4 << 20
	// logChunkBatch is how many chunk targets one upload:request asks for.
	logChunkBatch = 20
	// logChunkRequestRetry spaces out asking again after a request failed
	// (typically while disconnected).
	logChunkRequestRetry = 30 * time.Second
	logChunkPutTimeout   = 30 * time.Second
)

// chunkStream is one streaming run's incremental upload. It is owned by its
// stream goroutine, and by StopStream once that goroutine is gone.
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
	// renewed is set when the targets were dropped after a 401/403 and asked
	// for again; a second 401/403 before a chunk goes up stops the stream.
	renewed bool
}

// StartStream begins shipping a running execution's log in chunks when its
// dispatch asked for logUpload stream. A no-op otherwise, or when already streaming.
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
	// No chunk is asked for before the station has recorded the run (it would
	// refuse it for good); a stream stopped meanwhile leaves it to the archive.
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

// StopStream ends executionID's stream and returns how many chunks were
// uploaded, nil when the run never streamed. A stream that already shipped
// something ships its tail too, so the chunks alone hold the whole log should
// the archive fail.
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

// errSegmentSkipped means the log rotated more than once since the last read:
// the segment in between is gone, so chunks would have a hole.
var errSegmentSkipped = errors.New("log rotated past the held segment")

// flushChunks uploads everything new in the log file, one chunk per target.
// A failed upload leaves the offset alone so the next tick retries the chunk.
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
			// The old segment is drained; continue with the new file.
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

// renewAfter handles a failed chunk upload; true means ask for fresh targets
// from the same chunk now. Only a first 401/403 (the signed link expired or
// was revoked) does: a second one in a row stops the stream, and any other
// failure is retried with the same target next tick.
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

// authRefused reports an upload the target answered 401 or 403.
func authRefused(err error) bool {
	perm, ok := errors.AsType[*logarchive.PermanentError](err)
	return ok && (perm.StatusCode == http.StatusUnauthorized || perm.StatusCode == http.StatusForbidden)
}

// next reads the next chunk from the held log file. Unless final, it stops at
// the last complete line so a chunk never splits one; only a single line
// longer than a whole chunk is cut. rotated reports that the
// log path now names a different file (drop_old moved this one to .prev): the
// held handle still reads the old segment to its end before switching. A
// held file that isn't .prev either was rotated away twice:
// errSegmentSkipped.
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

// rotated reports whether the log path names another file than held, the
// file the stream holds: errSegmentSkipped unless held is now .prev.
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

// nextTarget returns the target for the next chunk, asking the station for a
// batch when none is left. A short batch only means asking again once it runs
// out; an empty one or a non-retryable error stops the stream. A target for
// any chunk but the one being sent is dropped.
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

// dropMismatched drops leading targets that aren't for the chunk being sent.
func (s *chunkStream) dropMismatched() {
	for len(s.targets) > 0 && (s.targets[0].Chunk == nil || *s.targets[0].Chunk != s.chunk) {
		s.targets = s.targets[1:]
	}
}
