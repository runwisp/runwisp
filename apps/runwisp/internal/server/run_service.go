// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
)

var (
	ErrTaskNotFound          = errors.New("task not found")
	ErrManualTriggerDisabled = errors.New("manual_trigger is false: manual control is disabled for this task/service")
	ErrRunNotFound           = errors.New("run not found")
	ErrNotRunning            = errors.New("run is not currently running")
	ErrServiceNotRunnable    = errors.New("services cannot be triggered; use the restart endpoint")
	ErrCannotDeleteActiveRun = errors.New("cannot delete a run that is still pending or running; stop it first")
	ErrInvalidSelector       = errors.New("invalid run selector")
	ErrInvalidParams         = errors.New("invalid parameters")
	// ErrRestartDidNotDrain: the active runs outlived the graceful-stop window
	// plus restartDrainGrace, so RestartTask gave up rather than start a run next
	// to a dying one.
	ErrRestartDidNotDrain = errors.New("previous run did not stop in time")
	// ErrStopDidNotDrain: a stop with wait=true was signalled, but the runs were
	// still ending when the wait ran out.
	ErrStopDidNotDrain = errors.New("stop requested, but runs were still ending when the wait ran out")
	// ErrWaitUnsupported: a service runs until stopped, so a start or restart has
	// no end to wait for.
	ErrWaitUnsupported = errors.New("wait is not supported for start/restart on a service; its instances run until stopped")
	// ErrSchedulingInactive: in station mode the station owns scheduling.
	ErrSchedulingInactive = errors.New("scheduling is not active on this daemon; the station owns it")
)

func wrapSelectorErr(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrInvalidSelector, err.Error())
}

type runService struct {
	db          storage.RunRepository
	taskManager runtime.TaskRunner
	tasks       *runtime.TaskRegistry
	scheduler   *runtime.Scheduler // nil when scheduling is inactive (station mode)
	eventBus    *events.Bus
	// taskUsage is a task's live CPU and memory; a no-op in modes that don't
	// sample.
	taskUsage func() map[string]model.ResourceUsage
}

func newRunService(db storage.RunRepository, jm runtime.TaskRunner, tasks *runtime.TaskRegistry, sched *runtime.Scheduler, bus *events.Bus) *runService {
	return &runService{db: db, taskManager: jm, tasks: tasks, scheduler: sched, eventBus: bus, taskUsage: noUsage}
}

func (s *runService) ListTasks(ctx context.Context) []model.TaskResponse {
	all := make([]*model.Task, 0, s.tasks.Len())
	s.tasks.Range(func(_ string, task *model.Task) bool {
		all = append(all, task)
		return true
	})
	usage := s.taskUsage()
	last := s.lastRuns(ctx, all)
	tasks := make([]model.TaskResponse, 0, len(all))
	for _, task := range all {
		tasks = append(tasks, s.toTaskResponse(task, usage, last))
	}
	slices.SortFunc(tasks, func(a, b model.TaskResponse) int { return strings.Compare(a.Name, b.Name) })
	return tasks
}

func (s *runService) GetTask(ctx context.Context, name string) (*model.TaskResponse, error) {
	task, ok := s.tasks.Get(name)
	if !ok {
		return nil, ErrTaskNotFound
	}
	tr := s.toTaskResponse(task, s.taskUsage(), s.lastRuns(ctx, []*model.Task{task}))
	return &tr, nil
}

func noUsage() map[string]model.ResourceUsage { return nil }

func noUsageChunks(context.Context, string) ([]model.UsageChunk, error) { return nil, nil }

func noUsageHistory(context.Context, time.Time, time.Time) (model.UsageHistory, error) {
	return model.UsageHistory{Times: []int64{}, Tasks: []model.TaskUsageSeries{}, Host: model.UsageSeries{CPU: []float64{}, Memory: []int64{}}, RunWisp: model.UsageSeries{CPU: []float64{}, Memory: []int64{}}}, nil
}

