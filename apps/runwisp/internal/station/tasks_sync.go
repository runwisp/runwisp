// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"log/slog"

	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// buildTaskDefinitions converts the daemon's task set into tasks:sync rows,
// sorted by name. daemonTZ is the zone cron tasks without their own timezone
// run in.
func buildTaskDefinitions(tasks map[string]*model.Task, daemonTZ string) []protocol.TaskDefinition {
	defs := make([]protocol.TaskDefinition, 0, len(tasks))
	for _, name := range slices.Sorted(maps.Keys(tasks)) {
		if t := tasks[name]; t != nil {
			if def, ok := buildTaskDefinition(t, daemonTZ); ok {
				defs = append(defs, def)
			}
		}
	}
	return defs
}

// buildTaskDefinition converts one task. ok is false when it has no execution
// definition or it can't be marshalled.
func buildTaskDefinition(t *model.Task, daemonTZ string) (protocol.TaskDefinition, bool) {
	execDef := t.ResolvedExecutionDef()
	if execDef == nil {
		return protocol.TaskDefinition{}, false
	}
	// The spec set has no type for a unit that runs in an app on this host, or
	// for one that is only an agent, so neither is part of the station's catalog
	// and both are left out of the hash too.
	switch execDef.(type) {
	case *model.SDKExecution, *model.AgentExecution:
		return protocol.TaskDefinition{}, false
	}
	spec, err := marshalSpec(execDef)
	if err != nil {
		slog.Warn("Failed to marshal execution", "task", t.Name, "err", err)
		return protocol.TaskDefinition{}, false
	}
	kind := protocol.TaskKindTask
	if t.Kind.IsService() {
		kind = protocol.TaskKindService
	}
	def := protocol.TaskDefinition{
		Name:          t.Name,
		Kind:          kind,
		Group:         t.Group,
		Description:   t.Description,
		Spec:          spec,
		TimeoutMs:     durationToMillis(t.TimeoutValue()),
		Options:       runOptions(t),
		MaxConcurrent: max(t.MaxConcurrent, 0),
		OnOverlap:     protocol.OverlapPolicy(t.OnOverlap),
		MaxRetries:    max(t.RetryAttempts, 0),
		RetryDelayMs:  durationPtrToMillis(t.RetryDelay),
		RetryBackoff:  protocol.Backoff(t.RetryBackoff),
		Params:        taskParams(t.Parameters),
		Compose:       composeRef(t.Compose),
		SecretNames:   secretNames(t.Secrets),
	}
	// Absent is true; false is what CheckTrigger and ManuallyControllable refuse.
	if !t.ManualTrigger {
		def.ManualTrigger = new(false)
	}
	if t.Kind.IsService() {
		// Services carry no cron, so they never emit a schedule. A task's
		// retries are maxRetries alone, so only a service has a restart policy.
		def.RestartPolicy = protocol.RestartPolicy(cmp.Or(t.Restart, model.RestartNever))
		def.Service = serviceSettings(t)
		def.Autostart = t.Autostart
	} else {
		applyScheduleFields(&def, t, daemonTZ)
	}
	return def, true
}

// runOptions reports the task's per-run knobs, nil when none is set.
func runOptions(t *model.Task) *protocol.RunOptions {
	opts := protocol.RunOptions{
		Env:            t.Env,
		GracefulStopMs: durationPtrToMillis(t.GracefulStop),
		LogMaxBytes:    max(t.LogMaxSize, 0),
		LogOnFull:      protocol.LogOnFull(t.LogOnFull),
		Failures:       t.FailureTokens,
	}
	if len(opts.Env) == 0 && opts.GracefulStopMs == nil && opts.LogMaxBytes == 0 && opts.LogOnFull == "" && opts.Failures == nil {
		return nil
	}
	return &opts
}

// secretNames lists the task's secret names, sorted, never their values; nil
// when it has none, so the field (and the catalog hash) is unchanged then.
func secretNames(secrets map[string]string) []string {
	if len(secrets) == 0 {
		return nil
	}
	return slices.Sorted(maps.Keys(secrets))
}

// applyScheduleFields fills the cron-task fields: the schedule (disabled for
// autostart = false, the tasks the daemon starts paused), jitter, and the
// catch-up policy.
func applyScheduleFields(def *protocol.TaskDefinition, t *model.Task, daemonTZ string) {
	cron := strings.TrimSpace(t.Cron)
	if cron == "" {
		return
	}
	def.Schedules = []protocol.TaskSchedule{{
		Cron:     cron,
		Timezone: cmp.Or(t.Timezone, daemonTZ),
		Enabled:  !t.StartsPaused(),
	}}
	// nil means neither the task nor [defaults] sets jitter: send nothing and
	// let the station keep its own. An explicit 0 is sent, as "no jitter".
	if t.Jitter != nil {
		def.JitterMs = new(durationToMillis(*t.Jitter))
	}
	// Config load always resolves catch_up (built-in 1 when neither the task nor
	// [defaults] sets it), so a loaded cron task always reports one.
	if t.CatchUp != nil {
		def.CatchUp = catchUpPolicy(*t.CatchUp)
		if *t.CatchUp > 1 {
			def.MaxCatchUpRuns = *t.CatchUp
		}
	}
}

