// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentTask(t *testing.T) {
	t.Setenv("REPO", "acme/app")
	cfg, err := loadTOML(t, `
[tasks.backup]
run = "rustic backup"
agent = "claude"
agent_when = "failure"

[tasks.review]
params = [{ env = "PR", required = true }]
run = "gh pr diff $PR"
agent = "codex"
prompt = "Review ${PR} of ${REPO}"
agent_permissions = "bypass"
agent_model = "m"
agent_effort = "high"

[tasks.report]
agent = "claude"
prompt = "Write the report"
`)
	require.NoError(t, err)
	backup, report, review := cfg.Tasks[0], cfg.Tasks[1], cfg.Tasks[2]
	assert.Equal(t, &model.AgentSpec{
		Kind: model.AgentClaude, Prompt: model.DefaultAgentFailurePrompt,
		When: model.AgentOnFailure, Permissions: model.AgentAuto,
	}, backup.Agent)
	assert.Equal(t, &model.AgentSpec{
		Kind: model.AgentCodex, Prompt: "Review ${PR} of acme/app",
		When: model.AgentOnSuccess, Permissions: model.AgentBypass, Model: "m", Effort: "high",
	}, review.Agent)
	assert.Equal(t, "Review 7 of acme/app", review.Agent.PromptFor(review.Parameters, map[string]string{"PR": "7"}))
	assert.True(t, review.HasCommand())
	assert.Empty(t, report.Agent.When)
	assert.False(t, report.HasCommand())
}

func TestAgentPromptFromFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "runwisp.toml")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "review.md"), []byte("Review ${PR}.\n"), 0o600))
	require.NoError(t, os.WriteFile(path, []byte(`
[tasks.review]
params = [{ env = "PR" }]
agent = "claude"
prompt = "${file:review.md}"
`), 0o600))
	cfg, err := Load(path)
	require.NoError(t, err)
	task := cfg.Tasks[0]
	assert.Equal(t, "Review 7.", task.Agent.PromptFor(task.Parameters, map[string]string{"PR": "7"}))
}

func TestAgentRejects(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"prompt without agent":   {`run = "x"` + "\n" + `prompt = "hi"`, `sets prompt without agent`},
		"no prompt":              {`run = "x"` + "\n" + `agent = "claude"`, `sets agent without prompt`},
		"no prompt on always":    {`run = "x"` + "\n" + `agent = "claude"` + "\n" + `agent_when = "always"`, `sets agent without prompt`},
		"agent_when, no command": {`agent = "claude"` + "\n" + `agent_when = "failure"`, `sets agent_when without run`},
		"unknown agent":          {`agent = "gemini"` + "\n" + `prompt = "hi"`, `"gemini"`},
		"unknown permissions":    {`agent = "claude"` + "\n" + `prompt = "hi"` + "\n" + `agent_permissions = "yolo"`, `"yolo"`},
		"unknown name in prompt": {`agent = "claude"` + "\n" + `prompt = "Review ${NOPE_PR}"`, `${NOPE_PR} is neither an env parameter`},
		"sdk":                    {`sdk = true` + "\n" + `agent = "claude"` + "\n" + `prompt = "hi"`, `sdk`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadTOML(t, "[tasks.t]\n"+tc.body+"\n")
			require.ErrorContains(t, err, tc.want)
		})
	}
	_, err := loadTOML(t, "[services.s]\nrun = \"x\"\nagent = \"claude\"\n")
	require.Error(t, err, "a service has no outcome for an agent to follow")
}

func TestAgentAskWarnings(t *testing.T) {
	ask := `
[tasks.t]
agent = "claude"
prompt = "hi"
agent_permissions = "ask"
`
	slack := `
[notifiers.ops]
type = "slack"
webhook_url = "https://hooks.slack.com/services/x"
`
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"bell only":          {ask, 1},
		"notify":             {ask + `notify = ["ops"]` + slack, 0},
		"route":              {ask + slack + "[[route]]\nmatch = { kinds = [\"needs_input\"] }\nnotifiers = [\"ops\"]\n", 0},
		"route for failures": {ask + slack + "[[route]]\nmatch = { failure = true }\nnotifiers = [\"ops\"]\n", 1},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := loadTOML(t, tc.body)
			require.NoError(t, err)
			assert.Len(t, agentAskWarnings(cfg), tc.want)
		})
	}
}

func TestAgentBypassRootWarnings(t *testing.T) {
	cfg, err := loadTOML(t, "[tasks.t]\nagent = \"claude\"\nprompt = \"hi\"\nagent_permissions = \"bypass\"\n")
	require.NoError(t, err)
	assert.Len(t, agentBypassRootWarnings(cfg, 0), 1)
	assert.Empty(t, agentBypassRootWarnings(cfg, 1000))

	for user, want := range map[string]int{"root": 1, "0:0": 1, "nobody": 0} {
		cfg.Tasks[0].RunUser = user
		assert.Len(t, agentBypassRootWarnings(cfg, 0), want, user)
	}
}