func noOutputLines() map[string]int64 { return nil }

type lastRuns struct {
	started, ended map[string]model.Run
}

// lastRuns looks up each task's last outcome and last ended run. A storage error
// only costs those fields, since the task list must still load.
func (s *runService) lastRuns(ctx context.Context, tasks []*model.Task) lastRuns {
	names := make([]string, len(tasks))
	for i, task := range tasks {
		names[i] = task.Name
	}
	started, err := s.db.LastRuns(ctx, names)
	if err != nil {
		slog.Warn("Failed to load last runs for the task list", "error", err)
		return lastRuns{}
	}
	// Only a task whose last run is still going has an older ended one.
	ended := make(map[string]model.Run, len(started))
	var inProgress []string
	for name, run := range started {
		if run.Status == model.PhaseEnded {
			ended[name] = run
		} else {
			inProgress = append(inProgress, name)
		}
	}
	if len(inProgress) > 0 {
		older, err := s.db.LastEndedRuns(ctx, inProgress)
		if err != nil {
			slog.Warn("Failed to load last ended runs for the task list", "error", err)
		}
		maps.Copy(ended, older)
	}
	return lastRuns{started: started, ended: ended}
}

func (s *runService) toTaskResponse(task *model.Task, usage map[string]model.ResourceUsage, last lastRuns) model.TaskResponse {
	tr := model.TaskResponse{Task: *task, RunCommand: task.Run}
	if u, ok := usage[task.Name]; ok {
		tr.Usage = &u
	}
	if r, ok := last.started[task.Name]; ok {
		tr.LastRun = &r
	}
	if r, ok := last.ended[task.Name]; ok {
		tr.LastEndedRun = &r
	}
	if task.Cron != "" && s.scheduler != nil {
		tr.NextRunAt = s.scheduler.GetNextRun(task.Name)
		tr.PausedAt = s.scheduler.PausedAt(task.Name)
	}
	if task.Kind.IsService() && s.taskManager != nil {
		snap, ok := s.taskManager.ServiceSnapshot(task.Name)
		tr.ServiceStopped = ok && snap.State == model.ServiceStopped
		if ok {
			tr.Service = &model.ServiceStatus{
				State:            snap.State,
				DesiredInstances: snap.DesiredInstances,
				RunningInstances: snap.RunningInstances,
				Instances:        snap.Instances,
			}
		}
	}
	return tr
}

func mapNotFound(err error) error {
	if errors.Is(err, storage.ErrNotFound) {
		return ErrRunNotFound
	}
	return err
}

func (s *runService) ListRuns(ctx context.Context, q storage.RunQuery) (*RunsResponseBody, error) {
	runs, total, err := s.db.ListRuns(ctx, q)
	if err != nil {
		return nil, err
	}
	return &RunsResponseBody{Items: runs, Total: total}, nil
}

func (s *runService) GetRun(ctx context.Context, runID string) (*model.Run, error) {
	run, err := s.db.GetRun(ctx, runID)
	if err != nil {
		return nil, mapNotFound(err)
	}
	return run, nil
}

func (s *runService) chatRuns(ctx context.Context, runID string) ([]model.Run, error) {
	run, err := s.GetRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	if run.ChatID == nil {
		return nil, runtime.ErrNoChat
	}
	runs, err := s.db.ChatRuns(ctx, *run.ChatID)
	if err == nil && len(runs) == 0 { // deleted since
		return nil, ErrRunNotFound
	}
	return runs, err
}

func (s *runService) reply(last *model.Run, reply model.ChatReply, triggeredBy model.TriggeredBy) (*model.Run, error) {
	task, exists := s.tasks.Get(last.TaskName)
	if !exists {
		return nil, ErrTaskNotFound
	}
	if task.CheckTrigger() == model.TriggerBlockedManualDisabled {
		return nil, ErrManualTriggerDisabled
	}
	return s.taskManager.Reply(last, reply, triggeredBy)
}

