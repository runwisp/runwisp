// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package model

import (
	"slices"
	"strings"
	"time"
)

// AgentKind names the AI agent CLI a task runs.
type AgentKind string

const (
	AgentClaude AgentKind = "claude"
	AgentCodex  AgentKind = "codex"
)

// AgentWhen says which outcome of the task's command starts the agent.
type AgentWhen string

const (
	AgentOnSuccess AgentWhen = "success"
	AgentOnFailure AgentWhen = "failure"
	AgentAlways    AgentWhen = "always"
)

// AgentPermissions says what an agent may do without a person approving it.
type AgentPermissions string

const (
	// AgentAuto lets the vendor's own reviewer approve or refuse each action.
	AgentAuto AgentPermissions = "auto"
	// AgentAsk has a person approve or refuse each action that needs it.
	AgentAsk AgentPermissions = "ask"
	// AgentBypass allows everything, with no sandbox.
	AgentBypass AgentPermissions = "bypass"
	// AgentDeny refuses every action that would need approval.
	AgentDeny AgentPermissions = "deny"
)

// DefaultAgentFailurePrompt is the prompt of an agent_when = "failure" task
// that sets none.
const DefaultAgentFailurePrompt = "This command failed. Find out why and say how to fix it. Don't change anything."

// AgentSpec is a task's AI agent, from its agent, prompt and agent_* keys.
type AgentSpec struct {
	Kind        AgentKind        `json:"kind" enum:"claude,codex" doc:"The agent CLI that runs"`
	Prompt      string           `json:"prompt" doc:"What the agent is asked; ${NAME} stands for the task's env parameter of that name"`
	When        AgentWhen        `json:"when,omitempty" enum:"success,failure,always" doc:"Which outcome of the task's command starts the agent. Absent when the task has no command."`
	Permissions AgentPermissions `json:"permissions" enum:"auto,bypass,ask,deny" doc:"What the agent may do without approval"`
	Model       string           `json:"model,omitempty" doc:"Model passed to the CLI; absent uses the CLI's own default"`
	Effort      string           `json:"effort,omitempty" doc:"Reasoning effort passed to the CLI; absent uses the CLI's own default"`
}

// PromptFor is the prompt with each ${NAME} that names one of the task's env
// parameters replaced by the run's value, or by nothing when it has none.
// Every other ${...} was already resolved when the config loaded.
func (s *AgentSpec) PromptFor(params []TaskParam, values map[string]string) string {
	env := ParamEnvLayer(params, values)
	var pairs []string
	for _, p := range params {
		if p.Kind == ParamEnv {
			pairs = append(pairs, "${"+p.Key+"}", env[p.Key])
		}
	}
	return strings.NewReplacer(pairs...).Replace(s.Prompt)
}

// PromptText is the first of the supplied parameters that puts free text into
// the agent's prompt, or "". A number or a choice from a fixed list is not.
func (t *Task) PromptText(supplied map[string]*string) string {
	if t == nil || t.Agent == nil {
		return ""
	}
	for _, p := range t.Parameters {
		fixed := p.Type == "number" || (len(p.Choices) > 0 && !p.AllowCustom)
		if v := supplied[p.Key]; p.Kind == ParamEnv && v != nil && !fixed && strings.Contains(t.Agent.Prompt, "${"+p.Key+"}") {
			return p.Key
		}
	}
	return ""
}

// AgentExecution is the execution of a task that has a prompt and no command:
// the executor goes straight to the agent. It is absent from
// executionFactories, so the station peer can't dispatch one.
type AgentExecution struct{}

func (e *AgentExecution) ExecType() string { return "agent" }

// HasCommand reports whether the task runs a command, as opposed to only an
// agent.
func (t *Task) HasCommand() bool {
	def := t.ResolvedExecutionDef()
	if def == nil {
		return false
	}
	_, agentOnly := def.(*AgentExecution)
	return !agentOnly
}

// ChatBlockKind is what one block of an agent chat shows.
type ChatBlockKind string

const (
	// ChatCommand is the task's command, which ran before the agent.
	ChatCommand ChatBlockKind = "command"
	// ChatPrompt is what the agent was asked: the task's prompt, or a reply.
	ChatPrompt ChatBlockKind = "prompt"
	// ChatText is something the agent said, in Markdown.
	ChatText ChatBlockKind = "text"
	// ChatThinking is the agent's visible reasoning.
	ChatThinking ChatBlockKind = "thinking"
	// ChatTool is one tool call and its result.
	ChatTool ChatBlockKind = "tool"
	// ChatError is why the agent's turn failed.
	ChatError ChatBlockKind = "error"
)

// ChatBlockStatus is how far a block got.
type ChatBlockStatus string

