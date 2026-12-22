// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package demo

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
)

// TestDemoConfig pins the embedded demo to the feature set it exists to show
// off: each feature visible in the Web UI or TUI must be used by some unit, so
// a gut-out or a schema drift fails here instead of in a thin-looking demo.
func TestDemoConfig(t *testing.T) {
	cfg := loadDemoConfig(t)

	type pred func(*model.Task) bool
	param := func(k model.ParamKind) pred {
		return func(t *model.Task) bool {
			return slices.ContainsFunc(t.Parameters, func(p model.TaskParam) bool { return p.Kind == k })
		}
	}
	overlap := func(p model.ConcurrencyPolicy) pred {
		return func(t *model.Task) bool { return !t.Kind.IsService() && t.OnOverlap == p }
	}
	cron := func(re string) pred {
		r := regexp.MustCompile(re)
		return func(t *model.Task) bool { return r.MatchString(t.Cron) }
	}
	features := map[string]pred{
		"service":            func(t *model.Task) bool { return t.Kind.IsService() },
		"service instances":  func(t *model.Task) bool { return t.Instances > 1 },
		"health_check":       func(t *model.Task) bool { return t.HealthCheck != nil },
		"depends_on":         func(t *model.Task) bool { return len(t.DependsOn) > 0 },
		"priority":           func(t *model.Task) bool { return t.Priority != 0 },
		"restart_attempts":   func(t *model.Task) bool { return t.RestartAttempts != nil },
		"stopped service":    func(t *model.Task) bool { return t.Kind.IsService() && !t.Autostart },
		"paused schedule":    (*model.Task).StartsPaused,
		"run_on_start":       func(t *model.Task) bool { return t.RunOnStart },
		"manual only":        func(t *model.Task) bool { return t.Cron == "" && t.ManualTrigger && !t.Kind.IsService() },
		"cron only":          func(t *model.Task) bool { return t.Cron != "" && !t.ManualTrigger },
		"on_overlap skip":    overlap(model.PolicySkip),
		"on_overlap queue":   overlap(model.PolicyQueue),
		"on_overlap kill":    overlap(model.PolicyKill),
		"max_concurrent":     func(t *model.Task) bool { return t.MaxConcurrent > 1 },
		"max_queued":         func(t *model.Task) bool { return t.MaxQueued != nil },
		"retries":            func(t *model.Task) bool { return t.RetryAttempts > 0 },
		"timeout":            func(t *model.Task) bool { return t.Timeout != nil },
		"warn_after":         func(t *model.Task) bool { return t.WarnAfter != nil },
		"jitter":             func(t *model.Task) bool { return t.JitterValue() > 0 },
		"catch_up":           func(t *model.Task) bool { return t.CatchUpValue() > 1 },
		"task timezone":      func(t *model.Task) bool { return t.Timezone != "" },
		"secrets":            func(t *model.Task) bool { return len(t.Secrets) > 0 },
		"output failures":    func(t *model.Task) bool { return len(t.Failures.OutputRegexps()) > 0 },
		"log_on_full kill":   func(t *model.Task) bool { return t.LogOnFull == "kill" },
		"keep_skips":         func(t *model.Task) bool { return t.KeepSkips != nil },
		"graceful_stop":      func(t *model.Task) bool { return t.GracefulStop != nil },
		"stop_signal":        func(t *model.Task) bool { return t.StopSignal != "" },
		"env_base clean":     func(t *model.Task) bool { return t.EnvBase == model.EnvBaseClean },
		"umask":              func(t *model.Task) bool { return t.Umask != "" },
		"env param":          param(model.ParamEnv),
		"arg param":          param(model.ParamArg),
		"option param":       param(model.ParamOption),
		"flag param":         param(model.ParamFlag),
		"6-field cron":       cron(`^\S+ \S+ \S+ \S+ \S+ \S+$`),
		"@every":             cron(`^@every `),
		"L day-of-month":     cron(`\bL\b`),
		"W day-of-month":     cron(`\dW\b`),
		"named weekdays":     cron(`[A-Z]{3}-[A-Z]{3}`),
		"group":              func(t *model.Task) bool { return t.Group != "" },
		"description":        func(t *model.Task) bool { return t.Description != "" },
		"working_dir":        func(t *model.Task) bool { return shellOf(t).WorkingDir != "" },
		"agent":              func(t *model.Task) bool { return t.Agent != nil },
		"multi-hour runtime": func(t *model.Task) bool { return t.Name == "reindex-search" },
	}
	for name, has := range features {
		assert.True(t, slices.ContainsFunc(cfg.Tasks, func(task model.Task) bool { return has(&task) }), "no demo unit shows %s", name)
	}

	types := map[string]bool{}
	for _, n := range cfg.Notify.Notifiers {
		types[n.Type] = true
	}
	for _, typ := range []string{"slack", "discord", "telegram", "smtp", "sendmail", "ntfy", "gotify", "webhook"} {
		assert.True(t, types[typ], "no demo notifier of type %s", typ)
	}
	assert.NotEmpty(t, cfg.Daemon.ExternalURL, "demo should set [daemon] external_url so notifications carry deep-links")
}

// The demo is a showcase: it must load clean, with no warning for
// `runwisp validate` or the TUI header to show.
func TestDemoConfigHasNoWarnings(t *testing.T) {
	assert.Empty(t, config.Warnings(loadDemoConfig(t)))
}

// The seeder fakes time by swapping `sleep` for a shell function. A sleep in a
// subshell or a pipeline runs in a child shell whose clock the seeder never
// sees, so demo scripts must call it directly.
func TestDemoScriptsSleepInTheirOwnShell(t *testing.T) {
	bad := regexp.MustCompile(`\$\([^)]*\bsleep\b|\|\s*sleep\b|\bsleep\b[^\n|]*\|`)
	cfg := loadDemoConfig(t)
	for i := range cfg.Tasks {
		task := &cfg.Tasks[i]
		for n, line := range strings.Split(shellOf(task).Script, "\n") {
			assert.False(t, bad.MatchString(line), "%s line %d sleeps outside the script's own shell: %s", task.Name, n+1, line)
		}
	}
}

func shellOf(t *model.Task) *model.ShellExecution {
	if sh, ok := t.ResolvedExecutionDef().(*model.ShellExecution); ok {
		return sh
	}
	return &model.ShellExecution{}
}