// viaToTriggeredBy maps Via to a TriggeredBy. huma's enum tag already rejected
// unknown values, so only an empty one is left to become TriggeredByAPI.
func viaToTriggeredBy(via string) model.TriggeredBy {
	switch via {
	case "ui":
		return model.TriggeredByUI
	case "cli":
		return model.TriggeredByCLI
	default:
		return model.TriggeredByAPI
	}
}

// The exported control methods are the session entry points: they find the unit by
// name and honor manual_trigger. Hooks call the unexported ones below, because a
// hook token is itself a grant from the TOML and manual_trigger doesn't gate it.

// TriggerRunAndWait triggers a run and, when wait > 0, returns it once it has
// ended. On timeout it returns the run as it is, possibly still running, so
// callers must check its status.
func (s *runService) TriggerRunAndWait(ctx context.Context, taskName string, params map[string]*string, triggeredBy model.TriggeredBy, wait time.Duration) (*model.Run, error) {
	task, exists := s.tasks.Get(taskName)
	if !exists {
		return nil, ErrTaskNotFound
	}
	if task.CheckTrigger() == model.TriggerBlockedManualDisabled {
		return nil, ErrManualTriggerDisabled
	}
	return s.trigger(ctx, task, params, triggeredBy, wait)
}

// trigger ignores manual_trigger (see the note above TriggerRunAndWait).
func (s *runService) trigger(ctx context.Context, task *model.Task, params map[string]*string, triggeredBy model.TriggeredBy, wait time.Duration) (*model.Run, error) {
	if task.Kind.IsService() {
		return nil, ErrServiceNotRunnable
	}
	// Check here so a bad value is a 400; the manager resolves them again.
	if _, err := model.ResolveParamValues(task.Parameters, params); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalidParams, err.Error())
	}
	return s.waitForRun(ctx, wait, func() (*model.Run, error) {
		return s.taskManager.TriggerRunWithOptions(task.Name, runtime.TriggerRunOptions{
			TriggeredBy: triggeredBy,
			Params:      params,
		})
	})
}

// terminalWaitBackstop is how often waitForRun re-reads storage. The event bus is
// best-effort and persistence async, so a missed event must not hang the wait.
const terminalWaitBackstop = 2 * time.Second

// waitForRun calls act and, when wait > 0, waits for its run to end. A nil run
// (nothing started) is returned as it is.
func (s *runService) waitForRun(ctx context.Context, wait time.Duration, act func() (*model.Run, error)) (*model.Run, error) {
	if wait <= 0 {
		return act()
	}
	// Subscribe before acting: a fast task can end before act returns. We filter
	// by ID once we know it.
	terminal := make(chan *model.Run, 64)
	forward := func(e events.Event) {
		if re, ok := e.Data.(events.RunEvent); ok && re.Run != nil {
			select {
			case terminal <- re.Run:
			default: // full — the backstop poll will catch our run
			}
		}
	}
	unsubDone := s.eventBus.Subscribe(events.EventRunCompleted, forward)
	defer unsubDone()
	unsubFailed := s.eventBus.Subscribe(events.EventRunFailed, forward)
	defer unsubFailed()

	run, err := act()
	if err != nil || run == nil {
		return run, err
	}
	return s.awaitTerminal(ctx, run, terminal, wait), nil
}

// awaitTerminal waits for run's terminal event, a storage read that shows it
// ended, or the timeout, and returns the best state it has.
func (s *runService) awaitTerminal(ctx context.Context, run *model.Run, terminal <-chan *model.Run, timeout time.Duration) *model.Run {
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ticker := time.NewTicker(terminalWaitBackstop)
	defer ticker.Stop()

	for {
		select {
		case r := <-terminal:
			if r.ID == run.ID {
				return r
			}
		case <-ticker.C:
			if fresh, err := s.db.GetRun(ctx, run.ID); err == nil && fresh.Status == model.PhaseEnded {
				return fresh
			}
		case <-waitCtx.Done():
			// Timed out or disconnected: hand back the latest stored state.
			if fresh, err := s.db.GetRun(ctx, run.ID); err == nil {
				return fresh
			}
			return run
		}
	}
}

