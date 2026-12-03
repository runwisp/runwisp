// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testTask(name string) model.Task {
	return model.Task{
		Name:          name,
		Run:           "echo hello",
		MaxConcurrent: 1,
		OnOverlap:     model.PolicyQueue,
	}
}

func writeTOML(t *testing.T, content string) string {
	t.Helper()
	tmpfile, err := os.CreateTemp("", "config-*.toml")
	require.NoError(t, err)
	_, err = tmpfile.Write([]byte(content))
	require.NoError(t, err)
	require.NoError(t, tmpfile.Close())
	t.Cleanup(func() { _ = os.Remove(tmpfile.Name()) })
	return tmpfile.Name()
}

func TestLoad(t *testing.T) {
	t.Run("valid config", func(t *testing.T) {
		path := writeTOML(t, `
[daemon]
timezone = "UTC"

[defaults]
timeout = "30m"
log_max_size = "200mb"
log_on_full = "drop_old"
keep_runs = 25
keep_for = "14d"

[storage]
max_size = "5gb"
min_free_space = "500mb"

[tasks.test-task]
description = "says hello"
cron = "*/5 * * * *"
on_overlap = "skip"
run = "echo hello"
`)

		cfg, err := Load(path)
		require.NoError(t, err)
		require.Len(t, cfg.Tasks, 1)

		task := cfg.Tasks[0]
		assert.Equal(t, "test-task", task.Name)
		assert.Equal(t, "*/5 * * * *", task.Cron)
		assert.True(t, task.ManualTrigger)
		assert.Equal(t, model.PolicySkip, task.OnOverlap)
		assert.Equal(t, 1, task.MaxConcurrent)
		assert.Equal(t, 30*time.Minute, task.TimeoutValue())
		assert.Equal(t, int64(200*1024*1024), task.LogMaxSize)
		assert.Equal(t, "drop_old", task.LogOnFull)
		assert.Equal(t, 25, *task.KeepRuns)
		assert.Equal(t, 14*24*time.Hour, task.KeepFor)
		assert.Equal(t, int64(5*1024*1024*1024), cfg.Storage.MaxSize)
		assert.Equal(t, int64(500*1024*1024), cfg.Storage.MinFreeSpace)
		assert.Equal(t, "UTC", cfg.Scheduler.Timezone)
		assert.Equal(t, TimezoneSourceConfig, cfg.Scheduler.Source)
	})

	t.Run("trusted_proxies normalised and bare IP gains host mask", func(t *testing.T) {
		path := writeTOML(t, `
[daemon]
trusted_proxies = ["10.0.0.0/8", "127.0.0.1"]

[tasks.t]
cron = "* * * * *"
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, []string{"10.0.0.0/8", "127.0.0.1/32"}, cfg.Daemon.TrustedProxies)
	})

	t.Run("RUNWISP_TRUSTED_PROXIES overrides trusted_proxies for the daemon only", func(t *testing.T) {
		t.Setenv("RUNWISP_TRUSTED_PROXIES", "192.168.1.1, 10.0.0.0/8")
		path := writeTOML(t, `
[daemon]
trusted_proxies = ["172.16.0.0/12"]

[tasks.t]
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, []string{"172.16.0.0/12"}, cfg.Daemon.TrustedProxies, "Load alone ignores the env var")
		require.NoError(t, ApplyDaemonEnv(cfg))
		assert.Equal(t, []string{"192.168.1.1/32", "10.0.0.0/8"}, cfg.Daemon.TrustedProxies,
			"a reload must see the env list, not a TOML edit that can't take effect")

		t.Setenv("RUNWISP_TRUSTED_PROXIES", "0.0.0.0/0")
		_, err = Load(path)
		require.NoError(t, err, "a bad env value must not fail commands that only read the config")
		err = ApplyDaemonEnv(cfg)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "RUNWISP_TRUSTED_PROXIES")
	})

	t.Run("trusted_proxies catch-all rejected at load", func(t *testing.T) {
		path := writeTOML(t, `
[daemon]
trusted_proxies = ["0.0.0.0/0"]

[tasks.t]
cron = "* * * * *"
run = "echo hi"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "daemon.trusted_proxies")
	})

	t.Run("colon in quoted task name", func(t *testing.T) {
		path := writeTOML(t, `
[tasks."db:backup"]
cron = "*/5 * * * *"
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		require.Len(t, cfg.Tasks, 1)
		assert.Equal(t, "db:backup", cfg.Tasks[0].Name)
	})

	t.Run("manual_trigger explicit false is preserved", func(t *testing.T) {
		path := writeTOML(t, `
[daemon]
timezone = "UTC"

[tasks.silent]
manual_trigger = false
cron = "*/5 * * * *"
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		require.Len(t, cfg.Tasks, 1)
		assert.False(t, cfg.Tasks[0].ManualTrigger)
	})

	t.Run("manual_trigger defaults to true when absent", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.loud]
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		require.Len(t, cfg.Tasks, 1)
		assert.True(t, cfg.Tasks[0].ManualTrigger)
	})

	t.Run("unknown keys are rejected", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
run = "echo hi"
bogus = 1
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unknown key")
	})

	t.Run("malformed timeout is rejected at load", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
timeout = "garbage"
run = "echo hi"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "timeout")
	})

	t.Run("malformed log_max_size is rejected at load", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
log_max_size = "abc"
run = "echo hi"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "log_max_size")
	})

	t.Run("service with defaults", func(t *testing.T) {
		path := writeTOML(t, `
[services.web]
run = "exec ./bin/web"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		require.Len(t, cfg.Tasks, 1)
		s := cfg.Tasks[0]
		assert.Equal(t, model.KindService, s.Kind)
		assert.Equal(t, "Services", s.Group)
		assert.Equal(t, model.RestartAlways, s.Restart)
		assert.Equal(t, model.PolicySkip, s.OnOverlap)
		assert.Equal(t, 1, s.Instances)
		require.NotNil(t, s.RestartDelay)
		assert.Equal(t, time.Second, *s.RestartDelay)
		assert.Equal(t, model.BackoffExponential, s.RestartBackoff)
		require.NotNil(t, s.HealthyAfter)
		assert.Equal(t, DefaultHealthyAfter, *s.HealthyAfter)
		assert.True(t, s.ManualTrigger)
	})

	t.Run("service can narrow restart away from the always default", func(t *testing.T) {
		path := writeTOML(t, `
[services.web]
run = "exec ./bin/web"
restart = "on_failure"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		require.Len(t, cfg.Tasks, 1)
		assert.Equal(t, model.RestartOnFailure, cfg.Tasks[0].Restart)
	})

	t.Run("service rejects invalid restart value", func(t *testing.T) {
		path := writeTOML(t, `
[services.web]
run = "exec ./bin/web"
restart = "sometimes"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "restart")
	})

	t.Run("service with multiple instances", func(t *testing.T) {
		path := writeTOML(t, `
[services.worker]
instances = 5
run = "exec ./bin/worker"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		require.Len(t, cfg.Tasks, 1)
		assert.Equal(t, 5, cfg.Tasks[0].Instances)
	})

	t.Run("service rejects cron", func(t *testing.T) {
		path := writeTOML(t, `
[services.web]
cron = "* * * * *"
run = "exec ./bin/web"
`)
		_, err := Load(path)
		require.Error(t, err)
	})

	t.Run("service rejects max_concurrent (not a service knob)", func(t *testing.T) {
		path := writeTOML(t, `
[services.web]
max_concurrent = 3
run = "exec ./bin/web"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unknown key")
	})

	t.Run("service rejects max_queued (not a service knob)", func(t *testing.T) {
		path := writeTOML(t, `
[services.web]
max_queued = 10
run = "exec ./bin/web"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unknown key")
	})

	t.Run("service rejects on_overlap (never consulted for service starts)", func(t *testing.T) {
		path := writeTOML(t, `
[services.web]
on_overlap = "skip"
run = "exec ./bin/web"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "on_overlap is only valid on [tasks.*]")
	})

	t.Run("service manual_trigger locks it against manual stop/restart/start", func(t *testing.T) {
		path := writeTOML(t, `
[services.web]
manual_trigger = false
run = "exec ./bin/web"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		require.Len(t, cfg.Tasks, 1)
		assert.False(t, cfg.Tasks[0].ManualTrigger)
		assert.False(t, cfg.Tasks[0].ManuallyControllable())
	})

	t.Run("service manual_trigger defaults to true when absent", func(t *testing.T) {
		path := writeTOML(t, `
[services.web]
run = "exec ./bin/web"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		require.Len(t, cfg.Tasks, 1)
		assert.True(t, cfg.Tasks[0].ManualTrigger)
		assert.True(t, cfg.Tasks[0].ManuallyControllable())
	})

	t.Run("task rejects restart", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.web]
restart = "always"
run = "exec ./bin/web"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "restart is only valid on [services.*]")
	})

	t.Run("task rejects instances", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.web]
instances = 3
run = "exec ./bin/web"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "instances is only valid on [services.*]")
	})

	t.Run("name collision between tasks and services", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.foo]
