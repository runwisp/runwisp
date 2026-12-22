// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func syncedDef(t *testing.T, task *model.Task) protocol.TaskDefinition {
	t.Helper()
	task.Run = "echo"
	d, ok := buildTaskDefinition(task, "UTC")
	require.True(t, ok)
	return d
}

// A task's retries are maxRetries alone, so it has no restart policy; a
// service keeps its own.
func TestBuildTaskDefinition_RestartPolicy(t *testing.T) {
	retrying := syncedDef(t, &model.Task{Name: "t", RetryAttempts: 2, ManualTrigger: true})
	assert.Empty(t, retrying.RestartPolicy)
	assert.Equal(t, 2, retrying.MaxRetries)
	assert.Equal(t, protocol.RestartPolicyAlways, syncedDef(t, &model.Task{Name: "s", Kind: model.KindService, Restart: model.RestartAlways}).RestartPolicy)
}

// manualTrigger is sent only as false, for a task the station may not start.
func TestBuildTaskDefinition_ManualTrigger(t *testing.T) {
	assert.Nil(t, syncedDef(t, &model.Task{Name: "t", ManualTrigger: true}).ManualTrigger)
	assert.Equal(t, new(false), syncedDef(t, &model.Task{Name: "t"}).ManualTrigger)
	assert.Equal(t, new(false), syncedDef(t, &model.Task{Name: "s", Kind: model.KindService}).ManualTrigger)
}

// A unit that runs in an app on this host, or is only an agent, has no spec the
// station knows, so it is left out of tasks:sync, and out of the catalog hash with it.
func TestBuildTaskDefinitions_SkipsUnknownSpecs(t *testing.T) {
	tasks := map[string]*model.Task{
		"app":   {Name: "app", ExecutionDef: &model.SDKExecution{}},
		"agent": {Name: "agent", ExecutionDef: &model.AgentExecution{}},
		"shell": {Name: "shell", Run: "echo"},
	}
	defs := buildTaskDefinitions(tasks, "UTC")
	require.Len(t, defs, 1)
	assert.Equal(t, "shell", defs[0].Name)

	known := map[string]*model.Task{"shell": tasks["shell"]}
	catalog := protocol.TasksSync{Tasks: defs}
	assert.Equal(t, tasksHash(protocol.TasksSync{Tasks: buildTaskDefinitions(known, "UTC")}), tasksHash(catalog))
}

// A task's own failures are sent as options.failures in TOML grammar; an
// unset list is not sent, so the station keeps its default.
func TestBuildTaskDefinition_SendsOwnFailures(t *testing.T) {
	spec, err := model.ParseFailures([]string{"+stopped", "+output:boom"})
	require.NoError(t, err)
	task := &model.Task{Name: "t", Run: "echo", FailureTokens: spec.Strings()}
	def, ok := buildTaskDefinition(task, "UTC")
	require.True(t, ok)
	require.NotNil(t, def.Options)
	assert.Equal(t, []string{"+stopped", "+output:boom"}, def.Options.Failures)

	def, ok = buildTaskDefinition(&model.Task{Name: "t", Run: "echo"}, "UTC")
	require.True(t, ok)
	assert.Nil(t, def.Options)
}

// A task past a TaskDefinition bound is one a station leaves out.
func TestPastBound(t *testing.T) {
	assert.False(t, pastBound(protocol.TaskDefinition{Description: strings.Repeat("d", maxTaskDescriptionBytes)}))
	assert.True(t, pastBound(protocol.TaskDefinition{Description: strings.Repeat("d", maxTaskDescriptionBytes+1)}))
	assert.True(t, pastBound(protocol.TaskDefinition{Options: &protocol.RunOptions{Env: map[string]string{"K": strings.Repeat("v", maxTaskEnvBytes)}}}))
	assert.True(t, pastBound(protocol.TaskDefinition{Schedules: make([]protocol.TaskSchedule, maxTaskSchedules+1)}))
}

// tasks:sync names a task's secrets, sorted, and never sends their values; a
// task without secrets leaves the field out, so its catalog hash is unchanged.
func TestBuildTaskDefinition_SecretNames(t *testing.T) {
	def := syncedDef(t, &model.Task{Name: "t", ManualTrigger: true, Secrets: map[string]string{"B": "bval", "A": "aval"}})
	assert.Equal(t, []string{"A", "B"}, def.SecretNames)
	raw, err := json.Marshal(def)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "aval")
	assert.NotContains(t, string(raw), "bval")

	plain := syncedDef(t, &model.Task{Name: "t", ManualTrigger: true})
	raw, err = json.Marshal(plain)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "secretNames")
}