// resolveControllableTask finds a unit and checks manual_trigger, for start, stop
// and restart alike.
func (s *runService) resolveControllableTask(taskName string) (*model.Task, error) {
	task, exists := s.tasks.Get(taskName)
	if !exists {
		return nil, ErrTaskNotFound
	}
	if !task.ManuallyControllable() {
		return nil, ErrManualTriggerDisabled
	}
	return task, nil
}

// StartTask clears a service's stop and fills its empty slots. A task gets one new
// run, unless one is active already. It returns that run (nil for a service), with
// wait > 0 once it has ended.
func (s *runService) StartTask(ctx context.Context, taskName string, triggeredBy model.TriggeredBy, wait time.Duration) (*model.Run, error) {
	task, err := s.resolveControllableTask(taskName)
	if err != nil {
		return nil, err
	}
	return s.start(ctx, task, triggeredBy, wait)
}

func (s *runService) start(ctx context.Context, task *model.Task, triggeredBy model.TriggeredBy, wait time.Duration) (*model.Run, error) {
	if task.Kind.IsService() {
		if wait > 0 {
			return nil, ErrWaitUnsupported
		}
		return nil, s.taskManager.StartService(task.Name)
	}
	// ponytail: GetActiveRuns only sees ts.active, not a PolicyQueue task's
	// ts.queue, so a queued run mid-handoff to a freed slot can read as idle
	// for an instant. Worst case here is a redundant queued run in that narrow
	// window — not worth a dedicated queued-count method for it.
	for _, active := range s.taskManager.GetActiveRuns(task.Name) {
		// A reply to an agent chat is not the task running.
		if !active.Run.IsReply() {
			return s.waitForRun(ctx, wait, func() (*model.Run, error) { return active.Run, nil })
		}
	}
	return s.trigger(ctx, task, nil, triggeredBy, wait)
}

// PauseTask skips a cron task's ticks until ResumeTask; they are not caught up.
// The pause survives reloads and restarts, and manual runs still work. Gated by
// manual_trigger.
func (s *runService) PauseTask(ctx context.Context, taskName string) error {
	return s.setSchedulePaused(ctx, taskName, true)
}

// ResumeTask is a no-op when the schedule isn't paused.
func (s *runService) ResumeTask(ctx context.Context, taskName string) error {
	return s.setSchedulePaused(ctx, taskName, false)
}

func (s *runService) setSchedulePaused(ctx context.Context, taskName string, paused bool) error {
	if _, err := s.resolveControllableTask(taskName); err != nil {
		return err
	}
	if s.scheduler == nil {
		return ErrSchedulingInactive
	}
	var err error
	if paused {
		err = s.scheduler.Pause(ctx, taskName)
	} else {
		err = s.scheduler.Resume(ctx, taskName)
	}
	if err != nil {
		return err
	}
	s.eventBus.Publish(events.EventTasksChanged, events.TasksChangedEvent{})
	return nil
}

// StopTask cancels a service's instances or a task's active and queued runs; the
// schedule is untouched. With wait > 0 it returns once nothing is active, or
// ErrStopDidNotDrain.
func (s *runService) StopTask(ctx context.Context, taskName string, wait time.Duration) error {
	task, err := s.resolveControllableTask(taskName)
	if err != nil {
		return err
	}
	return s.stop(ctx, task, wait)
}

func (s *runService) stop(ctx context.Context, task *model.Task, wait time.Duration) error {
	var err error
	if task.Kind.IsService() {
		err = s.taskManager.StopService(task.Name)
	} else {
		err = s.taskManager.StopTask(task.Name)
	}
	if err != nil || wait <= 0 {
		return err
	}
	waitCtx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if runtime.WaitIdle(waitCtx, s.taskManager, task.Name) != nil {
		return ErrStopDidNotDrain
	}
	return nil
}

