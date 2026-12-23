// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"log/slog"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// HandleServiceApply installs or updates a service, then starts or stops it as
// the apply says. A TOML service keeps every field the payload can't carry; one
// the station declared is built from scratch. The supervisor then keeps it
// running.
func (h *InboundHandler) HandleServiceApply(svc protocol.ServiceApply) error {
	if svc.Settings == nil {
		svc.Settings = &protocol.ServiceSettings{}
	}
	if svc.State == "" {
		return newError(protocol.ErrorCodeInvalid, "state is required")
	}
	if svc.LogUpload == "" {
		return newError(protocol.ErrorCodeInvalid, "logUpload is required")
	}
	if err := cmp.Or(knownEnum("state", svc.State, protocol.DesiredStateValues),
		knownEnum("logUpload", svc.LogUpload, protocol.LogUploadValues),
		knownEnum("restartPolicy", svc.RestartPolicy, protocol.RestartPolicyValues),
		knownEnum("settings.restartBackoff", svc.Settings.RestartBackoff, protocol.BackoffValues)); err != nil {
		return err
	}
	running := svc.State == protocol.DesiredStateRunning

	name, own, err := h.resolveServiceTarget(svc.TaskID, svc.TaskName)
	if err != nil {
		return err
	}
	if own {
		found, mutateErr := h.taskManager.MutateTask(name, func(task *model.Task) error {
			return h.mergeServiceApply(task, svc)
		})
		if mutateErr != nil {
			return mutateErr
		}
		if !found {
			// A reload or service:remove can drop it after resolveServiceTarget saw it.
			// Fail rather than silently do nothing.
			return newError(protocol.ErrorCodeNotFound, "service %q no longer exists", name)
		}
	} else {
		task, err := h.buildServiceTask(svc, name, running)
		if err != nil {
			return err
		}
		h.taskManager.UpsertTask(task)
		name = task.Name
	}

	h.setServiceLogUpload(name, svc.LogUpload)

	if running {
		err = h.taskManager.StartService(name)
	} else {
		err = h.taskManager.StopService(name)
	}
	if err != nil {
		return managerError(err)
	}
	slog.Info("service applied", "task", name, "own", own, "state", svc.State)
	return nil
}

// HandleServiceControl starts, stops or restarts a service. One with
// manual_trigger = false refuses all three: only runwisp.toml can change it.
func (h *InboundHandler) HandleServiceControl(message protocol.ServiceControl) error {
	taskName, _, err := h.resolveServiceTarget(message.TaskID, message.TaskName)
	if err != nil {
		return err
	}
	if message.Action == "" {
		return newError(protocol.ErrorCodeInvalid, "action is required")
	}
	if task, ok := h.taskManager.GetTask(taskName); ok && !task.ManuallyControllable() {
		return newError(protocol.ErrorCodeForbidden, "service %q has manual_trigger disabled and cannot be controlled by the station", taskName)
	}

	switch message.Action {
	case "start":
		// Not StartServiceInstances, which does nothing on a stopped service: here
		// "start" also means bringing back one that was stopped.
		err = h.taskManager.StartService(taskName)
	case "stop":
		err = h.taskManager.StopService(taskName)
	case "restart":
		err = h.taskManager.RestartServiceInstances(taskName)
	default:
		return newError(protocol.ErrorCodeUnsupported, "unknown service action %q", message.Action)
	}
	if err != nil {
		return managerError(err)
	}

	slog.Info("service control applied", "task", taskName, "action", message.Action)
	return nil
}

// HandleServiceRemove tears down a service the station declared. One from
// runwisp.toml is refused: the reload diff would still have it, so nothing
// would bring it back. An unknown taskId is fine, the service is gone already.
func (h *InboundHandler) HandleServiceRemove(message protocol.ServiceRemove) error {
	name, own, err := h.resolveServiceTarget(message.TaskID, message.TaskName)
	if err != nil {
		return err
	}
	if own {
		return newError(protocol.ErrorCodeForbidden, "service %q is defined in runwisp.toml; the station cannot remove it", name)
	}
	if _, ok := h.taskManager.GetTask(name); !ok {
		return nil
	}
	h.taskManager.RemoveTask(name)
	h.forgetServiceLogUpload(name)
	slog.Info("service removed", "task", name)
	return nil
}