run = "echo hi"

[services.foo]
run = "exec ./bin/foo"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "used by both")
	})

	t.Run("service with too many instances rejected", func(t *testing.T) {
		path := writeTOML(t, `
[services.web]
instances = 65
run = "exec ./bin/web"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "instances")
	})
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name    string
		cfg     *Config
		wantErr string
	}{
		{
			name: "valid config",
			cfg:  &Config{Tasks: []model.Task{testTask("task1")}},
		},
		{
			name: "missing name",
			cfg: &Config{
				Tasks: []model.Task{{Run: "echo hello", MaxConcurrent: 1, OnOverlap: model.PolicyQueue}},
			},
			wantErr: "task name is required",
		},
		{
			name: "missing run command",
			cfg: &Config{
				Tasks: []model.Task{{Name: "task1", MaxConcurrent: 1, OnOverlap: model.PolicyQueue}},
			},
			wantErr: "run command is required",
		},
		{
			name: "duplicate name",
			cfg: &Config{
				Tasks: []model.Task{testTask("task1"), testTask("task1")},
			},
			wantErr: "duplicate task name",
		},
		{
			name: "invalid on_overlap",
			cfg: &Config{
				Tasks: []model.Task{{
					Name:          "task1",
					Run:           "echo hello",
					MaxConcurrent: 1,
					OnOverlap:     "invalid",
				}},
			},
			wantErr: "invalid on_overlap",
		},
		{
			name: "invalid retry_backoff",
			cfg: &Config{
				Tasks: []model.Task{{
					Name:          "task1",
					Run:           "echo hello",
					MaxConcurrent: 1,
					OnOverlap:     model.PolicyQueue,
					RetryBackoff:  "weird",
				}},
			},
			wantErr: "invalid retry_backoff",
		},
		{
			name: "invalid log_on_full",
			cfg: &Config{
				Tasks: []model.Task{{
					Name:          "task1",
					Run:           "echo hello",
					MaxConcurrent: 1,
					OnOverlap:     model.PolicyQueue,
					LogOnFull:     "tail",
				}},
			},
			wantErr: "invalid log_on_full",
		},
		{
			name: "invalid catch_up",
			cfg: &Config{
				Tasks: []model.Task{{
					Name:          "task1",
					Run:           "echo hello",
					MaxConcurrent: 1,
					OnOverlap:     model.PolicyQueue,
					CatchUp:       intPtr(-1),
				}},
			},
			wantErr: "invalid catch_up",
		},
		{
			name: "multi-run catch_up with on_overlap skip",
			cfg: &Config{
				Tasks: []model.Task{{
					Name:          "task1",
					Run:           "echo hello",
					MaxConcurrent: 1,
					OnOverlap:     model.PolicySkip,
					CatchUp:       intPtr(5),
				}},
			},
			wantErr: "invalid catch_up for task task1",
		},
		{
			name: "multi-run catch_up with on_overlap kill",
			cfg: &Config{
				Tasks: []model.Task{{
					Name:          "task1",
					Run:           "echo hello",
					MaxConcurrent: 1,
					OnOverlap:     model.PolicyKill,
					CatchUp:       intPtr(5),
				}},
			},
			wantErr: "invalid catch_up for task task1",
		},
		{
			name: "invalid restart",
			cfg: &Config{
				Tasks: []model.Task{{
					Name:          "task1",
					Run:           "echo hello",
					MaxConcurrent: 1,
					OnOverlap:     model.PolicyQueue,
					Restart:       "on-failure",
				}},
			},
			wantErr: "invalid restart",
		},
		{
			name: "max_concurrent above cap",
			cfg: &Config{
				Tasks: []model.Task{{
					Name:          "task1",
					Run:           "echo hello",
					MaxConcurrent: MaxConcurrentCap + 1,
					OnOverlap:     model.PolicyQueue,
				}},
			},
			wantErr: "max_concurrent",
		},
		{
			name: "max_queued above cap",
			cfg: &Config{
				Tasks: []model.Task{{
					Name:          "task1",
					Run:           "echo hello",
					MaxConcurrent: 1,
					MaxQueued:     intPtr(MaxQueuedCap + 1),
					OnOverlap:     model.PolicyQueue,
				}},
			},
			wantErr: "max_queued",
		},
		{
			name: "retry_attempts above cap",
			cfg: &Config{
				Tasks: []model.Task{{
					Name:          "task1",
					Run:           "echo hello",
					MaxConcurrent: 1,
					OnOverlap:     model.PolicyQueue,
					RetryAttempts: RetryAttemptsCap + 1,
				}},
			},
			wantErr: "retry_attempts",
		},
		{
			name: "negative graceful_stop",
			cfg: &Config{
				Tasks: []model.Task{{
					Name:          "task1",
					Run:           "echo hello",
					MaxConcurrent: 1,
					OnOverlap:     model.PolicyQueue,
					GracefulStop:  durPtr(-time.Second),
				}},
			},
			wantErr: "graceful_stop",
		},
		{
			name: "negative timeout",
			cfg: &Config{
				Tasks: []model.Task{{
					Name:          "task1",
					Run:           "echo hello",
					MaxConcurrent: 1,
					OnOverlap:     model.PolicyQueue,
					Timeout:       durPtr(-time.Second),
				}},
			},
			wantErr: "timeout",
		},
		{
			name: "negative retry_delay",
			cfg: &Config{
				Tasks: []model.Task{{
					Name:          "task1",
					Run:           "echo hello",
					MaxConcurrent: 1,
					OnOverlap:     model.PolicyQueue,
					RetryDelay:    durPtr(-time.Second),
				}},
			},
			wantErr: "retry_delay",
		},
		{
			name: "negative restart_delay",
			cfg: &Config{
				Tasks: []model.Task{{
					Name:          "task1",
					Run:           "echo hello",
					MaxConcurrent: 1,
					OnOverlap:     model.PolicyQueue,
					RestartDelay:  durPtr(-time.Second),
				}},
			},
			wantErr: "restart_delay",
		},
		{
			name: "negative shutdown_timeout",
			cfg: &Config{
				Daemon: Daemon{ShutdownTimeout: -time.Second},
				Tasks:  []model.Task{testTask("ok")},
			},
			wantErr: "daemon.shutdown_timeout",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Validate(tt.cfg)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			assert.NoError(t, err)
		})
	}
}

func TestApplyDefaults(t *testing.T) {
	cfg := &Config{
		Defaults: Defaults{
			Timeout:    45 * time.Minute,
			LogMaxSize: 200 * 1024 * 1024,
			LogOnFull:  "drop_old",
			KeepRuns:   intPtr(25),
			KeepFor:    14 * 24 * time.Hour,
		},
		Tasks: []model.Task{
			{Name: "uses-defaults", Run: "echo 1"},
			{
				Name:          "overrides",
				Run:           "echo 2",
				Timeout:       durPtr(10 * time.Minute),
				MaxConcurrent: 5,
				OnOverlap:     model.PolicySkip,
				LogMaxSize:    50 * 1024 * 1024,
				LogOnFull:     "kill",
				KeepRuns:      intPtr(5),
			},
		},
	}

	ApplyDefaults(cfg)

	defaulted := cfg.Tasks[0]
	assert.Equal(t, 1, defaulted.MaxConcurrent)
	assert.Equal(t, model.PolicyQueue, defaulted.OnOverlap)
	assert.Equal(t, model.DefaultCatchUp, defaulted.CatchUpValue())
	assert.Equal(t, 45*time.Minute, defaulted.TimeoutValue())
	assert.Equal(t, int64(200*1024*1024), defaulted.LogMaxSize)
	assert.Equal(t, "drop_old", defaulted.LogOnFull)
	assert.Equal(t, 25, *defaulted.KeepRuns)
	assert.Equal(t, 14*24*time.Hour, defaulted.KeepFor)
	assert.Equal(t, DefaultGracefulStop, defaulted.GracefulStopValue())
	assert.Equal(t, model.DefaultMaxQueued, defaulted.MaxQueuedValue())

	overridden := cfg.Tasks[1]
	assert.Equal(t, 5, overridden.MaxConcurrent)
	assert.Equal(t, model.PolicySkip, overridden.OnOverlap)
	assert.Equal(t, 10*time.Minute, overridden.TimeoutValue())
	assert.Equal(t, int64(50*1024*1024), overridden.LogMaxSize)
	assert.Equal(t, "kill", overridden.LogOnFull)
	assert.Equal(t, 5, *overridden.KeepRuns)
	assert.Equal(t, 14*24*time.Hour, overridden.KeepFor)

	// Daemon shutdown_timeout fills in from the built-in default when
	// the operator omits it.
	assert.Equal(t, DefaultDaemonShutdown, cfg.Daemon.ShutdownTimeout)
	// [defaults] healthy_after picks up the built-in default too.
	require.NotNil(t, cfg.Defaults.HealthyAfter)
	assert.Equal(t, DefaultHealthyAfter, *cfg.Defaults.HealthyAfter)
}

// The task's own failures list is kept as tokens for the station; an inherited
// one is not, so the station doesn't get a copy of [defaults].
func TestFailureTokensKeepOwnList(t *testing.T) {
	path := writeTOML(t, `
[defaults]
failures = ["failed"]

[tasks.own]
run = "echo hi"
failures = ["+stopped", "+output:boom"]

[tasks.inherited]
run = "echo hi"
`)
	cfg, err := Load(path)
	require.NoError(t, err)
	byName := map[string]*model.Task{}
	for i := range cfg.Tasks {
		byName[cfg.Tasks[i].Name] = &cfg.Tasks[i]
	}
	assert.Equal(t, []string{"+stopped", "+output:boom"}, byName["own"].FailureTokens)
	assert.Nil(t, byName["inherited"].FailureTokens)
}

func TestFailuresClassification(t *testing.T) {
	t.Run("omitted → built-in default set treats missed as a failure", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.True(t, cfg.Tasks[0].IsFailureReason(model.ReasonMissed, 0, false))
		assert.True(t, cfg.Tasks[0].IsFailureReason(model.ReasonFailed, 1, false))
		assert.False(t, cfg.Tasks[0].IsFailureReason(model.ReasonStopped, 0, false))
	})

	t.Run("per-task failures without missed demotes it", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
run = "echo hi"
failures = ["failed", "crashed"]
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.False(t, cfg.Tasks[0].IsFailureReason(model.ReasonMissed, 0, false),
			"a task that omits missed from failures is not alerted on misses")
		assert.True(t, cfg.Tasks[0].IsFailureReason(model.ReasonFailed, 1, false))
	})

	t.Run("per-task failures can promote stopped", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
run = "echo hi"
failures = ["failed", "stopped"]
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.True(t, cfg.Tasks[0].IsFailureReason(model.ReasonStopped, 0, false),
			"promoting stopped makes a killed run count as a failure")
	})

	t.Run("omitted inherits failures from defaults", func(t *testing.T) {
		path := writeTOML(t, `
[defaults]
failures = ["failed"]

[tasks.inheritor]
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.False(t, cfg.Tasks[0].IsFailureReason(model.ReasonMissed, 0, false),
			"a task that omits the key inherits the [defaults] set (missed demoted)")
		assert.True(t, cfg.Tasks[0].IsFailureReason(model.ReasonFailed, 1, false))
	})

	t.Run("per-task failures wins over defaults", func(t *testing.T) {
		path := writeTOML(t, `
[defaults]
failures = ["failed"]

[tasks.loud]
run = "echo hi"
failures = ["failed", "missed"]
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.True(t, cfg.Tasks[0].IsFailureReason(model.ReasonMissed, 0, false),
			"a per-task failures list overrides [defaults]")
	})

	t.Run("exit-code range tokens classify specific codes", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.rsync]
run = "rsync ..."
failures = ["timeout", "23", "30-35"]
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		task := cfg.Tasks[0]
		assert.True(t, task.IsFailureReason(model.ReasonFailed, 23, false), "exit 23 is a failure")
		assert.True(t, task.IsFailureReason(model.ReasonFailed, 32, false), "exit 32 is within 30-35")
		assert.False(t, task.IsFailureReason(model.ReasonFailed, 50, false), "exit 50 matches no token")
		assert.True(t, task.IsFailureReason(model.ReasonTimeout, 0, false), "timeout reason still classified")
	})

	t.Run("rejects succeeded as a failure token", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
run = "echo hi"
failures = ["succeeded"]
`)
		_, err := Load(path)
		require.Error(t, err)
	})

	t.Run("rejects out-of-range exit token", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
run = "echo hi"
failures = ["300"]
`)
		_, err := Load(path)
		require.Error(t, err)
	})

	t.Run("delta -missed drops from the inherited default", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
run = "echo hi"
failures = ["-missed"]
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		task := cfg.Tasks[0]
		assert.False(t, task.IsFailureReason(model.ReasonMissed, 0, false),
			"-missed drops just missed from the built-in default")
		assert.True(t, task.IsFailureReason(model.ReasonFailed, 1, false),
			"the rest of the default set is retained")
		assert.True(t, task.IsFailureReason(model.ReasonTimeout, 0, false))
	})

	t.Run("delta +stopped adds to the inherited default", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
run = "echo hi"
failures = ["+stopped"]
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		task := cfg.Tasks[0]
		assert.True(t, task.IsFailureReason(model.ReasonStopped, 0, false), "+stopped adds stopped")
		assert.True(t, task.IsFailureReason(model.ReasonMissed, 0, false), "default missed still present")
	})

	t.Run("task delta adjusts the resolved [defaults] set, not the built-in", func(t *testing.T) {
		path := writeTOML(t, `
[defaults]
failures = ["failed"]

[tasks.t]
run = "echo hi"
failures = ["+stopped"]
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		task := cfg.Tasks[0]
		assert.True(t, task.IsFailureReason(model.ReasonStopped, 0, false), "delta adds stopped")
		assert.True(t, task.IsFailureReason(model.ReasonFailed, 1, false), "inherited [defaults] failed kept")
		assert.False(t, task.IsFailureReason(model.ReasonMissed, 0, false),
			"delta applies on top of [defaults] (which dropped missed), not the built-in default")
	})

	t.Run("[defaults] delta adjusts the built-in default", func(t *testing.T) {
		path := writeTOML(t, `
[defaults]
failures = ["-missed"]

[tasks.t]
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		task := cfg.Tasks[0]
		assert.False(t, task.IsFailureReason(model.ReasonMissed, 0, false),
			"[defaults] -missed drops missed daemon-wide")
		assert.True(t, task.IsFailureReason(model.ReasonFailed, 1, false))
	})

	t.Run("output patterns inherit from [defaults] and a task delta drops them", func(t *testing.T) {
		path := writeTOML(t, `
[defaults]
failures = ["+output:ERROR", "+output:(?i)fatal"]

[tasks.inherits]
run = "echo hi"

[tasks.drops]
run = "echo hi"
failures = ["-output:ERROR"]
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		byName := map[string]*model.Task{}
		for i := range cfg.Tasks {
			byName[cfg.Tasks[i].Name] = &cfg.Tasks[i]
		}
		assert.Equal(t, []string{"ERROR", "(?i)fatal"}, byName["inherits"].Failures.OutputPatterns)
		assert.Equal(t, []string{"(?i)fatal"}, byName["drops"].Failures.OutputPatterns)
		assert.True(t, byName["drops"].IsFailureReason(model.ReasonFailed, 1, false),
			"the inherited failed reason survives the delta")
	})

	t.Run("rejects an invalid output pattern", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
run = "echo hi"
failures = ["+output:("]
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not a valid output pattern")
	})

	t.Run("rejects mixing bare and delta tokens", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
run = "echo hi"
failures = ["failed", "-missed"]
`)
		_, err := Load(path)
		require.Error(t, err)
	})
}

func TestJitterRules(t *testing.T) {
	t.Run("explicit jitter parses on a task", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
cron = "0 3 * * *"
jitter = "30m"
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, 30*time.Minute, cfg.Tasks[0].JitterValue())
	})

	t.Run("omitted jitter inherits from defaults", func(t *testing.T) {
		path := writeTOML(t, `
[defaults]
jitter = "5m"

[tasks.inheritor]
cron = "0 3 * * *"
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, 5*time.Minute, cfg.Tasks[0].JitterValue(),
			"a cron task that omits jitter inherits [defaults] jitter")
	})

	t.Run("explicit task jitter overrides defaults", func(t *testing.T) {
		path := writeTOML(t, `
[defaults]
jitter = "5m"

[tasks.loud]
cron = "0 3 * * *"
jitter = "1m"
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, time.Minute, cfg.Tasks[0].JitterValue())
	})

	t.Run("services never inherit defaults jitter", func(t *testing.T) {
		path := writeTOML(t, `
[defaults]
jitter = "5m"

[services.svc]
run = "exec ./bin/svc"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		require.Len(t, cfg.Tasks, 1)
		assert.Equal(t, time.Duration(0), cfg.Tasks[0].JitterValue(),
			"a service must not pick up [defaults] jitter — it has no fire time to spread")
	})

	t.Run("explicit jitter on a service is rejected as unknown", func(t *testing.T) {
		path := writeTOML(t, `
[services.svc]
run = "exec ./bin/svc"
jitter = "5m"
`)
		_, err := Load(path)
		require.Error(t, err, "jitter is not a [services.*] key")
	})

	t.Run("negative jitter is rejected", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
cron = "0 3 * * *"
jitter = "-5m"
run = "echo hi"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "jitter")
	})

	t.Run("above-cap jitter is rejected", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
cron = "0 3 * * *"
jitter = "25h"
run = "echo hi"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "jitter")
	})

	t.Run("above-cap defaults jitter is rejected", func(t *testing.T) {
		path := writeTOML(t, `
[defaults]
jitter = "25h"

[tasks.t]
cron = "0 3 * * *"
run = "echo hi"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "jitter")
	})

	t.Run("zero jitter on a cron task is accepted", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
cron = "0 3 * * *"
jitter = "0s"
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, time.Duration(0), cfg.Tasks[0].JitterValue(),
			"explicit zero jitter is the no-spread case, not an error")
	})

	t.Run("explicit zero jitter opts out of a defaults jitter", func(t *testing.T) {
		path := writeTOML(t, `
[defaults]
jitter = "5m"

[tasks.t]
cron = "0 3 * * *"
jitter = "0s"
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		require.NotNil(t, cfg.Tasks[0].Jitter, "an explicit 0s must be kept, not treated as omitted")
		assert.Equal(t, time.Duration(0), cfg.Tasks[0].JitterValue(),
			"an explicit jitter = 0s must NOT inherit [defaults] jitter")
	})

	t.Run("jitter on a cron-less task is tolerated", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
jitter = "5m"
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, 5*time.Minute, cfg.Tasks[0].JitterValue(),
			"jitter on a cron-less task is a harmless no-op, like catch_up")
	})
}

