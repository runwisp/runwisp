// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/backoff"
	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/station/logarchive"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
)

// archiveTimeout keeps a misbehaving upload endpoint from wedging finalization.
// A log is typically a few MB, so even a slow link finishes well under it.
const archiveTimeout = 90 * time.Second

// maxUploadRequests caps the upload requests awaiting an answer. The station
// answers busy past 32 relayed requests per connection and 8 upload requests
// per org; staying well under both keeps a burst of finished runs from being
// refused.
const maxUploadRequests = 4

// newUploadBackoff retries an archive after 1s, doubling to a minute. The
// jitter keeps runs refused together from asking again in step.
func newUploadBackoff() *backoff.Exponential {
	return &backoff.Exponential{Initial: time.Second, Max: time.Minute, Multiplier: 2, Jitter: reconnectJitterFraction}
}

type uploadRequester func(ctx context.Context, req protocol.UploadRequest) (protocol.UploadRequestResult, error)

// appliedWaiter blocks until the station has recorded an execution.
type appliedWaiter func(ctx context.Context, executionID string) error

// LogUploader archives the logs of station executions. Each is recorded in
// pending_log_uploads before its run starts and stays until it is uploaded or
// declined, so a crash or a dropped connection only delays the upload.
type LogUploader struct {
	repo       storage.PendingLogUploadRepository
	runRepo    ExternalRunGetter
	logDir     string
	request    uploadRequester
	applied    appliedWaiter
	emit       func(*protocol.ExecutionUpdate) // stores an update (Client.appendUpdate)
	slots      chan struct{}                   // maxUploadRequests
	httpClient *http.Client
	insecure   bool
	trusted    string
	now        func() time.Time

	mu sync.Mutex
	// pending maps each execution awaiting its archive to whether to stream its
	// log. Not persisted: a run a restart interrupted has nothing left to stream.
	pending   map[string]bool
	archiving map[string]bool // archives in flight, so two never race
	streams   map[string]*chunkStream
}

// NewLogUploader returns an uploader. logDir must match the executor's. applied
// is awaited before an execution's first request; emit stores the finished
// update carrying the archive.
func NewLogUploader(repo storage.PendingLogUploadRepository, runRepo ExternalRunGetter, logDir string, now func() time.Time, request uploadRequester, applied appliedWaiter, emit func(*protocol.ExecutionUpdate)) *LogUploader {
	return &LogUploader{
		repo:       repo,
		runRepo:    runRepo,
		logDir:     logDir,
		request:    request,
		applied:    applied,
		emit:       emit,
		slots:      make(chan struct{}, maxUploadRequests),
		httpClient: logarchive.SafeClient(false, ""),
		now:        func() time.Time { return now().UTC() },
		pending:    map[string]bool{},
		archiving:  map[string]bool{},
		streams:    map[string]*chunkStream{},
	}
}

// AllowInsecure lifts the https and public-IP upload guard. Call it before the
// first upload.
func (u *LogUploader) AllowInsecure() {
	u.insecure = true
	u.httpClient = logarchive.SafeClient(true, u.trusted)
}

// TrustHost exempts the station's own "host:port" from the public-IP upload
// guard. Call it before the first upload.
func (u *LogUploader) TrustHost(hostPort string) {
	u.trusted = hostPort
	u.httpClient = logarchive.SafeClient(u.insecure, hostPort)
}

func (u *LogUploader) RegisterDispatch(ctx context.Context, executionID string, stream bool) error {
	u.mu.Lock()
	u.pending[executionID] = stream
	u.mu.Unlock()
	if u.repo == nil {
		return nil
	}
	return u.repo.UpsertPendingLogUpload(ctx, model.PendingLogUpload{ExecutionID: executionID, InsertedAt: u.now().Unix()})
}

func (u *LogUploader) LoadPending(ctx context.Context) []string {
	if u.repo == nil {
		return nil
	}
	recs, err := u.repo.ListPendingLogUploads(ctx)
	if err != nil {
		slog.Warn("failed to list pending log uploads", "err", err)
		return nil
	}
	ids := make([]string, 0, len(recs))
	u.mu.Lock()
	for _, rec := range recs {
		if _, ok := u.pending[rec.ExecutionID]; !ok {
			u.pending[rec.ExecutionID] = false
		}
		ids = append(ids, rec.ExecutionID)
	}
	u.mu.Unlock()
	return ids
}

// Archive uploads a finished run's log and stores a second finished update
// carrying it; it reports whether it did. Transient failures are retried while
// the session and ctx last. chunks is nil when unknown.
func (u *LogUploader) Archive(ctx context.Context, run *model.Run, chunks *int) bool {
	if run == nil {
		return false
	}
	executionID := executionIDOf(run)
	if !u.begin(executionID) {
		return false
	}
	defer u.end(executionID)

	logFilePath := logutil.ResolveRunLogPath(u.logDir, run.TaskName, run.ID, run.CreatedAt)
	if _, err := os.Stat(logFilePath); errors.Is(err, os.ErrNotExist) {
		u.forget(ctx, executionID)
		return false
	}

	// Before the timeout starts: the run's updates may queue behind many others,
	// and the station refuses for good a run it hasn't recorded.
	if err := u.applied(ctx, executionID); err != nil {
		slog.Info("log archive postponed until the station records the run", "executionId", executionID, "err", err)
		return false
	}
	retry := newUploadBackoff()
	for {
		archived, again := u.archiveOnce(ctx, run, logFilePath, chunks)
		if !again {
			return archived
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(retry.Next()):
		}
	}
}