// restartDrainGrace makes RestartTask's wait outlast the executor's own kill after
// the graceful-stop window.
const restartDrainGrace = 5 * time.Second

// RestartTask restarts a service's instances. For a task it stops the active runs,
// waits for them to end and triggers one new run, which it returns, with wait > 0
// once ended. Doing that here keeps on_overlap = "skip" from swallowing the new
// run while the old one ends.
func (s *runService) RestartTask(ctx context.Context, taskName string, triggeredBy model.TriggeredBy, wait time.Duration) (*model.Run, error) {
	task, err := s.resolveControllableTask(taskName)
	if err != nil {
		return nil, err
	}
	return s.restart(ctx, task, triggeredBy, wait)
}

func (s *runService) restart(ctx context.Context, task *model.Task, triggeredBy model.TriggeredBy, wait time.Duration) (*model.Run, error) {
	if task.Kind.IsService() {
		if wait > 0 {
			return nil, ErrWaitUnsupported
		}
		return nil, s.taskManager.RestartServiceInstances(task.Name)
	}
	if err := s.taskManager.StopTask(task.Name); err != nil {
		return nil, err
	}
	drainCtx, cancel := context.WithTimeout(ctx, task.GracefulStopValue()+restartDrainGrace)
	defer cancel()
	if runtime.WaitIdle(drainCtx, s.taskManager, task.Name) != nil {
		return nil, ErrRestartDidNotDrain
	}
	return s.trigger(ctx, task, nil, triggeredBy, wait)
}

func (s *runService) DeleteRun(ctx context.Context, runID string) error {
	run, err := s.db.GetRun(ctx, runID)
	if err != nil {
		return mapNotFound(err)
	}
	if run.Status == model.PhaseRunning || run.Status == model.PhasePending {
		return ErrCannotDeleteActiveRun
	}
	// The run was checked to have ended, so nothing is skipped.
	_, _, err = s.bulkSoftDelete(ctx, model.RunSelector{IDs: []string{runID}})
	return err
}

// bulkSoftDelete deletes the ended runs of a selector and publishes run.deleted
// for each. It returns their IDs, so an undo restores exactly them, and the active
// runs it left alone.
func (s *runService) bulkSoftDelete(ctx context.Context, sel model.RunSelector) (deleted, skipped []string, err error) {
	if err := sel.Validate(); err != nil {
		return nil, nil, wrapSelectorErr(err)
	}
	skipped, err = s.resolveActiveIDs(ctx, sel)
	if err != nil {
		return nil, nil, err
	}
	refs, err := s.db.SoftDeleteRuns(ctx, sel, time.Now())
	if err != nil {
		return nil, nil, err
	}
	deleted = make([]string, 0, len(refs))
	for _, ref := range refs {
		s.publishDeleted(ref)
		deleted = append(deleted, ref.ID)
	}
	return deleted, skipped, nil
}

// resolveActiveIDs returns the selected runs a soft-delete leaves alone. The
// storage filter takes one phase at a time, hence two queries.
func (s *runService) resolveActiveIDs(ctx context.Context, sel model.RunSelector) ([]string, error) {
	var ids []string
	for _, phase := range []model.RunPhase{model.PhasePending, model.PhaseRunning} {
		refs, err := s.db.ResolveSelectorIDs(ctx, sel, string(phase))
		if err != nil {
			return nil, err
		}
		for _, ref := range refs {
			ids = append(ids, ref.ID)
		}
	}
	return ids, nil
}

