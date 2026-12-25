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

	// No live process reads Instances, but a reload applies a new count by
	// recycling the service, which fills or drops the slots.
	Instances int
}

func (t *Task) spawnConfig() spawnConfig {
	return spawnConfig{
		Run: t.Run, ExecutionDef: t.ExecutionDef, Shell: t.Shell, WorkingDir: t.WorkingDir,
		Umask: t.Umask, MaxMemory: t.MaxMemory, MaxCPUs: t.MaxCPUs, RunUser: t.RunUser, EnvBase: t.EnvBase, Env: t.Env, Secrets: t.Secrets,
		Parameters: t.Parameters, Agent: t.Agent, Timeout: t.Timeout, GracefulStop: t.GracefulStop,
		StopSignal: t.StopSignal, LogMaxSize: t.LogMaxSize, LogOnFull: t.LogOnFull,
		Failures: t.Failures, HealthCheck: t.HealthCheck, Instances: t.Instances,
	}
}

// SpawnDiffers reports whether a running process of t must be restarted to pick
// up other. Everything else applies without a restart.
func (t *Task) SpawnDiffers(other *Task) bool {
	return !reflect.DeepEqual(t.spawnConfig(), other.spawnConfig())
}