const (
	ChatRunning ChatBlockStatus = "running"
	// ChatWaiting: a tool call a person has to allow or refuse. In a run that has
	// ended, nobody did in time; it can still be answered.
	ChatWaiting ChatBlockStatus = "waiting"
	ChatDone    ChatBlockStatus = "done"
	ChatFailed  ChatBlockStatus = "failed"
)

// ChatErrorCode classifies a ChatError the UI can help with.
type ChatErrorCode string

const (
	// ChatSignedOut: the CLI has no working login.
	ChatSignedOut ChatErrorCode = "signed_out"
	// ChatUsageLimit: the account's usage limit is reached.
	ChatUsageLimit ChatErrorCode = "usage_limit"
	// ChatNotInstalled: the CLI isn't on this machine.
	ChatNotInstalled ChatErrorCode = "not_installed"
	// ChatExpired: the CLI no longer has the session, so it can't be resumed.
	ChatExpired ChatErrorCode = "expired"
)

// ChatAnswer is a person's answer to a waiting tool call.
type ChatAnswer string

const (
	ChatAllow ChatAnswer = "allow"
	// ChatAllowInChat allows the exact same call for the rest of the chat too.
	ChatAllowInChat ChatAnswer = "allow_in_chat"
	ChatDeny        ChatAnswer = "deny"
)

// ChatBlock is one entry of a run's agent chat. A block is sent whole and
// replaced by ID: while it is running, each update carries its full content.
type ChatBlock struct {
	ID        string          `json:"id" doc:"Unique within the run; a later block with the same ID replaces this one"`
	Kind      ChatBlockKind   `json:"kind" enum:"command,prompt,text,thinking,tool,error"`
	Status    ChatBlockStatus `json:"status" enum:"running,waiting,done,failed" doc:"waiting is a tool call that needs an answer from a person"`
	Text      string          `json:"text,omitempty" doc:"Markdown for text blocks, plain text for the other kinds"`
	Tool      string          `json:"tool,omitempty" doc:"On a tool block: the tool's name"`
	Input     string          `json:"input,omitempty" doc:"On a tool or command block: the command, file or arguments, as one readable string. On a prompt block: everything the agent was sent, when that is more than text."`
	Output    string          `json:"output,omitempty" doc:"On a tool block: what the tool returned, cut to 16 KB. While it waits for an answer: all of what an edit would change."`
	ExitCode  *int            `json:"exitCode,omitempty" doc:"On a command block, and on a tool block that ran one: its exit code"`
	Code      ChatErrorCode   `json:"code,omitempty" enum:"signed_out,usage_limit,not_installed,expired" doc:"On an error block: the cause, when it is a known one"`
	Call      string          `json:"call,omitempty" doc:"On a tool block that asked for approval, and on the prompt block of a late answer to one: identifies the exact call"`
	Answer    ChatAnswer      `json:"answer,omitempty" enum:"allow,allow_in_chat,deny" doc:"The answer given to that call"`
	StartedAt time.Time       `json:"startedAt"`
	EndedAt   *time.Time      `json:"endedAt,omitempty"`
}

// PutChatBlock replaces the block with b's ID, or appends b when there is none.
func PutChatBlock(blocks []ChatBlock, b ChatBlock) []ChatBlock {
	// The block being updated is nearly always among the last ones.
	for i := len(blocks) - 1; i >= 0; i-- {
		if blocks[i].ID == b.ID {
			blocks[i] = b
			return blocks
		}
	}
	return append(blocks, b)
}

// ChatReply continues an agent chat: an operator's message, or a late answer to
// the call the chat stopped at.
type ChatReply struct {
	Message string
	// Answer and Call are set on a late answer.
	Answer ChatAnswer
	Call   string
	// Granted are the calls allowed for the whole chat, as ChatBlock.Call.
	Granted []string
	// Finishes: the reply is the answer that lets an unfinished run of the task do
	// its work after all, so the new run counts as one of the task's own.
	Finishes bool
}

// GrantedCalls are the calls a chat's blocks say were allowed for all of it.
func GrantedCalls(blocks []ChatBlock) []string {
	var calls []string
	for _, b := range blocks {
		if b.Answer == ChatAllowInChat {
			calls = append(calls, b.Call)
		}
	}
	return calls
}

// agentRunnable lists how a command may have ended for an agent to follow it.
// A run that was stopped, timed out or killed ends there.
var agentRunnable = []EndReason{ReasonSuccess, ReasonFailed, ReasonContainerDown}

// AgentFollows reports whether the task's agent starts after its command ended
// this way.
func (t *Task) AgentFollows(reason EndReason, exitCode int, outputMatched bool) bool {
	if t.Agent == nil || !slices.Contains(agentRunnable, reason) {
		return false
	}
	switch t.Agent.When {
	case AgentOnFailure:
		return t.IsFailureReason(reason, exitCode, outputMatched)
	case AgentAlways:
		return true
	default:
		return reason == ReasonSuccess
	}
}