func TestTimeoutInheritance(t *testing.T) {
	t.Run("omitted timeout inherits from defaults", func(t *testing.T) {
		path := writeTOML(t, `
[defaults]
timeout = "30m"

[tasks.t]
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, 30*time.Minute, cfg.Tasks[0].TimeoutValue())
	})

	t.Run("explicit zero timeout opts out of a defaults timeout", func(t *testing.T) {
		path := writeTOML(t, `
[defaults]
timeout = "30m"

[tasks.t]
run = "echo hi"
timeout = "0s"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		require.NotNil(t, cfg.Tasks[0].Timeout, "an explicit 0s must be kept, not treated as omitted")
		assert.Equal(t, time.Duration(0), cfg.Tasks[0].TimeoutValue(),
			"an explicit timeout = 0s (run with no timeout) must NOT inherit [defaults] timeout")
	})

	t.Run("no defaults and omitted timeout means no timeout", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Nil(t, cfg.Tasks[0].Timeout)
		assert.Equal(t, time.Duration(0), cfg.Tasks[0].TimeoutValue())
	})
}

func TestKeepRunsRules(t *testing.T) {
	t.Run("positive integer is preserved", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
keep_runs = 25
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, 25, *cfg.Tasks[0].KeepRuns)
	})

	t.Run("omitted keep_runs inherits from defaults", func(t *testing.T) {
		path := writeTOML(t, `
[defaults]
keep_runs = 50

[tasks.inheritor]
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, 50, *cfg.Tasks[0].KeepRuns)
	})

	t.Run("explicit zero keeps none and does not inherit", func(t *testing.T) {
		path := writeTOML(t, `
[defaults]
keep_runs = 50

[tasks.ephemeral]
keep_runs = 0
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		require.NotNil(t, cfg.Tasks[0].KeepRuns)
		assert.Equal(t, 0, *cfg.Tasks[0].KeepRuns)
	})

	t.Run("negative integer is rejected", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
keep_runs = -1
run = "echo hi"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "keep_runs")
	})

	t.Run("above-cap value is rejected", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
keep_runs = 1000001
run = "echo hi"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "keep_runs")
	})
}