// archiveOnce makes one attempt within archiveTimeout. again means a failure
// worth retrying in this session.
func (u *LogUploader) archiveOnce(ctx context.Context, run *model.Run, logFilePath string, chunks *int) (archived, again bool) {
	executionID := executionIDOf(run)
	ctx, cancel := context.WithTimeout(ctx, archiveTimeout)
	defer cancel()
	res, err := u.ask(ctx, protocol.UploadRequest{ExecutionID: executionID, Purpose: protocol.UploadPurposeLogArchive})
	if err != nil {
		se, isStation := errors.AsType[*StationError](err)
		switch {
		case isStation && !se.Retryable:
			slog.Warn("station refused the log archive; keeping the log here", "executionId", executionID, "err", err)
			u.forget(ctx, executionID)
			return false, false
		case errors.Is(err, errSessionClosed):
			slog.Info("log archive postponed until the station is reachable", "executionId", executionID, "err", err)
			return false, false
		}
		slog.Debug("log archive request failed; retrying", "executionId", executionID, "err", err)
		return false, true
	}
	if len(res.Uploads) == 0 {
		// No upload is allowed (the station's cap is reached): no retry.
		u.forget(ctx, executionID)
		return false, false
	}
	target := res.Uploads[0]
	// After a rotation the archive holds `.prev` plus the current file; firstLine
	// says where it starts.
	segments, firstLine := logutil.Segments(logFilePath)
	size, err := logarchive.Archive(ctx, u.httpClient, logarchive.Target{URL: target.URL, Method: target.Method, Headers: target.Headers}, segments, u.insecure)
	if err != nil {
		// A fresh target can fix an expired link, a network blip or a server error. Any
		// other refusal would repeat.
		if _, permanent := errors.AsType[*logarchive.PermanentError](err); permanent && !authRefused(err) {
			slog.Warn("log archive upload failed; retrying after the next reconnect", "executionId", executionID, "err", err)
			return false, false
		}
		slog.Debug("log archive upload failed; retrying", "executionId", executionID, "err", err)
		return false, true
	}

	// Before the pending record and the log go: a crash in between uploads again
	// rather than leave the station without the key.
	if update := executionUpdate(run); update != nil {
		update.Log = &protocol.LogArchive{Key: target.Key, Bytes: size, Chunks: chunks, FirstLine: firstLine}
		u.emit(update)
	}
	u.forget(ctx, executionID)
	logutil.RemoveLogFiles(logFilePath)
	return true, false
}

func (u *LogUploader) ask(ctx context.Context, req protocol.UploadRequest) (protocol.UploadRequestResult, error) {
	select {
	case u.slots <- struct{}{}:
	case <-ctx.Done():
		return protocol.UploadRequestResult{}, ctx.Err()
	}
	defer func() { <-u.slots }()
	return u.request(ctx, req)
}

// RetryPending uploads the archives still pending after a welcome. live reports
// executions still accepted or running, whose runs may not be stored yet.
func (u *LogUploader) RetryPending(ctx context.Context, live func(executionID string) bool) {
	u.mu.Lock()
	ids := make([]string, 0, len(u.pending))
	for id := range u.pending {
		if !u.archiving[id] && u.streams[id] == nil && !live(id) {
			ids = append(ids, id)
		}
	}
	u.mu.Unlock()
	slices.Sort(ids)

	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		u.retry(ctx, id)
	}
}

func (u *LogUploader) retry(ctx context.Context, id string) {
	run, err := findExecutionRun(ctx, u.runRepo, id, func(*model.Run) bool { return true })
	if errors.Is(err, storage.ErrNotFound) {
		slog.Info("dropping pending log archive: run not found", "executionId", id)
		u.forget(ctx, id)
		return
	}
	if err != nil || !run.Status.IsTerminal() {
		return
	}
	u.Archive(ctx, run, nil)
}

func (u *LogUploader) begin(executionID string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if _, ok := u.pending[executionID]; !ok || u.archiving[executionID] {
		return false
	}
	u.archiving[executionID] = true
	return true
}

func (u *LogUploader) end(executionID string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.archiving, executionID)
}

func (u *LogUploader) isPending(executionID string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	_, ok := u.pending[executionID]
	return ok
}

func (u *LogUploader) wantsStream(executionID string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.pending[executionID]
}

func (u *LogUploader) forget(ctx context.Context, executionID string) {
	u.mu.Lock()
	delete(u.pending, executionID)
	u.mu.Unlock()
	if u.repo != nil {
		if err := u.repo.DeletePendingLogUpload(context.WithoutCancel(ctx), executionID); err != nil {
			slog.Warn("failed to delete pending log upload row", "executionId", executionID, "err", err)
		}
	}
}
