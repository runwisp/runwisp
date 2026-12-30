// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"log/slog"
	"maps"
	"os/user"
	"slices"
	"strconv"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// daemonEnvPrefix marks the daemon's own variables (the admin password, the
// station token). A task must never inherit them, least of all one running as
// another user, so buildProcessEnv strips them from the parent.
const daemonEnvPrefix = "RUNWISP_"

const instanceIndexEnvKey = "RUNWISP_INSTANCE_INDEX"

// These tell a command in a run on this host which daemon started it, so that
// `runwisp stop web` finds it from any folder. They aren't RUNWISP_DATA and the
// like, which would also redirect a second daemon the run starts.
const (
	DaemonDataEnv   = "RUNWISP_DAEMON_DATA"
	DaemonConfigEnv = "RUNWISP_DAEMON_CONFIG"
	DaemonSocketEnv = "RUNWISP_DAEMON_SOCKET"
)

// InstanceIndexEnv tells a run which instance slot it holds. Every backend
// layers it beneath task.Env, so a task can override it.
func InstanceIndexEnv(run *model.Run) map[string]string {
	idx, _ := runSlot(run)
	return map[string]string{instanceIndexEnvKey: strconv.Itoa(idx)}
}

// cleanEnvBase is what a shell run with env_base = "clean" starts from: only
// the variables crond guarantees a job. HOME, USER and LOGNAME are the daemon's
// account; a run-as identity is layered on top by the caller.
func cleanEnvBase(shellPath string) []string {
	env := []string{"PATH=" + model.CleanEnvPath}
	if shellPath != "" {
		env = append(env, "SHELL="+shellPath)
	}
	u, err := user.Current()
	if err != nil {
		// Not fatal, but loud: a job that reads $HOME will behave differently, and this
		// is the only warning of it.
		slog.Warn("env_base=clean: cannot resolve the daemon's own account; this run gets no HOME/USER/LOGNAME", "err", err)
		return env
	}
	return append(env, identityEnv(u.Username, u.HomeDir)...)
}

// buildProcessEnv merges overlay layers onto parent; later ones win. RUNWISP_*
// keys are dropped from parent only, so a layer may still set one. Sorted by
// key.
func buildProcessEnv(parent []string, layers ...map[string]string) []string {
	merged := make(map[string]string, len(parent))
	for _, entry := range parent {
		key, value, ok := splitEnvEntry(entry)
		if !ok {
			continue
		}
		if strings.HasPrefix(key, daemonEnvPrefix) {
			continue
		}
		merged[key] = value
	}
	for _, layer := range layers {
		maps.Copy(merged, layer)
	}
	out := make([]string, 0, len(merged))
	for _, key := range slices.Sorted(maps.Keys(merged)) {
		out = append(out, key+"="+merged[key])
	}
	return out
}

// splitEnvEntry parses "KEY=VALUE"; ok is false without an '='.
func splitEnvEntry(entry string) (key, value string, ok bool) {
	idx := strings.IndexByte(entry, '=')
	if idx <= 0 {
		return "", "", false
	}
	return entry[:idx], entry[idx+1:], true
}
