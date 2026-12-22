// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"slices"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/kinds"
)

var (
	validAgents     = []string{string(model.AgentClaude), string(model.AgentCodex)}
	validAgentWhens = []string{string(model.AgentOnSuccess), string(model.AgentOnFailure), string(model.AgentAlways)}
	validAgentPerms = []string{string(model.AgentAuto), string(model.AgentBypass), string(model.AgentAsk), string(model.AgentDeny)}
)

// applyAgent maps agent, prompt and the agent_* keys onto the task. A task with
// an agent and no command gets an execution of its own, since it has nothing
// else to run.
func (w *taskWire) applyAgent(task *model.Task) error {
	if w.Agent == "" {
		return w.rejectAgentKeys(task.Name)
	}
	if w.SDK {
		return fmt.Errorf("task %q sets both sdk and agent; an agent follows a command RunWisp starts", task.Name)
	}
	scope := fmt.Sprintf("agent for task %q", task.Name)
	if err := requireOneOf(scope, w.Agent, validAgents, false); err != nil {
		return err
	}
	if err := requireOneOf("agent_when for task "+task.Name, w.AgentWhen, validAgentWhens, true); err != nil {
		return err
	}
	if err := requireOneOf("agent_permissions for task "+task.Name, w.AgentPermissions, validAgentPerms, true); err != nil {
		return err
	}

	spec := &model.AgentSpec{
		Kind:        model.AgentKind(w.Agent),
		Prompt:      strings.TrimSpace(w.Prompt),
		When:        model.AgentWhen(w.AgentWhen),
		Permissions: model.AgentPermissions(w.AgentPermissions),
		Model:       w.AgentModel,
		Effort:      w.AgentEffort,
	}
	if spec.Permissions == "" {
		spec.Permissions = model.AgentAuto
	}
	switch {
	case task.HasCommand() && spec.When == "":
		spec.When = model.AgentOnSuccess
	case !task.HasCommand() && spec.When != "":
		return fmt.Errorf("task %q sets agent_when without run; with no command, the agent always runs", task.Name)
	}
	if spec.Prompt == "" {
		if spec.When != model.AgentOnFailure {
			return fmt.Errorf("task %q sets agent without prompt; only agent_when = %q has a built-in one", task.Name, model.AgentOnFailure)
		}
		spec.Prompt = model.DefaultAgentFailurePrompt
	}
	task.Agent = spec
	if !task.HasCommand() {
		task.ExecutionDef = &model.AgentExecution{}
	}
	return nil
}

// rejectAgentKeys refuses the keys that mean nothing without agent.
func (w *taskWire) rejectAgentKeys(task string) error {
	for _, k := range []struct{ key, value string }{
		{"prompt", w.Prompt},
		{"agent_when", w.AgentWhen},
		{"agent_permissions", w.AgentPermissions},
		{"agent_model", w.AgentModel},
		{"agent_effort", w.AgentEffort},
	} {
		if k.value != "" {
			return fmt.Errorf("task %q sets %s without agent; set agent to %s", task, k.key, strings.Join(validAgents, " or "))
		}
	}
	return nil
}

// envParams is the set of environment variables the task's params declare.
func (w *taskWire) envParams() map[string]bool {
	names := map[string]bool{}
	for _, p := range w.Params {
		if p.Env != "" {
			names[p.Env] = true
		}
	}
	return names
}

// agentBypassRootWarnings reports tasks whose agent would run as root with
// agent_permissions = "bypass": Claude Code refuses to start that way.
func agentBypassRootWarnings(cfg *Config, euid int) []string {
	if euid != 0 {
		return nil
	}
	var warnings []string
	for _, task := range cfg.units() {
		a := task.Agent
		user, _, _ := model.ParseRunUserSpec(task.RunUser)
		if a == nil || a.Kind != model.AgentClaude || a.Permissions != model.AgentBypass || (user != "" && user != "root" && user != "0") {
			continue
		}
		warnings = append(warnings, fmt.Sprintf(
			"task %q runs claude as root with agent_permissions = \"bypass\", which claude refuses; set `user` to run it as another account",
			task.Name))
	}
	return warnings
}

// agentAskWarnings reports tasks whose agent may stop for a person's approval
// while nothing outside the dashboard would tell that person.
func agentAskWarnings(cfg *Config) []string {
	var warnings []string
	for _, task := range cfg.units() {
		if task.Agent == nil || task.Agent.Permissions != model.AgentAsk {
			continue
		}
		heard := slices.ContainsFunc(cfg.Notify.Routes, func(r NotificationRoute) bool {
			return !r.MatchFailure && r.matchesTask(task.Name) &&
				(len(r.Kinds) == 0 || slices.Contains(r.Kinds, kinds.NeedsInputKind)) &&
				slices.ContainsFunc(r.NotifierID, func(id string) bool { return id != inappNotifierID })
		})
		if !heard {
			warnings = append(warnings, fmt.Sprintf(
				"task %q sets agent_permissions = \"ask\" without notify, so only an open dashboard shows that the agent waits for approval, and it stops after 5 minutes; set notify to a channel you see",
				task.Name))
		}
	}
	return warnings
}