func TestKeepSkipsRules(t *testing.T) {
	t.Run("inherits from defaults and a task can override it", func(t *testing.T) {
		path := writeTOML(t, `
[defaults]
keep_skips = 50

[tasks.inheritor]
run = "echo hi"

[tasks.own]
keep_skips = 0
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		byName := map[string]*int{}
		for _, task := range cfg.Tasks {
			byName[task.Name] = task.KeepSkips
		}
		require.NotNil(t, byName["inheritor"])
		assert.Equal(t, 50, *byName["inheritor"])
		require.NotNil(t, byName["own"])
		assert.Equal(t, 0, *byName["own"])
	})

	t.Run("unset stays nil", func(t *testing.T) {
		cfg, err := Load(writeTOML(t, "[tasks.t]\nrun = \"echo hi\"\n"))
		require.NoError(t, err)
		assert.Nil(t, cfg.Tasks[0].KeepSkips)
	})

	for _, bad := range []string{"-1", "1000001"} {
		t.Run("rejects "+bad, func(t *testing.T) {
			_, err := Load(writeTOML(t, "[tasks.t]\nkeep_skips = "+bad+"\nrun = \"echo hi\"\n"))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "keep_skips")
		})
	}
}

func TestKeepForRules(t *testing.T) {
	t.Run("positive duration is preserved", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
keep_for = "30d"
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, 30*24*time.Hour, cfg.Tasks[0].KeepFor)
	})

	t.Run("omitted keep_for inherits from defaults", func(t *testing.T) {
		path := writeTOML(t, `
[defaults]
keep_for = "30d"

[tasks.inheritor]
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, 30*24*time.Hour, cfg.Tasks[0].KeepFor)
	})

	t.Run("zero is rejected", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
keep_for = "0s"
run = "echo hi"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "keep_for")
	})

	t.Run("negative duration is rejected", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
keep_for = "-30d"
run = "echo hi"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "keep_for")
	})

	// KeepForCap is ~100 years (36500d). A value exactly at the cap loads; just
	// over it is rejected as a typo guard. Covers both a per-task keep_for and
	// the [defaults] keep_for, which share validateKeepFor.
	t.Run("at cap is accepted", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
keep_for = "36500d"
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, KeepForCap, cfg.Tasks[0].KeepFor)
	})

	t.Run("above cap is rejected", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
keep_for = "36501d"
run = "echo hi"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "keep_for")
		assert.Contains(t, err.Error(), "exceeds the cap")
	})

	// A value so large it overflows int64 nanoseconds is rejected even before
	// the cap check, by the duration parser itself. Either way it never loads.
	t.Run("overflowing value is rejected", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
keep_for = "999999d"
run = "echo hi"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "keep_for")
	})

	t.Run("above cap in defaults is rejected", func(t *testing.T) {
		path := writeTOML(t, `
[defaults]
keep_for = "36501d"

[tasks.t]
run = "echo hi"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "keep_for")
		assert.Contains(t, err.Error(), "exceeds the cap")
	})
}

// An explicit graceful_stop = "0s" means "kill immediately, no grace window"
// and must survive defaulting as a real zero (the pointer distinguishes it from
// an omitted key, which would inherit DefaultGracefulStop). Locking that.
func TestGracefulStopZeroAccepted(t *testing.T) {
	path := writeTOML(t, `
[tasks.t]
graceful_stop = "0s"
run = "echo hi"
`)
	cfg, err := Load(path)
	require.NoError(t, err)
	require.NotNil(t, cfg.Tasks[0].GracefulStop)
	assert.Equal(t, time.Duration(0), *cfg.Tasks[0].GracefulStop)
}

// An omitted graceful_stop inherits the built-in default.
func TestGracefulStopOmittedDefaults(t *testing.T) {
	path := writeTOML(t, `
[tasks.t]
run = "echo hi"
`)
	cfg, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, DefaultGracefulStop, cfg.Tasks[0].GracefulStopValue())
}

func TestLogMaxSizeRules(t *testing.T) {
	t.Run("zero bytes are rejected", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
log_max_size = "0"
run = "echo hi"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "log_max_size")
	})

	t.Run("positive byte size is preserved", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
log_max_size = "200mb"
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, int64(200*1024*1024), cfg.Tasks[0].LogMaxSize)
	})
}

func TestSchedulerTimezoneFallback(t *testing.T) {
	t.Run("explicit timezone flagged as config-sourced", func(t *testing.T) {
		path := writeTOML(t, `
[daemon]
timezone = "UTC"

[tasks.nightly]
cron = "0 2 * * *"
run  = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, "UTC", cfg.Scheduler.Timezone)
		assert.Equal(t, TimezoneSourceConfig, cfg.Scheduler.Source)
	})

	t.Run("missing timezone falls back to system zone, not an error", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.nightly]