// bulkRestore undoes a soft-delete and publishes run.updated, so UIs show the rows
// again.
func (s *runService) bulkRestore(ctx context.Context, sel model.RunSelector) (int, error) {
	if err := sel.Validate(); err != nil {
		return 0, wrapSelectorErr(err)
	}
	runs, err := s.db.RestoreRuns(ctx, sel)
	if err != nil {
		return 0, err
	}
	for i := range runs {
		s.publishRunUpdated(&runs[i])
	}
	return len(runs), nil
}

// bulkCancel stops the selected runs that are running and returns how many it
// signalled. A run may end in between.
func (s *runService) bulkCancel(ctx context.Context, sel model.RunSelector) (int, error) {
	if err := sel.Validate(); err != nil {
		return 0, wrapSelectorErr(err)
	}
	refs, err := s.db.ResolveSelectorIDs(ctx, sel, string(model.PhaseRunning))
	if err != nil {
		return 0, err
	}
	signalled := 0
	for _, ref := range refs {
		// Locked tasks are skipped, so the rest still stops.
		if s.checkRunStoppable(ref.TaskName) != nil {
			continue
		}
		if err := s.taskManager.TerminateRun(ref.ID); err == nil {
			signalled++
		}
	}
	return signalled, nil
}

// bulkRerun triggers one new run per selected task and returns the new runs, so
// the UI can offer to undo them.
func (s *runService) bulkRerun(ctx context.Context, sel model.RunSelector) ([]TriggeredRunRef, error) {
	if err := sel.Validate(); err != nil {
		return nil, wrapSelectorErr(err)
	}
	refs, err := s.db.ResolveSelectorIDs(ctx, sel, "")
	if err != nil {
		return nil, err
	}
	// Keep one run per task and replay its params, as a retry does. Without them
	// a task with a required param couldn't be rerun at all.
	repByTask := map[string]string{}
	taskNames := make([]string, 0, len(refs))
	for _, ref := range refs {
		if _, ok := repByTask[ref.TaskName]; ok {
			continue
		}
		repByTask[ref.TaskName] = ref.ID
		taskNames = append(taskNames, ref.TaskName)
	}
	slices.Sort(taskNames)
	out := make([]TriggeredRunRef, 0, len(taskNames))
	for _, name := range taskNames {
		task, ok := s.tasks.Get(name)
		if !ok || !task.Triggerable() {
			continue
		}
		var params map[string]*string
		if prev, err := s.db.GetRun(ctx, repByTask[name]); err == nil && prev != nil {
			params = model.SuppliedFromResolved(task.Parameters, prev.Params)
		}
		run, err := s.taskManager.TriggerRunWithOptions(name, runtime.TriggerRunOptions{
			TriggeredBy: model.TriggeredByAPI,
			Params:      params,
		})
		if err != nil || run == nil {
			continue
		}
		out = append(out, TriggeredRunRef{TaskName: name, RunID: run.ID})
	}
	return out, nil
}

func (s *runService) publishDeleted(ref storage.RunRef) {
	s.eventBus.Publish(events.EventRunDeleted, events.RunDeletedEvent{
		RunID:    ref.ID,
		TaskName: ref.TaskName,
	})
}

func (s *runService) publishRunUpdated(run *model.Run) {
	s.eventBus.Publish(events.EventRunUpdated, events.RunEvent{Run: run.Copy()})
}

func (s *runService) StopRun(ctx context.Context, runID string) error {
	run, err := s.db.GetRun(ctx, runID)
	if err != nil {
		return mapNotFound(err)
	}
	if run.Status != model.PhaseRunning {
		return ErrNotRunning
	}
	if err := s.checkRunStoppable(run.TaskName); err != nil {
		return err
	}
	return s.taskManager.TerminateRun(runID)
}

// checkRunStoppable applies manual_trigger to one run. A run whose task is no
// longer registered has no TOML lock, so it can be stopped.
func (s *runService) checkRunStoppable(taskName string) error {
	if task, ok := s.tasks.Get(taskName); ok && !task.ManuallyControllable() {
		return ErrManualTriggerDisabled
	}
	return nil
}
