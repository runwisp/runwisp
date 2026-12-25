// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package model

import (
	"reflect"
	"time"
)

// spawnConfig is every Task field a running process keeps using after its start,
// so a change takes effect only on a new process.
//
// A Task field absent here is read live by the daemon and never restarts anything.
// TestSpawnConfigClassifiesEveryTaskField fails on an unclassified field.
type spawnConfig struct {
	Run          string
	ExecutionDef ExecutionDef
	Shell        string
	WorkingDir   string
	Umask        string
	MaxMemory    *int64
	MaxCPUs      *float64
	RunUser      string
	EnvBase      EnvBase
	Env          map[string]string
	Secrets      map[string]string
	Parameters   []TaskParam
	Agent        *AgentSpec

	Timeout      *time.Duration
	GracefulStop *time.Duration
	StopSignal   string
	LogMaxSize   int64
	LogOnFull    string
	Failures     FailureMatcher
	HealthCheck  *Task
}

func (t *Task) spawnConfig() spawnConfig {
	return spawnConfig{
		Run: t.Run, ExecutionDef: t.ExecutionDef, Shell: t.Shell, WorkingDir: t.WorkingDir,
		Umask: t.Umask, MaxMemory: t.MaxMemory, MaxCPUs: t.MaxCPUs, RunUser: t.RunUser, EnvBase: t.EnvBase, Env: nilIfEmpty(t.Env), Secrets: nilIfEmpty(t.Secrets),
		Parameters: t.Parameters, Agent: t.Agent, Timeout: t.Timeout, GracefulStop: t.GracefulStop,
		StopSignal: t.StopSignal, LogMaxSize: t.LogMaxSize, LogOnFull: t.LogOnFull,
		Failures: t.Failures, HealthCheck: t.HealthCheck,
	}
}

// nilIfEmpty lets an absent map and an empty one compare equal.
func nilIfEmpty(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	return m
}

// SpawnDiffers reports whether a running process of t must be restarted to pick
// up other. Everything else applies without a restart.
func (t *Task) SpawnDiffers(other *Task) bool {
	return !reflect.DeepEqual(t.spawnConfig(), other.spawnConfig())
}