cron = "0 2 * * *"
run  = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.NotEmpty(t, cfg.Scheduler.Timezone)
		assert.Equal(t, TimezoneSourceSystem, cfg.Scheduler.Source)
	})

	t.Run("invalid timezone is rejected", func(t *testing.T) {
		path := writeTOML(t, `
[daemon]
timezone = "Not/A/Zone"

[tasks.t]
cron = "* * * * *"
run = "echo hi"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "timezone")
	})

	t.Run("per-task timezone overrides scheduler default", func(t *testing.T) {
		path := writeTOML(t, `
[daemon]
timezone = "UTC"

[tasks.nightly]
cron     = "0 2 * * *"
timezone = "America/New_York"
run      = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, "America/New_York", cfg.Tasks[0].Timezone)
	})
}

func TestCatchUpRules(t *testing.T) {
	t.Run("omitted defaults to 1 (most recent)", func(t *testing.T) {
		path := writeTOML(t, `
[daemon]
timezone = "UTC"

[tasks.t]
cron = "* * * * *"
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, 1, cfg.Tasks[0].CatchUpValue())
	})

	t.Run("explicit 0 (skip) is a non-nil zero", func(t *testing.T) {
		path := writeTOML(t, `
[daemon]
timezone = "UTC"

[tasks.t]
cron     = "* * * * *"
catch_up = 0
run      = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		require.NotNil(t, cfg.Tasks[0].CatchUp)
		assert.Equal(t, 0, *cfg.Tasks[0].CatchUp)
	})

	t.Run("positive value is preserved", func(t *testing.T) {
		path := writeTOML(t, `
[daemon]
timezone = "UTC"

[tasks.t]
cron       = "* * * * *"
catch_up   = 50
on_overlap = "queue"
run        = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, 50, cfg.Tasks[0].CatchUpValue())
	})

	t.Run("negative is rejected", func(t *testing.T) {
		path := writeTOML(t, `
[daemon]
timezone = "UTC"

[tasks.t]
cron     = "* * * * *"
catch_up = -1
run      = "echo hi"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "catch_up")
	})

	t.Run("value at the cap is accepted", func(t *testing.T) {
		path := writeTOML(t, fmt.Sprintf(`
[daemon]
timezone = "UTC"

[tasks.t]
cron       = "* * * * *"
catch_up   = %d
on_overlap = "queue"
run        = "echo hi"
`, CatchUpCap))
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, CatchUpCap, cfg.Tasks[0].CatchUpValue())
	})

	t.Run("value above the cap is rejected", func(t *testing.T) {
		path := writeTOML(t, `
[daemon]
timezone = "UTC"

[tasks.t]
cron       = "* * * * *"
catch_up   = 100000
on_overlap = "queue"
run        = "echo hi"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "catch_up")
		assert.Contains(t, err.Error(), "cap")
	})
}

func TestApplyDefaultsBuiltinFallback(t *testing.T) {
	cfg := &Config{
		Tasks: []model.Task{{Name: "bare", Run: "echo hi"}},
	}

	ApplyDefaults(cfg)

	assert.Equal(t, int64(100*1024*1024), cfg.Tasks[0].LogMaxSize)
	assert.Equal(t, model.LogOverflowDropOld, cfg.Tasks[0].LogOnFull)
}

func TestValidate_MoreCases(t *testing.T) {
	serviceTask := func(name string) model.Task {
		return model.Task{
			Name:          name,
			Kind:          model.KindService,
			Run:           "echo hello",
			Instances:     1,
			MaxConcurrent: 1,
			OnOverlap:     model.PolicyQueue,
		}
	}

	tests := []struct {
		name    string
		cfg     *Config
		wantErr string
	}{
		{
			name: "invalid defaults.log_on_full",
			cfg: &Config{
				Defaults: Defaults{LogOnFull: "bad"},
				Tasks:    []model.Task{testTask("t1")},
			},
			wantErr: "defaults.log_on_full",
		},
		{
			name: "negative defaults.keep_runs",
			cfg: &Config{
				Defaults: Defaults{KeepRuns: intPtr(-1)},
				Tasks:    []model.Task{testTask("t1")},
			},
			wantErr: "defaults.keep_runs",
		},
		{
			name: "negative defaults.keep_for",
			cfg: &Config{
				Defaults: Defaults{KeepFor: -time.Second},
				Tasks:    []model.Task{testTask("t1")},
			},
			wantErr: "defaults.keep_for",
		},
		{
			name: "negative defaults.healthy_after",
			cfg: &Config{
				Defaults: Defaults{HealthyAfter: durPtr(-time.Second)},
				Tasks:    []model.Task{testTask("t1")},
			},
			wantErr: "defaults.healthy_after",
		},
		{
			name: "whitespace-only run script",
			cfg: &Config{
				Tasks: []model.Task{{
					Name:          "t1",
					Run:           "   ",
					MaxConcurrent: 1,
					OnOverlap:     model.PolicyQueue,
				}},
			},
			wantErr: "run command is required",
		},
		{
			name: "negative max_concurrent",
			cfg: &Config{
				Tasks: []model.Task{{
					Name:          "t1",
					Run:           "echo hi",
					MaxConcurrent: -1,
					OnOverlap:     model.PolicyQueue,
				}},
			},
			wantErr: "max_concurrent",
		},
		{
			name: "negative max_queued",
			cfg: &Config{
				Tasks: []model.Task{{
					Name:          "t1",
					Run:           "echo hi",
					MaxConcurrent: 1,
					MaxQueued:     intPtr(-1),
					OnOverlap:     model.PolicyQueue,
				}},
			},
			wantErr: "invalid max_queued for task t1: must be 0 or more",
		},
		{
			name: "negative retry_attempts",
			cfg: &Config{
				Tasks: []model.Task{{
					Name:          "t1",
					Run:           "echo hi",
					MaxConcurrent: 1,
					OnOverlap:     model.PolicyQueue,
					RetryAttempts: -1,
				}},
			},
			wantErr: "retry_attempts",
		},
		{
			name: "negative keep_runs on task",
			cfg: &Config{
				Tasks: []model.Task{{
					Name:          "t1",
					Run:           "echo hi",
					MaxConcurrent: 1,
					OnOverlap:     model.PolicyQueue,
					KeepRuns:      intPtr(-1),
				}},
			},
			wantErr: "keep_runs",
		},
		{
			name: "negative keep_for on task",
			cfg: &Config{
				Tasks: []model.Task{{
					Name:          "t1",
					Run:           "echo hi",
					MaxConcurrent: 1,
					OnOverlap:     model.PolicyQueue,
					KeepFor:       -time.Second,
				}},
			},
			wantErr: "keep_for",
		},
		{
			name: "invalid timezone on task",
			cfg: &Config{
				Tasks: []model.Task{{
					Name:          "t1",
					Run:           "echo hi",
					MaxConcurrent: 1,
					OnOverlap:     model.PolicyQueue,
					Timezone:      "Not/ATimezone",
				}},
			},
			wantErr: "timezone",
		},
		{
			name: "service instances == 0",
			cfg: &Config{
				Tasks: []model.Task{func() model.Task {
					t := serviceTask("svc1")
					t.Instances = 0
					return t
				}()},
			},
			wantErr: "instances",
		},
		{
			name: "service invalid restart_backoff",
			cfg: &Config{
				Tasks: []model.Task{func() model.Task {
					t := serviceTask("svc1")
					t.RestartBackoff = "weird"
					return t
				}()},
			},
			wantErr: "restart_backoff",
		},
		{
			name: "service negative healthy_after",
			cfg: &Config{
				Tasks: []model.Task{func() model.Task {
					t := serviceTask("svc1")
					t.HealthyAfter = durPtr(-time.Second)
					return t
				}()},
			},
			wantErr: "healthy_after",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Validate(tt.cfg)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			assert.NoError(t, err)
		})
	}
}

func TestGracefulStopWarnings(t *testing.T) {
	t.Run("returns nil when shutdown_timeout is zero", func(t *testing.T) {
		cfg := &Config{
			Daemon: Daemon{ShutdownTimeout: 0},
			Tasks:  []model.Task{testTask("t1")},
		}
		cfg.Tasks[0].GracefulStop = durPtr(30 * time.Second)
		warnings := gracefulStopWarnings(cfg)
		assert.Nil(t, warnings)
	})

	t.Run("returns nil when shutdown_timeout is negative", func(t *testing.T) {
		cfg := &Config{
			Daemon: Daemon{ShutdownTimeout: -time.Second},
			Tasks:  []model.Task{testTask("t1")},
		}
		cfg.Tasks[0].GracefulStop = durPtr(30 * time.Second)
		warnings := gracefulStopWarnings(cfg)
		assert.Nil(t, warnings)
	})

	t.Run("returns warning when task graceful_stop exceeds shutdown_timeout", func(t *testing.T) {
		cfg := &Config{
			Daemon: Daemon{ShutdownTimeout: 10 * time.Second},
			Tasks:  []model.Task{testTask("t1")},
		}
		cfg.Tasks[0].GracefulStop = durPtr(30 * time.Second)
		warnings := gracefulStopWarnings(cfg)
		require.Len(t, warnings, 1)
		assert.Contains(t, warnings[0], "t1")
		assert.Contains(t, warnings[0], "graceful_stop")
		assert.Contains(t, warnings[0], "shutdown_timeout")
	})

	t.Run("returns no warning when task graceful_stop is within shutdown_timeout", func(t *testing.T) {
		cfg := &Config{
			Daemon: Daemon{ShutdownTimeout: 30 * time.Second},
			Tasks:  []model.Task{testTask("t1")},
		}
		cfg.Tasks[0].GracefulStop = durPtr(10 * time.Second)
		warnings := gracefulStopWarnings(cfg)
		assert.Empty(t, warnings)
	})
}

func TestNonPosixShellWarnings(t *testing.T) {
	t.Run("warns when a shell cannot have fail-fast armed", func(t *testing.T) {
		cfg := &Config{Tasks: []model.Task{testTask("t1")}}
		cfg.Tasks[0].Shell = "/usr/bin/python3"

		warnings := nonPosixShellWarnings(cfg)

		require.Len(t, warnings, 1)
		assert.Contains(t, warnings[0], `task "t1"`)
		assert.Contains(t, warnings[0], "/usr/bin/python3")
		assert.Contains(t, warnings[0], "fail-fast")
	})

	t.Run("names the unit kind so services read correctly", func(t *testing.T) {
		cfg := &Config{Tasks: []model.Task{testTask("worker")}}
		cfg.Tasks[0].Kind = model.KindService
		cfg.Tasks[0].Shell = "/usr/bin/fish"

		warnings := nonPosixShellWarnings(cfg)

		require.Len(t, warnings, 1)
		assert.Contains(t, warnings[0], `service "worker"`)
	})

	t.Run("stays quiet for POSIX shells and for an unset shell", func(t *testing.T) {
		for _, shell := range []string{"", "/bin/sh", "/bin/bash", "/usr/local/bin/dash"} {
			cfg := &Config{Tasks: []model.Task{testTask("t1")}}
			cfg.Tasks[0].Shell = shell

			assert.Empty(t, nonPosixShellWarnings(cfg), "shell %q", shell)
		}
	})
}

func TestComposeExecServiceWarnings(t *testing.T) {
	execDef := func(mode string) *model.ComposeExecution {
		return &model.ComposeExecution{
			File:    "./compose.yaml",
			Service: "app",
			Mode:    mode,
			Command: "consume-queue",
		}
	}

	t.Run("warns for a service, where the orphan compounds on every restart", func(t *testing.T) {
		cfg := &Config{Tasks: []model.Task{testTask("myapp.worker")}}
		cfg.Tasks[0].Kind = model.KindService
		cfg.Tasks[0].ExecutionDef = execDef(model.ComposeModeExec)

		warnings := composeExecServiceWarnings(cfg)

		require.Len(t, warnings, 1)
		assert.Contains(t, warnings[0], `service "myapp.worker"`)
		assert.Contains(t, warnings[0], "cannot cancel an exec")
		assert.Contains(t, warnings[0], `"app"`)
	})

	t.Run("stays quiet for a task, where a timeout inside the command is enough", func(t *testing.T) {
		cfg := &Config{Tasks: []model.Task{testTask("myapp.schedule")}}
		cfg.Tasks[0].Kind = model.KindTask
		cfg.Tasks[0].ExecutionDef = execDef(model.ComposeModeExec)

		assert.Empty(t, composeExecServiceWarnings(cfg))
	})

	t.Run("stays quiet for a compose service RunWisp owns the container of", func(t *testing.T) {
		cfg := &Config{Tasks: []model.Task{testTask("myapp.web")}}
		cfg.Tasks[0].Kind = model.KindService
		cfg.Tasks[0].ExecutionDef = execDef(model.ComposeModeRun)

		assert.Empty(t, composeExecServiceWarnings(cfg))
	})

	t.Run("is reachable from Warnings", func(t *testing.T) {
		cfg := &Config{Tasks: []model.Task{testTask("myapp.worker")}}
		cfg.Tasks[0].Kind = model.KindService
		cfg.Tasks[0].ExecutionDef = execDef(model.ComposeModeExec)

		assert.NotEmpty(t, Warnings(cfg))
	})
}

func TestLoad_ParseErrors(t *testing.T) {
	tests := []struct {
		name    string
		toml    string
		wantErr string
	}{
		{
			name:    "task timeout bad",
			toml:    "[tasks.t]\nrun = \"echo hi\"\ntimeout = \"bad\"\n",
			wantErr: "timeout",
		},
		{
			name:    "task graceful_stop bad",
			toml:    "[tasks.t]\nrun = \"echo hi\"\ngraceful_stop = \"bad\"\n",
			wantErr: "graceful_stop",
		},
		{
			name:    "task jitter bad",
			toml:    "[tasks.t]\nrun = \"echo hi\"\njitter = \"bad\"\n",
			wantErr: "jitter",
		},
		{
			name:    "defaults jitter bad",
			toml:    "[defaults]\njitter = \"bad\"\n\n[tasks.t]\nrun = \"echo hi\"\n",
			wantErr: "jitter",
		},
		{
			name:    "service timeout bad",
			toml:    "[services.svc]\nrun = \"exec ./bin/svc\"\ntimeout = \"bad\"\n",
			wantErr: "timeout",
		},
		{
			name:    "service graceful_stop bad",
			toml:    "[services.svc]\nrun = \"exec ./bin/svc\"\ngraceful_stop = \"bad\"\n",
			wantErr: "graceful_stop",
		},
		{
			name:    "service restart_delay bad",
			toml:    "[services.svc]\nrun = \"exec ./bin/svc\"\nrestart_delay = \"bad\"\n",
			wantErr: "restart_delay",
		},
		{
			name:    "service healthy_after bad",
			toml:    "[services.svc]\nrun = \"exec ./bin/svc\"\nhealthy_after = \"bad\"\n",
			wantErr: "healthy_after",
		},
		{
			name:    "service log_max_size bad",
			toml:    "[services.svc]\nrun = \"exec ./bin/svc\"\nlog_max_size = \"badsize\"\n",
			wantErr: "log_max_size",
		},
		{
			name:    "defaults timeout bad",
			toml:    "[defaults]\ntimeout = \"bad\"\n\n[tasks.t]\nrun = \"echo hi\"\n",
			wantErr: "timeout",
		},
		{
			name:    "defaults log_max_size bad",
			toml:    "[defaults]\nlog_max_size = \"badsize\"\n\n[tasks.t]\nrun = \"echo hi\"\n",
			wantErr: "log_max_size",
		},
		{
			name:    "defaults healthy_after bad",
			toml:    "[defaults]\nhealthy_after = \"bad\"\n\n[tasks.t]\nrun = \"echo hi\"\n",
			wantErr: "healthy_after",
		},
		{
			name:    "daemon shutdown_timeout bad",
			toml:    "[daemon]\nshutdown_timeout = \"bad\"\n\n[tasks.t]\nrun = \"echo hi\"\n",
			wantErr: "shutdown_timeout",
		},
		{
			name:    "storage max_size bad",
			toml:    "[storage]\nmax_size = \"badsize\"\n\n[tasks.t]\nrun = \"echo hi\"\n",
			wantErr: "max_size",
		},
		{
			name:    "storage min_free_space bad",
			toml:    "[storage]\nmin_free_space = \"badsize\"\n\n[tasks.t]\nrun = \"echo hi\"\n",
			wantErr: "min_free_space",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// These are pure decode-layer failures (bad scalar formats caught
			// while converting wire types), so exercise decode directly rather
			// than writing a temp file and running the whole Load pipeline.
			_, err := decode([]byte(tt.toml), "/")
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestNewSchemaFields(t *testing.T) {
	t.Run("graceful_stop, max_concurrent, max_queued parse on tasks", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
graceful_stop  = "8s"
max_concurrent = 4
max_queued     = 50
run            = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		task := cfg.Tasks[0]
		assert.Equal(t, 8*time.Second, task.GracefulStopValue())
		assert.Equal(t, 4, task.MaxConcurrent)
		assert.Equal(t, 50, task.MaxQueuedValue())
	})

	// max_queued = 0 is a real value (no waiting line), not "unset": it must
	// not be silently rewritten to the default the way an omitted key is.
	t.Run("max_queued = 0 keeps no queue, omitted takes the default", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.none]
max_queued = 0
run        = "echo hi"

[tasks.unset]
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		byName := map[string]*model.Task{}
		for i := range cfg.Tasks {
			byName[cfg.Tasks[i].Name] = &cfg.Tasks[i]
		}
		assert.Equal(t, 0, byName["none"].MaxQueuedValue())
		assert.Equal(t, model.DefaultMaxQueued, byName["unset"].MaxQueuedValue())
	})

	t.Run("healthy_after parses on services and inherits from defaults", func(t *testing.T) {
		path := writeTOML(t, `
[defaults]
healthy_after = "2m"

[services.svc-with-default]
run = "exec ./bin/svc"

[services.svc-with-override]
healthy_after = "30s"
run = "exec ./bin/svc"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		require.Len(t, cfg.Tasks, 2)
		// Tasks are sorted alphabetically.
		require.NotNil(t, cfg.Tasks[0].HealthyAfter)
		assert.Equal(t, 2*time.Minute, *cfg.Tasks[0].HealthyAfter)
		require.NotNil(t, cfg.Tasks[1].HealthyAfter)
		assert.Equal(t, 30*time.Second, *cfg.Tasks[1].HealthyAfter)
	})

	t.Run("daemon shutdown_timeout parses", func(t *testing.T) {
		path := writeTOML(t, `
[daemon]
shutdown_timeout = "20s"

[tasks.t]
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, 20*time.Second, cfg.Daemon.ShutdownTimeout)
	})

	t.Run("daemon name is trimmed", func(t *testing.T) {
		path := writeTOML(t, `
[daemon]
name = "  storage-nas "

[tasks.t]
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, "storage-nas", cfg.Daemon.Name)
	})

	t.Run("daemon external_url parses and strips trailing slash", func(t *testing.T) {
		path := writeTOML(t, `
[daemon]
external_url = "https://runwisp.example.com/"

[tasks.t]
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, "https://runwisp.example.com", cfg.Daemon.ExternalURL)
	})

	t.Run("daemon external_url rejects non-http schemes", func(t *testing.T) {
		path := writeTOML(t, `
[daemon]
external_url = "ftp://nope"

[tasks.t]
run = "echo hi"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "daemon.external_url")
	})

	t.Run("daemon external_url omitted is empty", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, "", cfg.Daemon.ExternalURL)
	})

	t.Run("daemon heartbeat_url is kept as written", func(t *testing.T) {
		path := writeTOML(t, `
[daemon]
heartbeat_url = " https://hc-ping.com/abc-123/?rid=1 "

[tasks.t]
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, "https://hc-ping.com/abc-123/?rid=1", cfg.Daemon.HeartbeatURL)
	})

	t.Run("daemon heartbeat_url rejects non-http schemes without echoing the URL", func(t *testing.T) {
		path := writeTOML(t, `
[daemon]
heartbeat_url = "ftp://hc-ping.com/secret-token"

[tasks.t]
run = "echo hi"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "daemon.heartbeat_url")
		assert.NotContains(t, err.Error(), "secret-token")
	})

	t.Run("daemon check_updates defaults to true", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.True(t, cfg.Daemon.CheckUpdates)
	})

	t.Run("daemon check_updates false is honored", func(t *testing.T) {
		path := writeTOML(t, `
[daemon]
check_updates = false

[tasks.t]
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.False(t, cfg.Daemon.CheckUpdates)
	})

	t.Run("daemon metrics_enabled defaults to false", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.False(t, cfg.Daemon.MetricsEnabled)
		assert.Equal(t, "", cfg.Daemon.MetricsListen)
	})

	t.Run("daemon metrics_enabled true with shared listener", func(t *testing.T) {
		path := writeTOML(t, `
[daemon]
metrics_enabled = true

[tasks.t]
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.True(t, cfg.Daemon.MetricsEnabled)
		assert.Equal(t, "", cfg.Daemon.MetricsListen)
	})

	t.Run("daemon metrics_listen implies metrics_enabled", func(t *testing.T) {
		path := writeTOML(t, `
[daemon]
metrics_listen = "127.0.0.1:9478"

[tasks.t]
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.True(t, cfg.Daemon.MetricsEnabled)
		assert.Equal(t, "127.0.0.1:9478", cfg.Daemon.MetricsListen)
	})

	t.Run("daemon metrics_listen parses host:port", func(t *testing.T) {
		path := writeTOML(t, `
[daemon]
metrics_enabled = true
metrics_listen = "127.0.0.1:9478"

[tasks.t]
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.True(t, cfg.Daemon.MetricsEnabled)
		assert.Equal(t, "127.0.0.1:9478", cfg.Daemon.MetricsListen)
	})

	t.Run("daemon metrics_enabled false rejects metrics_listen", func(t *testing.T) {
		path := writeTOML(t, `
[daemon]
metrics_enabled = false
metrics_listen = "127.0.0.1:9478"

[tasks.t]
run = "echo hi"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "metrics_enabled = false cannot be combined with metrics_listen")
	})

	t.Run("daemon metrics_listen rejects non-numeric port", func(t *testing.T) {
		path := writeTOML(t, `
[daemon]
metrics_enabled = true
metrics_listen = "127.0.0.1:abc"

[tasks.t]
run = "echo hi"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "daemon.metrics_listen")
	})

	t.Run("daemon metrics_listen rejects malformed address", func(t *testing.T) {
		path := writeTOML(t, `
[daemon]
metrics_enabled = true
metrics_listen = "no-colon-here"

[tasks.t]
run = "echo hi"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "daemon.metrics_listen")
	})

	t.Run("type mismatch on max_concurrent triggers DecodeError path", func(t *testing.T) {
		// Passing a string where an integer is expected triggers a toml.DecodeError.
		path := writeTOML(t, `
[tasks.t]
run = "echo hi"
max_concurrent = "not-a-number"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to parse config file")
	})
}

// intPtr returns a pointer to n — for building *int config fields (e.g. keep_runs)
// in struct literals.
func intPtr(n int) *int { return &n }

// durPtr returns a pointer to d — for building *time.Duration config fields
// (e.g. restart_delay, healthy_after) in struct literals.
func durPtr(d time.Duration) *time.Duration { return &d }

func TestWarnAfterRules(t *testing.T) {
	t.Run("parses on a task and keeps timeout independent", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
warn_after = "45m"
timeout = "2h"
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, 45*time.Minute, cfg.Tasks[0].WarnAfterValue())
		assert.Equal(t, 2*time.Hour, cfg.Tasks[0].TimeoutValue())
	})

	t.Run("omitted inherits from defaults, explicit zero opts out", func(t *testing.T) {
		path := writeTOML(t, `
[defaults]
warn_after = "10m"

[tasks.inheritor]
run = "echo hi"

[tasks.quiet]
warn_after = "0s"
run = "echo hi"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		byName := map[string]time.Duration{}
		for _, task := range cfg.Tasks {
			byName[task.Name] = task.WarnAfterValue()
		}
		assert.Equal(t, 10*time.Minute, byName["inheritor"])
		assert.Equal(t, time.Duration(0), byName["quiet"])
	})

	t.Run("services neither inherit nor accept it", func(t *testing.T) {
		path := writeTOML(t, `
[defaults]
warn_after = "10m"

[services.svc]
run = "exec ./bin/svc"
`)
		cfg, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, time.Duration(0), cfg.Tasks[0].WarnAfterValue())

		path = writeTOML(t, `
[services.svc]
run = "exec ./bin/svc"
warn_after = "10m"
`)
		_, err = Load(path)
		require.Error(t, err, "warn_after is not a [services.*] key")
	})

	t.Run("negative is rejected", func(t *testing.T) {
		path := writeTOML(t, `
[tasks.t]
warn_after = "-5m"
run = "echo hi"
`)
		_, err := Load(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "warn_after")
	})
}

// TestLoad_OutputRedirect pins the derived outputRedirect: a run with an empty
// log can then say its output went to a file rather than "no output".
func TestLoad_OutputRedirect(t *testing.T) {
	cfg, err := loadTOML(t, `
[tasks.backup]
cron = "0 3 * * *"
run = "tar czf /srv/b.tgz /srv/data >> /var/log/backup.log 2>&1"

[tasks.plain]
cron = "0 3 * * *"
run = "echo hi 2>&1"
`)
	require.NoError(t, err)
	got := map[string]string{}
	for _, task := range cfg.Tasks {
		got[task.Name] = task.OutputRedirect
	}
	assert.Equal(t, map[string]string{"backup": "/var/log/backup.log", "plain": ""}, got)
}
