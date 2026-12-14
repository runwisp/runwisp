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

// HandleServiceApply installs or updates a service. Two shapes resolve here:
//
//   - A synced TOML service, addressed by its bare name: the payload is
//     overlaid on its TOML definition (instances/restart/env/script) while
//     every TOML-only field (working_dir, shell, umask, run_user, depends_on,
//     secrets) is kept, then re-upserted so the supervisor rescales in place.
//   - A station-declared service, addressed by a ULID: built from scratch.
//
// Either way the apply's state then starts or stops it.
//
// Unlike an execution dispatch, a service is a desired-state declaration: the
// daemon's supervisor keeps `instances` copies alive, restarting them per the
// apply's restartPolicy (default always) with the configured backoff.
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
			// resolveServiceTarget confirmed the service existed moments ago; a
			// concurrent reload or service:remove can still have dropped it
			// in between. Fail closed rather than silently no-op.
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

	// Set before the service starts, so its first run already follows it.
	h.setServiceLogUpload(name, svc.LogUpload)

	// Both are idempotent: a running service is left alone, a stopped one stays stopped.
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

// HandleServiceControl starts, stops, or restarts an already-applied service.
// The action enum is gated by the protocol; an unknown value is treated as a
// validation error rather than silently ignored. A service with
// manual_trigger = false refuses every action here: it's locked to its
// restart policy, changeable only by editing runwisp.toml and reloading, the
// same gate resolveDispatchTask enforces for a manual_trigger = false task.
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
		// StartService (not StartServiceInstances): the control plane's "start"
		// means un-park it if the operator (or an earlier control message)
		// stopped it — StartServiceInstances alone is a no-op on a stopped
		// service by design, which would silently swallow this request.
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

// HandleServiceRemove tears down a service the station declared: it cancels
// the service's instances and drops its task from the runner. A service from
// runwisp.toml is owned by disk (removing it here would desync the running
// task set from runwisp.toml with no reload path back, since the reconciler's
// diff baseline still has it). A taskId that matches nothing is a no-op (the
// desired end state, service-gone, already holds).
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

// setServiceLogUpload records what the station wants uploaded of each run of
// the service called name.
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

// serviceLogUploadFor is the logUpload of the service called name, by its local
// task name. A service no apply has named (one only runwisp.toml defines)
// keeps the stream the daemon always made of its runs. A station-declared
// service that is gone (its last run ends after service:remove) uploads
// nothing: the station would refuse it.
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

// buildServiceTask maps a service:apply payload onto a supervisable model.Task
// registered as taskName (resolveServiceTarget's name for its taskId); status
// reports carry the taskId itself.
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
		Name:         taskName,
		Kind:         model.KindService,
		ExecutionDef: execDef,
		// Services are supervisor-managed: unless the apply says otherwise,
		// every instance exit refills the slot.
		Restart:       model.RestartAlways,
		Instances:     instances,
		MaxConcurrent: instances,
		// Declared by the control plane, not TOML: reported by this id, and
		// only such a service may be torn down by service:remove.
		StationTaskID: svc.TaskID,
		// The protocol has no manual_trigger-equivalent field, so this must be
		// explicit: the zero value is false, which would lock the station out of
		// controlling the very service it just declared.
		ManualTrigger: true,
		// The runtime creates the supervisor parked unless Autostart is set,
		// and StartServiceInstances is a no-op on a parked service.
		Autostart: running,
	}
	applyServiceSettings(task, svc)
	if err := applyRunOptions(task, svc.Options); err != nil {
		return nil, err
	}
	config.ApplyUnitDefaults(task, config.Defaults{})
	return task, nil
}

// applyServiceSettings overlays the restart knobs a service:apply carries;
// absent means "keep the current value". The wire's backoffResetAfterMs is the
// daemon's HealthyAfter (which also clears the failed-start streak, a superset
// of the station-side meaning).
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

// specAbsent reports a spec the station left out or sent as null, which on
// service:apply means the TOML's own command.
func specAbsent(spec json.RawMessage) bool {
	return len(spec) == 0 || string(spec) == "null"
}

// checkServiceInstances rejects a service instance count above the cap TOML
// services are held to.
func checkServiceInstances(name string, instances int) error {
	if instances > config.MaxServiceInstances {
		return newError(protocol.ErrorCodeInvalid, "invalid instances for service %s: must be <= %d", name, config.MaxServiceInstances)
	}
	return nil
}

// resolveServiceTarget maps a service message's target onto a registered task
// name: taskName is a service from runwisp.toml (own=true), taskId one the
// station declared, registered as station-<id> (buildServiceTask). Exactly one
// is set.
//
// A taskName on anything but a TOML service is refused: station service
// handling must never merge onto, and so overwrite the disk-defined run= of,
// an ordinary task. Likewise a taskId whose station-<id> name a local task
// already holds is refused rather than replaced.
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

// mergeServiceApply overlays the fields a service:apply carries onto a synced
// TOML service's definition, leaving every field it does not address
// untouched: absent/zero fields and an absent spec keep the TOML's value.
// Each apply is the station's whole set of overrides, so it starts from the
// TOML definition: what the station leaves out (a reset override) goes back
// to the TOML's value, not the last apply's.
func (h *InboundHandler) mergeServiceApply(task *model.Task, svc protocol.ServiceApply) error {
	if h.localTasks != nil {
		if base, ok := h.localTasks.Get(task.Name); ok {
			*task = *base
		}
	}
	// manual_trigger = false locks a service to its TOML definition, the same
	// gate HandleServiceControl applies; an apply would otherwise rescale or
	// retune it.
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

// checkOverrideAllowed puts a peer-supplied env override, or any secrets, on
// the same RUNWISP_ALLOW=station-dispatch surface as a script override. env can change what a
// disk-defined command actually executes (NODE_OPTIONS, GIT_SSH_COMMAND,
// *_proxy) and it overlays on top of the inherited environment, so a peer must
// not reshape a TOML service's spawn env without the opt-in.
//
// Only env and secrets are gated. The instances/restart/log knobs are what the station
// legitimately re-asserts on every reconnect, so gating those would break sync
// on a dispatch-off daemon.
//
// The type comes from ResolvedExecutionDef, not the ExecutionDef field: the
// config loader only populates that field for compose-backed units, so an
// ordinary `[services.web] run = "..."` carries its command in Run with a nil
// ExecutionDef. Reading the field directly meant the one shape this gate exists
// to protect was also the one shape that dereferenced nil — a peer-triggerable
// crash instead of a verdict. A service with no resolvable definition at all
// can't be checked, so it is refused rather than waved through.
func (h *InboundHandler) checkOverrideAllowed(task *model.Task, cfg *protocol.RunOptions) error {
	// Only an env that differs from the task's own is an override, so the
	// station echoing the TOML's env back never trips the gate. An empty env
	// that clears a non-empty one is an override. Secrets are never echoed
	// (tasks:sync carries only their names), so any is an override.
	if cfg == nil || ((cfg.Env == nil || maps.Equal(cfg.Env, task.Env)) && len(cfg.Secrets) == 0) {
		return nil
	}
	execDef := task.ResolvedExecutionDef()
	if execDef == nil {
		return newError(protocol.ErrorCodeUnsupported, "env or secrets override for %q not available: it has no resolvable execution definition", task.Name)
	}
	return h.checkAvailable(execDef.ExecType(), fmt.Sprintf("env or secrets override for %q", task.Name))
}