// catchUpPolicy maps the TOML catch_up count to the station's policy name:
// 0 re-runs nothing, 1 only the most recent missed tick, N > 1 up to N of them
// (the cap travels separately as maxCatchUpRuns).
func catchUpPolicy(n int) protocol.CatchUp {
	switch {
	case n <= 0:
		return protocol.CatchUpSkip
	case n == 1:
		return protocol.CatchUpLatest
	default:
		return protocol.CatchUpAll
	}
}

// taskParams converts declared params into the wire list, in declaration
// order: arg params are positional in it.
func taskParams(params []model.TaskParam) []protocol.TaskParam {
	if len(params) == 0 {
		return nil
	}
	out := make([]protocol.TaskParam, 0, len(params))
	for _, p := range params {
		out = append(out, protocol.TaskParam{
			Key:         p.Key,
			Kind:        protocol.ParamKind(p.Kind),
			Type:        protocol.ParamType(cmp.Or(p.Type, model.ParamTypeString)),
			Required:    p.Required,
			Default:     p.Default,
			Choices:     p.Choices,
			AllowCustom: p.AllowCustom,
			Description: p.Description,
		})
	}
	return out
}

// serviceSettings reports a service's supervision settings.
func serviceSettings(t *model.Task) *protocol.ServiceSettings {
	return &protocol.ServiceSettings{
		Instances:           max(t.Instances, 0),
		RestartDelayMs:      durationPtrToMillis(t.RestartDelay),
		RestartBackoff:      protocol.Backoff(t.RestartBackoff),
		BackoffResetAfterMs: durationPtrToMillis(t.HealthyAfter),
	}
}

func composeRef(c *model.TaskComposeRef) *protocol.ComposeRef {
	if c == nil {
		return nil
	}
	return &protocol.ComposeRef{File: c.File, ProjectName: c.ProjectName, Service: c.Service}
}

// tasksHash identifies a task catalog: hello carries it so a station that
// already has this exact catalog skips the tasks:sync.
func tasksHash(catalog protocol.TasksSync) string {
	catalog.Hash = ""
	payload, err := json.Marshal(catalog)
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(payload)
	return hex.EncodeToString(digest[:8])
}

func durationToMillis(d time.Duration) int {
	if d <= 0 {
		return 0
	}
	return int(d.Milliseconds())
}

// durationPtrToMillis is durationToMillis for the *time.Duration fields that
// tell an explicit "0s" apart from unset; so does the wire, unset being nil.
func durationPtrToMillis(d *time.Duration) *int {
	if d == nil {
		return nil
	}
	return new(durationToMillis(*d))
}

// millisToDuration reads a wire duration that may be unset.
func millisToDuration(ms *int) *time.Duration {
	if ms == nil {
		return nil
	}
	return new(time.Duration(max(*ms, 0)) * time.Millisecond)
}

// TaskDefinition's per-task bounds. runwisp.toml doesn't enforce them, so a
// task can be past one; a station then leaves it out of its catalog. Service
// instances are left out: config caps them at the same 64.
const (
	maxTaskDescriptionBytes = 16384
	maxTaskSpecBytes        = 256 << 10
	maxTaskEnvBytes         = 64 << 10
	maxTaskSchedules        = 100
)

// warnPastBounds logs, once per sync, the tasks a station will leave out for
// being past a bound, so the operator sees why they are missing.
func warnPastBounds(defs []protocol.TaskDefinition) {
	var names []string
	for _, def := range defs {
		if pastBound(def) {
			names = append(names, def.Name)
		}
	}
	if names != nil {
		slog.Warn("tasks past the station's size limits (description 16 KiB, spec 256 KiB, env 64 KiB, 100 schedules); the station leaves them out", "tasks", names)
	}
}

func pastBound(def protocol.TaskDefinition) bool {
	env := 0
	if def.Options != nil {
		for k, v := range def.Options.Env {
			env += len(k) + len(v)
		}
	}
	return len(def.Description) > maxTaskDescriptionBytes || len(def.Spec) > maxTaskSpecBytes ||
		env > maxTaskEnvBytes || len(def.Schedules) > maxTaskSchedules
}
