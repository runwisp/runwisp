// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
)

type InboundHandler struct {
	taskManager  TaskRunner
	runRepo      ExternalRunGetter
	logDir       string
	availMu      sync.Mutex // guards availability, re-probed on each connect
	availability executor.Availability
	// localTasks makes Config availability live; nil keeps the boot-time value.
	localTasks       *runtime.TaskRegistry
	appendUpdate     func(*protocol.ExecutionUpdate)
	uploader         *LogUploader
	tracker          *ExecutionTracker
	now              func() time.Time
	svcLogMu         sync.Mutex
	serviceLogUpload map[string]protocol.LogUpload
}

type InboundHandlerDeps struct {
	TaskManager  TaskRunner
	RunRepo      ExternalRunGetter
	LogDir       string
	Availability executor.Availability
	LocalTasks   *runtime.TaskRegistry
	AppendUpdate func(*protocol.ExecutionUpdate)
	Uploader     *LogUploader
	Tracker      *ExecutionTracker
	// Now is the clock early stops are timed by; nil is time.Now.
	Now func() time.Time
}

func NewInboundHandler(deps InboundHandlerDeps) *InboundHandler {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	return &InboundHandler{
		taskManager:  deps.TaskManager,
		runRepo:      deps.RunRepo,
		logDir:       deps.LogDir,
		availability: deps.Availability,
		localTasks:   deps.LocalTasks,
		appendUpdate: deps.AppendUpdate,
		uploader:     deps.Uploader,
		tracker:      deps.Tracker,
		now:          deps.Now,
	}
}

func (h *InboundHandler) setAvailability(avail executor.Availability) {
	h.availMu.Lock()
	h.availability = avail
	h.availMu.Unlock()
}

// liveAvailability recomputes Config from the current TOML tasks, which a
// reload changes. RUNWISP_ALLOW=station-dispatch fixes the other types at boot,
// except that container and compose are probed again on each connect.
func (h *InboundHandler) liveAvailability() executor.Availability {
	h.availMu.Lock()
	avail := h.availability
	h.availMu.Unlock()
	if h.localTasks != nil {
		avail.Config = executor.ConfigStatus(h.localTasks.Len() > 0)
	}
	return avail
}

// HandleExecutionDispatch triggers a dispatched execution. A nil error means
// accepted; progress follows as execution updates.
func (h *InboundHandler) HandleExecutionDispatch(ctx context.Context, d protocol.ExecutionDispatch) error {
	executionID, err := requireExecutionID(d.ExecutionID)
	if err != nil {
		return err
	}
	if err := checkStationID("taskId", d.TaskID); err != nil {
		return err
	}
	if d.LogUpload == "" {
		return newError(protocol.ErrorCodeInvalid, "logUpload is required")
	}
	if err := knownEnum("logUpload", d.LogUpload, protocol.LogUploadValues); err != nil {
		return err
	}

	// The stop overtook this dispatch: accept it and finish it at once.
	if h.tracker.StoppedEarly(executionID, h.now()) {
		slog.Info("dispatched execution was stopped before it arrived", "executionId", executionID)
		h.appendUpdate(h.stoppedBeforeDispatch(executionID, d))
		return nil
	}

	// The station re-sends a dispatch whose result it never got. A known execution
	// is accepted again without a second run.
	if h.isDuplicateDispatch(ctx, executionID) {
		slog.Info("duplicate execution dispatch accepted again", "executionId", executionID)
		return nil
	}

	// Before the run starts: a crash after the trigger would otherwise leave a log
	// nobody uploads.
	if d.LogUpload != protocol.LogUploadNone {
		if err := h.uploader.RegisterDispatch(ctx, executionID, d.LogUpload == protocol.LogUploadStream); err != nil {
			slog.Warn("failed to record the execution's log for archival", "executionId", executionID, "err", err)
		}
	}

	taskName, overlay, err := h.resolveDispatchTask(d)
	if err != nil {
		h.tracker.Release(executionID)
		h.uploader.forget(ctx, executionID)
		return err
	}

	run, err := h.taskManager.TriggerRunWithOptions(taskName, runtime.TriggerRunOptions{
		TriggeredBy: model.TriggeredByStation,
		ExecutionID: executionID,
		// Plain strings only: every supplied key is present, absent keys use the
		// default.
		Params:  model.PointerValues(d.Inputs),
		Overlay: overlay,
	})
	if err != nil {
		if run != nil {
			// It ended before it started (skipped, queue full); its finished update says
			// why.
			slog.Info("dispatched execution ended before it started", "executionId", executionID, "reason", err)
			return nil
		}
		h.tracker.Release(executionID)
		h.uploader.forget(ctx, executionID)
		return managerError(err)
	}

	slog.Info("execution dispatched", "executionId", executionID, "task", taskName)
	return nil
}

