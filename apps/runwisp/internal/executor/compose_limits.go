// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"context"
	"encoding/json"
	"os/exec"
	"strconv"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// composeLimitsFile returns a compose file that sets task's limits on service, nil
// without any. It goes to compose on stdin, merged over the user's own file, because
// `compose run` has no flags for them.
func composeLimitsFile(service string, task *model.Task, podmanCompose bool) []byte {
	memory, cpus := task.MaxMemoryValue(), task.MaxCPUsValue()
	if memory <= 0 && cpus <= 0 {
		return nil
	}
	// Compose has two spellings for a limit, and docker compose rejects a service
	// where they differ, so both are set. podman-compose lets this one win, and can't
	// merge the other: it wants the same YAML type as in the user's file.
	limits := map[string]any{}
	svc := map[string]any{"deploy": map[string]any{"resources": map[string]any{"limits": limits}}}
	if memory > 0 {
		limits["memory"] = strconv.FormatInt(memory, 10)
		if podmanCompose {
			// It drops the user's restart policy only with --rm, which keepsContainer
			// leaves out. A restart would clear OOMKilled before Cleanup reads it.
			svc["restart"] = "no"
		} else {
			// The limit covers swap too, as for a host process.
			svc["mem_limit"], svc["memswap_limit"] = limits["memory"], limits["memory"]
		}
	}
	if cpus > 0 {
		limits["cpus"] = strconv.FormatFloat(cpus, 'f', -1, 64)
		if !podmanCompose {
			svc["cpus"] = cpus
		}
	}
	b, _ := json.Marshal(map[string]any{"services": map[string]any{service: svc}}) // JSON is YAML
	return b
}

// keepsContainer is whether a run-mode container must outlive its run until Cleanup,
// which asks Docker if it ran out of memory. The run ID is how Cleanup finds it.
func keepsContainer(task *model.Task, runID string) bool {
	return task.MaxMemoryValue() > 0 && runID != ""
}

// ranOutOfMemory reports whether one of the containers failed after the kernel killed
// a process in it for memory. A container can also survive that.
func (b *ComposeBackend) ranOutOfMemory(ctx context.Context, ids []string) bool {
	args := append([]string{"inspect", "-f", "{{.State.OOMKilled}} {{.State.ExitCode}}"}, ids...)
	out, _ := exec.CommandContext(ctx, b.dockerCmd, args...).Output()
	for line := range strings.Lines(string(out)) {
		if oom, code, _ := strings.Cut(strings.TrimSpace(line), " "); oom == "true" && code != "0" {
			return true
		}
	}
	return false
}
