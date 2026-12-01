// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"testing"

	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A task is on_failure when it retries and never otherwise: the station owns
// its retries. A service keeps its own restart policy.
func TestBuildTaskDefinition_RestartPolicy(t *testing.T) {
	def := func(task *model.Task) protocol.TaskDefinition {
		task.Run = "echo"
		d, ok := buildTaskDefinition(task, "UTC")
		require.True(t, ok)
		return d
	}
	assert.Equal(t, protocol.RestartPolicyNever, def(&model.Task{Name: "t"}).RestartPolicy)
	retrying := def(&model.Task{Name: "t", RetryAttempts: 2})
	assert.Equal(t, protocol.RestartPolicyOnFailure, retrying.RestartPolicy)
	assert.Equal(t, 2, retrying.MaxRetries)
	assert.Equal(t, protocol.RestartPolicyAlways, def(&model.Task{Name: "s", Kind: model.KindService, Restart: model.RestartAlways}).RestartPolicy)
}

// An SDK unit runs in an app on this host, not a spec the station knows, so it
// is left out of tasks:sync, and out of the catalog hash with it.
func TestBuildTaskDefinitions_SkipsSDK(t *testing.T) {
	tasks := map[string]*model.Task{
		"app":   {Name: "app", ExecutionDef: &model.SDKExecution{}},
		"shell": {Name: "shell", Run: "echo"},
	}
	defs := buildTaskDefinitions(tasks, "UTC")
	require.Len(t, defs, 1)
	assert.Equal(t, "shell", defs[0].Name)

	withoutSDK := map[string]*model.Task{"shell": tasks["shell"]}
	catalog := protocol.TasksSync{Tasks: defs}
	assert.Equal(t, tasksHash(protocol.TasksSync{Tasks: buildTaskDefinitions(withoutSDK, "UTC")}), tasksHash(catalog))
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