func (h *InboundHandler) setServiceLogUpload(name string, mode protocol.LogUpload) {
	h.svcLogMu.Lock()
	defer h.svcLogMu.Unlock()
	if h.serviceLogUpload == nil {
		h.serviceLogUpload = map[string]protocol.LogUpload{}
	}
	h.serviceLogUpload[name] = mode
}

func (h *InboundHandler) forgetServiceLogUpload(name string) {
	h.svcLogMu.Lock()
	defer h.svcLogMu.Unlock()
	delete(h.serviceLogUpload, name)
}

// serviceLogUploadFor is the logUpload of a service. One no apply has named
// keeps streaming. A station-declared one that is gone uploads nothing: the
// station would refuse its last run.
func (h *InboundHandler) serviceLogUploadFor(name string) protocol.LogUpload {
	h.svcLogMu.Lock()
	mode, ok := h.serviceLogUpload[name]
	h.svcLogMu.Unlock()
	if ok {
		return mode
	}
	if t, found := h.taskManager.GetTask(name); found && t.StationTaskID == "" {
		return protocol.LogUploadStream
	}
	return protocol.LogUploadNone
}

// buildServiceTask turns a service:apply into a supervised task registered as
// taskName.
func (h *InboundHandler) buildServiceTask(svc protocol.ServiceApply, taskName string, running bool) (*model.Task, error) {
	if specAbsent(svc.Spec) {
		return nil, newError(protocol.ErrorCodeInvalid, "spec is required for a service this daemon doesn't define")
	}
	execDef, err := h.parseAvailableDef(svc.Spec)
	if err != nil {
		return nil, err
	}
	settings := svc.Settings

	if err := checkServiceInstances(taskName, settings.Instances); err != nil {
		return nil, err
	}
	instances := max(settings.Instances, 1)

	task := &model.Task{
		Name:          taskName,
		Kind:          model.KindService,
		ExecutionDef:  execDef,
		Restart:       model.RestartAlways,
		Instances:     instances,
		MaxConcurrent: instances,
		// Marks it as the station's: only such a service may be removed by
		// service:remove.
		StationTaskID: svc.TaskID,
		// The protocol has no such field, and false would lock the station out of the
		// service it just declared.
		ManualTrigger: true,
		// Without Autostart the supervisor is created parked, and StartServiceInstances
		// does nothing on a parked service.
		Autostart: running,
	}
	applyServiceSettings(task, svc)
	if err := applyRunOptions(task, svc.Options); err != nil {
		return nil, err
	}
	config.ApplyUnitDefaults(task, config.Defaults{})
	return task, nil
}

// applyServiceSettings overlays the restart knobs; an absent one keeps the
// current value. backoffResetAfterMs is HealthyAfter here, which also clears
// the failed-start streak.
func applyServiceSettings(task *model.Task, svc protocol.ServiceApply) {
	if svc.RestartPolicy != "" {
		task.Restart = model.RestartPolicy(svc.RestartPolicy)
	}
	settings := svc.Settings
	if settings.RestartDelayMs != nil {
		task.RestartDelay = millisToDuration(settings.RestartDelayMs)
	}
	if settings.BackoffResetAfterMs != nil {
		task.HealthyAfter = millisToDuration(settings.BackoffResetAfterMs)
	}
	if settings.RestartBackoff != "" {
		task.RestartBackoff = model.BackoffCurve(settings.RestartBackoff)
	}
}

// specAbsent reports a spec left out or null, which means the TOML's own
// command.
func specAbsent(spec json.RawMessage) bool {
	return len(spec) == 0 || string(spec) == "null"
}

func checkServiceInstances(name string, instances int) error {
	if instances > config.MaxServiceInstances {
		return newError(protocol.ErrorCodeInvalid, "invalid instances for service %s: must be <= %d", name, config.MaxServiceInstances)
	}
	return nil
}

