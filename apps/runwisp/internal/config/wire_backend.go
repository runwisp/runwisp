// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// applySDK rejects the keys that only shape a process RunWisp starts. It runs
// here because ApplyDefaults later fills in shell, which would hide whether the
// operator set it.
func (w *taskServiceWireCore) applySDK(task *model.Task, name, label string) error {
	if !w.SDK {
		return nil
	}
	for _, k := range []struct {
		key string
		set bool
	}{
		{"run", w.Run != ""},
		{"compose_file", w.ComposeFile != ""},
		{"shell", w.Shell != ""},
		{"umask", w.Umask != ""},
		{"user", w.User != ""},
		{"env_base", w.EnvBase != ""},
		{"working_dir", w.WorkingDir != ""},
		{"stop_signal", w.StopSignal != ""},
		{"max_memory", w.MaxMemory != ""},
		{"max_cpus", w.MaxCPUs != nil},
	} {
		if k.set {
			return fmt.Errorf("%s %q sets both sdk and %s; %s applies only to a process RunWisp starts", label, name, k.key, k.key)
		}
	}
	task.ExecutionDef = &model.SDKExecution{}
	return nil
}

// applyComposeBackend rejects the host-only keys (shell, umask); like
// applySDK it needs their raw values. compose_service without compose_file
// execs into the compose project RunWisp itself runs in, so it needs `run`.
func (w *taskServiceWireCore) applyComposeBackend(task *model.Task, name, label string) error {
	if w.ComposeFile == "" && w.ComposeService == "" {
		return nil
	}
	if w.Shell != "" {
		return fmt.Errorf("shell is not supported on compose-backed %s %q; it applies only to host shell runs", label, name)
	}
	if w.Umask != "" {
		return fmt.Errorf("umask is not supported on compose-backed %s %q; it applies only to host shell runs", label, name)
	}
	if w.User != "" {
		return fmt.Errorf("user is not supported on compose-backed %s %q; the container runtime owns the container's user", label, name)
	}
	if w.EnvBase != "" {
		return fmt.Errorf("env_base is not supported on compose-backed %s %q; a container never inherits the daemon's environment, so there is no base to choose", label, name)
	}
	svc := w.ComposeService
	if svc == "" {
		svc = name
	}
	mode, err := w.resolveComposeMode(name, label)
	if err != nil {
		return err
	}
	if w.ComposeFile == "" && mode != model.ComposeModeExec {
		return fmt.Errorf("%s %q sets compose_service without compose_file; that form runs `run` inside the running service, so set `run`, or set compose_file to start a fresh container", label, name)
	}
	command := ""
	if mode == model.ComposeModeExec {
		if w.MaxMemory != "" || w.MaxCPUs != nil {
			return fmt.Errorf("%s %q sets max_memory or max_cpus, but its command runs in a container that is already running and shares that container's limits; "+
				"set mem_limit and cpus on service %q in the compose file", label, name, svc)
		}
		command = w.Run
	}
	// No project name: compose resolves it as for a hand-typed `docker compose
	// -f`, so the unit lands in the stack the file describes. A name of our own
	// would isolate it from the stack's network and named volumes.
	task.ExecutionDef = &model.ComposeExecution{
		File:    w.ComposeFile,
		Service: svc,
		Mode:    mode,
		Command: command,
	}
	task.Compose = &model.TaskComposeRef{
		File:    w.ComposeFile,
		Service: svc,
	}
	return nil
}

// resolveComposeMode defaults to exec when there is a `run` command, else to a
// fresh container running the service's own command.
func (w *taskServiceWireCore) resolveComposeMode(name, label string) (string, error) {
	hasRun := strings.TrimSpace(w.Run) != ""

	switch w.ComposeMode {
	case "":
		if hasRun {
			return model.ComposeModeExec, nil
		}
		return model.ComposeModeRun, nil
	case model.ComposeModeExec:
		if !hasRun {
			return "", fmt.Errorf(
				"%s %q sets compose_mode = %q but no `run` command; exec needs a command to run inside the container",
				label, name, model.ComposeModeExec)
		}
		return model.ComposeModeExec, nil
	case model.ComposeModeRun:
		return model.ComposeModeRun, nil
	default:
		return "", fmt.Errorf(
			"%s %q has invalid compose_mode %q; valid values are %q and %q",
			label, name, w.ComposeMode, model.ComposeModeExec, model.ComposeModeRun)
	}
}