// stoppedBeforeDispatch is the finished update of a dispatch whose stop came
// first. Nothing ran, so it has no start, exit code or log.
func (h *InboundHandler) stoppedBeforeDispatch(executionID string, d protocol.ExecutionDispatch) *protocol.ExecutionUpdate {
	task := &model.Task{}
	if def, err := parseSpec(d.Spec); err == nil {
		if cfg, ok := def.(*model.ConfigExecution); ok {
			if own, found := h.taskManager.GetTask(cfg.TaskName); found {
				task = own
			}
		}
	}
	_ = applyRunOptions(task, d.Options) // a list that doesn't parse leaves the policy as it was
	return &protocol.ExecutionUpdate{
		ExecutionID: executionID,
		Status:      protocol.ExecutionStatusFinished,
		FinishedAt:  h.now().UnixMilli(),
		Reason:      protocol.EndReasonStopped,
		IsFailure:   new(task.IsFailureReason(model.ReasonStopped, -1, false)),
	}
}

// isDuplicateDispatch reserves executionId, held until the run finishes or the
// dispatch is rejected. After a restart the stored run is the evidence: its
// finished update is stored again, so the station catches up instead of running
// the task twice.
func (h *InboundHandler) isDuplicateDispatch(ctx context.Context, executionID string) bool {
	if !h.tracker.Reserve(executionID) {
		return true
	}
	run, err := h.runRepo.GetRunByExecutionID(ctx, executionID)
	if err != nil || run == nil {
		return false
	}
	if run.Status.IsTerminal() {
		h.appendUpdate(executionUpdate(run))
	}
	h.tracker.Release(executionID)
	return true
}

// HandleExecutionStop succeeds for a run that already finished. One the daemon
// never had is not_found, and remembered: its dispatch may still be on the way.
func (h *InboundHandler) HandleExecutionStop(ctx context.Context, stop protocol.ExecutionStop) error {
	executionID, err := requireExecutionID(stop.ExecutionID)
	if err != nil {
		return err
	}
	if err := h.taskManager.StopRunByExecutionID(executionID, 0, false); err == nil {
		return nil
	}

	run, runErr := h.findRun(ctx, executionID)
	if runErr != nil {
		if errors.Is(runErr, storage.ErrNotFound) {
			h.tracker.RememberStop(executionID, h.now())
			return newError(protocol.ErrorCodeNotFound, "execution not found")
		}
		return &StationError{Code: protocol.ErrorCodeInternal, Message: "failed to inspect execution for stop", Retryable: true, Err: runErr}
	}
	if run.Status.IsTerminal() {
		return nil
	}
	// The stored run lags the run manager: transient, worth a retry.
	return newError(protocol.ErrorCodeUnavailable, "execution is not running yet")
}

func (h *InboundHandler) findRun(ctx context.Context, executionID string) (*model.Run, error) {
	return findExecutionRun(ctx, h.runRepo, executionID, h.isServiceRun)
}

// isServiceRun reports whether a run no dispatch created is a service's the
// station hears of. The tracker, the pending archive and the "station-" name
// still know one whose service was removed or isn't declared again yet.
func (h *InboundHandler) isServiceRun(run *model.Run) bool {
	if h.tracker.Known(run.ID) || h.uploader.isPending(run.ID) {
		return true
	}
	if task, ok := h.taskManager.GetTask(run.TaskName); ok {
		return task.Kind.IsService()
	}
	return strings.HasPrefix(run.TaskName, stationTaskPrefix)
}

func requireExecutionID(id string) (string, error) {
	return id, checkStationID("executionId", id)
}