// resolveServiceTarget returns the registered name for taskName (a runwisp.toml
// service, own=true) or taskID (one the station declared). A taskName that
// isn't a TOML service is refused, and so is a taskID whose name a local task
// holds: the station must never overwrite a disk-defined task.
func (h *InboundHandler) resolveServiceTarget(taskID, taskName string) (name string, own bool, err error) {
	taskName = strings.TrimSpace(taskName)
	if (taskID == "") == (taskName == "") {
		return "", false, newError(protocol.ErrorCodeInvalid, "exactly one of taskId and taskName is required")
	}
	if taskName != "" {
		t, ok := h.taskManager.GetTask(taskName)
		if !ok || t.StationTaskID != "" || t.Ephemeral {
			return "", false, newError(protocol.ErrorCodeNotFound, "no service %q in this daemon's config", taskName)
		}
		if !t.Kind.IsService() {
			return "", false, newError(protocol.ErrorCodeConflict, "task %q is not a service; a station service message cannot target it", taskName)
		}
		return taskName, true, nil
	}
	if name, err = stationTaskName(taskID); err != nil {
		return "", false, err
	}
	if t, ok := h.taskManager.GetTask(name); ok && t.StationTaskID == "" && !t.Ephemeral {
		return "", false, newError(protocol.ErrorCodeConflict, "task %q is defined locally; a station service cannot take its name", name)
	}
	return name, false, nil
}

// mergeServiceApply overlays an apply on a TOML service. It starts from the
// TOML definition, not the last apply, since an apply carries every override:
// one left out goes back to the TOML's value.
func (h *InboundHandler) mergeServiceApply(task *model.Task, svc protocol.ServiceApply) error {
	if h.localTasks != nil {
		if base, ok := h.localTasks.Get(task.Name); ok {
			*task = *base
		}
	}
	// manual_trigger = false locks a service to its TOML definition.
	if !task.ManuallyControllable() {
		return newError(protocol.ErrorCodeForbidden, "service %q has manual_trigger disabled and cannot be changed by the station", task.Name)
	}
	if !specAbsent(svc.Spec) {
		execDef, err := h.parseAvailableDef(svc.Spec)
		if err != nil {
			return err
		}
		task.ExecutionDef = execDef
	}

	if err := checkServiceInstances(task.Name, svc.Settings.Instances); err != nil {
		return err
	}
	if svc.Settings.Instances >= 1 {
		task.Instances = svc.Settings.Instances
		task.MaxConcurrent = svc.Settings.Instances
	}
	applyServiceSettings(task, svc)

	if err := h.checkOverrideAllowed(task, svc.Options); err != nil {
		return err
	}
	return applyRunOptions(task, svc.Options)
}

// checkOverrideAllowed puts env overrides and secrets behind
// RUNWISP_ALLOW=station-dispatch, as env can change what a disk-defined command
// runs (NODE_OPTIONS, GIT_SSH_COMMAND). The other knobs aren't gated: the
// station sends them on every reconnect, dispatch allowed or not.
//
// Use ResolvedExecutionDef: ExecutionDef is nil for a plain `run = "..."`. A
// service without any definition can't be checked, so it is refused.
func (h *InboundHandler) checkOverrideAllowed(task *model.Task, cfg *protocol.RunOptions) error {
	// The station echoes the TOML's env back, so only a different env is an
	// override (an empty one that clears it included). Secrets are never echoed, so
	// any is.
	if cfg == nil || ((cfg.Env == nil || maps.Equal(cfg.Env, task.Env)) && len(cfg.Secrets) == 0) {
		return nil
	}
	execDef := task.ResolvedExecutionDef()
	if execDef == nil {
		return newError(protocol.ErrorCodeUnsupported, "env or secrets override for %q not available: it has no resolvable execution definition", task.Name)
	}
	return h.checkAvailable(execDef.ExecType(), fmt.Sprintf("env or secrets override for %q", task.Name))
}
