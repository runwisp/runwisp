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

// archiveTimeout caps one archive: asking for the target plus gzip and upload.
// Daemon logs are typically a few MB, so even a slow link finishes well under
// it; it keeps a misbehaving upload endpoint from wedging finalization.
const archiveTimeout = 90 * time.Second

// maxUploadRequests caps this daemon's upload:requests awaiting an answer.
// The station answers busy past 32 relays in flight on one connection
// (forwarder maxRelaysPerConn, shared with every other relayed request) and
// past 8 upload requests answered at once per org (dispatchmgmt
// maxOrgUploadRequests, shared with the org's other runners); staying well
// under both keeps a burst of finished runs from being turned away.
const maxUploadRequests = 4

// newUploadBackoff spaces out retrying an archive that failed transiently in
// one session: 1s, doubling to a minute. The jitter keeps a burst of runs
// refused at once from asking again in step.
func newUploadBackoff() *backoff.Exponential {
	return &backoff.Exponential{Initial: time.Second, Max: time.Minute, Multiplier: 2, Jitter: reconnectJitterFraction}
}

// uploadRequester asks the station for upload targets (upload:request).
type uploadRequester func(ctx context.Context, req protocol.UploadRequest) (protocol.UploadRequestResult, error)

// appliedWaiter blocks until the station has recorded an execution, or ctx
// ends (outbox.waitApplied).
type appliedWaiter func(ctx context.Context, executionID string) error

// LogUploader archives the logs of station executions to the targets the
// station hands out. Every dispatched execution is recorded in
// pending_log_uploads before its run starts and stays there until its archive
// is uploaded or the station declines it, so a crash or a dropped connection
// only delays the upload.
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
	// pending maps each execution awaiting its archive to whether its
	// dispatch asked for logUpload stream. The flag isn't persisted: a run a daemon
	// restart interrupted has nothing left to stream.
	pending   map[string]bool
	archiving map[string]bool // archives in flight, so two never race
	streams   map[string]*chunkStream
}

// NewLogUploader returns an uploader. logDir must match the executor's LogDir.
// now stamps the persisted records; request asks the station for targets,
// each execution's first request only once applied says the station has
// recorded it; emit stores the finished update carrying an archive.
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

// AllowInsecure lifts the https + public-IP upload guard
// (RUNWISP_STATION_ALLOW_INSECURE). Call before the first upload.
func (u *LogUploader) AllowInsecure() {
	u.insecure = true
	u.httpClient = logarchive.SafeClient(true, u.trusted)
}

// TrustHost exempts the station's own "host:port" (logarchive.HostPort) from
// the public-IP upload guard. Call before the first upload.
func (u *LogUploader) TrustHost(hostPort string) {
	u.trusted = hostPort
	u.httpClient = logarchive.SafeClient(u.insecure, hostPort)
}

// RegisterDispatch records that executionID's log is to be archived. stream
// asks for chunk uploads while the run goes (see StartStream).
func (u *LogUploader) RegisterDispatch(ctx context.Context, executionID string, stream bool) error {
	u.mu.Lock()
	u.pending[executionID] = stream
	u.mu.Unlock()
	if u.repo == nil {
		return nil
	}
	return u.repo.UpsertPendingLogUpload(ctx, model.PendingLogUpload{ExecutionID: executionID, InsertedAt: u.now().Unix()})
}

// LoadPending reads the recorded executions at boot and returns their ids.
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

// Archive uploads the finished run's log and stores the second finished
// update, which carries the archive. It reports false when there is nothing
// to report: the execution has no pending archive, its log is gone, the
// station declined it, or it failed and stays pending for RetryPending. A
// transient failure (busy, unavailable, a failed upload) is retried with
// backoff for as long as the session and ctx last. chunks is how many log
// chunks were uploaded, nil when unknown.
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

	// Before the timeout starts: the run's updates may queue behind many
	// others, and the station refuses a run it hasn't recorded for good.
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

// archiveOnce asks for a target and uploads the archive to it, within
// archiveTimeout. again means a transient failure (busy, unavailable, a
// failed upload) worth retrying in this session; the archive then stays
// pending either way.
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
	// The archive holds every line still on disk: after a drop_old rotation
	// that is the `.prev` segment plus the current one, and firstLine says
	// where it starts.
	segments, firstLine := logutil.Segments(logFilePath)
	size, err := logarchive.Archive(ctx, u.httpClient, logarchive.Target{URL: target.URL, Method: target.Method, Headers: target.Headers}, segments, u.insecure)
	if err != nil {
		// A fresh target may well work: an expired link, a network blip, a
		// server error. Any other refusal would repeat.
		if _, permanent := errors.AsType[*logarchive.PermanentError](err); permanent && !authRefused(err) {
			slog.Warn("log archive upload failed; retrying after the next reconnect", "executionId", executionID, "err", err)
			return false, false
		}
		slog.Debug("log archive upload failed; retrying", "executionId", executionID, "err", err)
		return false, true
	}

	// Stored before the pending record and the log go: a crash in between
	// then uploads the archive again rather than leave the station without
	// its key.
	if update := executionUpdate(run); update != nil {
		update.Log = &protocol.LogArchive{Key: target.Key, Bytes: size, Chunks: chunks, FirstLine: firstLine}
		u.emit(update)
	}
	u.forget(ctx, executionID)
	logutil.RemoveLogFiles(logFilePath)
	return true, false
}

// ask sends one upload:request, waiting for one of the maxUploadRequests
// slots first.
func (u *LogUploader) ask(ctx context.Context, req protocol.UploadRequest) (protocol.UploadRequestResult, error) {
	select {
	case u.slots <- struct{}{}:
	case <-ctx.Done():
		return protocol.UploadRequestResult{}, ctx.Err()
	}
	defer func() { <-u.slots }()
	return u.request(ctx, req)
}

// RetryPending uploads the archives still pending for finished runs, after a
// welcome; live reports the executions still accepted or running, whose runs
// may not even be stored yet.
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
	// Every pending id is the daemon's own: a dispatch's, or a service run's.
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

// isPending reports whether executionID's log still waits to be archived.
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

// forget drops an execution's pending archive, in memory and on disk.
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
