// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later
//
// Code generated from packages/asyncapi/asyncapi.yaml; DO NOT EDIT.

package protocol

import (
	"encoding/json"
)

// Every frame. The message payload is `data`.
type Envelope struct {
	// Message name, e.g. `execution:dispatch`.
	Type string `json:"type"`
	// Set on commands only. The receiver answers with one `result` whose replyTo is this id.
	ID string `json:"id,omitzero"`
	// Set on `result`, `log:lines`, `log:search:hits` and `usage:chunks`. The command this answers.
	ReplyTo string `json:"replyTo,omitzero"`
	// Set on a `result` whose command failed; `data` is then absent.
	Error *ErrorInfo `json:"error,omitzero"`
	// Features the receiver must have to act on this command. A receiver
	// missing any of them answers without acting: `forbidden` when
	// every one it lacks is `disabled`, else `unsupported`.
	Requires []string `json:"requires,omitzero"`
	// The payload, per message type. May be absent when empty.
	Data json.RawMessage `json:"data,omitzero"`
}

// No payload.
type Empty struct {
}

type AuthInit struct {
	// The org id from the runner token.
	Org string `json:"org"`
	// tokenHash, hex SHA-256 of the whole runner token.
	Token string `json:"token"`
	// Base64 (standard, padded) of 32 random bytes.
	Nonce string `json:"nonce"`
	// Base64 of a fresh ML-KEM-768 encapsulation key (1184 bytes).
	Ek string `json:"ek"`
}

type AuthChallenge struct {
	// Base64 of 32 random bytes.
	Nonce string `json:"nonce"`
	// Base64 of the ML-KEM-768 ciphertext for auth:init's ek (1088 bytes).
	Ct string `json:"ct"`
}

type AuthProof struct {
	// Base64 of HMAC-SHA256(kMac, th).
	Mac string `json:"mac"`
}

type Hello struct {
	// This install's id. Several installs may share one runner token;
	// each has its own installId. It is random, generated once per data
	// directory and stored there, so it survives restarts and upgrades.
	// The daemon can't tell a copied data directory from the original,
	// so copies (a cloned VM image, a copied volume) must not share one.
	// When a second connection comes with an installId already
	// connected, the station keeps the newest connection and sends the
	// older one goodbye `duplicate_install` with `retry: false`; that
	// daemon stops connecting until its station settings change or it
	// restarts.
	//
	// A station refuses a hello with no installId or a longer one, or
	// whose agent and features together pass 16 KiB (their strings,
	// plus 16 bytes a feature), with goodbye `protocol_error`, retry
	// true.
	InstallID string     `json:"installId"`
	Agent     *AgentInfo `json:"agent"`
	// Optional features this daemon understands, by name, with whether
	// each can be used right now. A name that's absent is not understood.
	// v1.0 names: exec.shell, exec.container, exec.compose, exec.http,
	// exec.config, agent.restart, agent.upgrade. Added since:
	// exec.secrets (RunOptions.secrets and `${NAME}` references in an
	// HTTP spec), usage.series (usage:subscribe), usage.report
	// (usage:refresh, and usage:report when the welcome asks for it).
	// Everything else in this spec is baseline and has no feature name.
	Features map[string]*FeatureStatus `json:"features"`
	// Hash of the task catalog the daemon would send in tasks:sync.
	TasksHash string `json:"tasksHash"`
	// The taskId of every service the station declared (service:apply)
	// that this install holds. The station sends service:remove for one
	// it no longer has. Not part of the catalog: applying or removing a
	// declared service never triggers tasks:sync.
	Services []string `json:"services"`
	// Every execution the daemon still owns: accepted and not yet
	// running, running, or finished with an update not yet acked. An
	// execution the station believes active on this install and absent
	// here was lost by the daemon. Every live one is listed, first;
	// finished ones fill the list up to 4096 entries, oldest first,
	// which keeps the hello under 1 MiB. One left out still gets its
	// updates, which settle it.
	Executions []InventoryEntry `json:"executions"`
}

type AgentInfo struct {
	// Daemon version, e.g. 1.10.0.
	Version string `json:"version"`
	// linux, darwin, windows, ...
	Os string `json:"os"`
	// amd64, arm64, ...
	Arch string `json:"arch"`
	// Hostname.
	Host string `json:"host"`
	// `[daemon] name` display label; absent when unset.
	Name string `json:"name,omitzero"`
}

type FeatureStatus struct {
	State FeatureState `json:"state"`
	// Why it can't be used, for an operator to read.
	Reason string `json:"reason,omitzero"`
}

// Open; any state but available means the feature can't be used now,
// and an unknown one reads as unavailable. available; disabled (the
// operator turned it off in the daemon's config; using it is refused
// as `forbidden`); unavailable (this host can't provide it, e.g. no
// Docker; using it is refused as `unsupported`).
type FeatureState string

const (
	FeatureStateAvailable   FeatureState = "available"
	FeatureStateDisabled    FeatureState = "disabled"
	FeatureStateUnavailable FeatureState = "unavailable"
)

var FeatureStateValues = []FeatureState{FeatureStateAvailable, FeatureStateDisabled, FeatureStateUnavailable}

type InventoryEntry struct {
	ExecutionID string          `json:"executionId"`
	Status      ExecutionStatus `json:"status"`
}

type Welcome struct {
	ConnectionID string `json:"connectionId"`
	// The station's id for this runner, for links to its page on the station.
	RunnerID string `json:"runnerId"`
	// Optional features this station understands, by name, with whether
	// each can be used now, as hello's. A name that's absent is not
	// understood. None in v1.0, so `{}`.
	Features  map[string]*FeatureStatus `json:"features"`
	Heartbeat *Heartbeat                `json:"heartbeat"`
	// How often to send agent:stats; absent = never. A daemon raises a smaller value to the minimum.
	StatsIntervalMs int `json:"statsIntervalMs,omitzero"`
	// How often to send usage:report (see Machine history); absent = never. A daemon raises a smaller value to the minimum.
	UsageIntervalMs int `json:"usageIntervalMs,omitzero"`
	// Largest frame the station accepts. The daemon batches log lines
	// and search hits to fit, and drops any other frame over it. A
	// tasks:sync is one frame: the whole catalog, scripts included, must
	// fit, or the station never gets it.
	//
	// A log:lines frame holds at most half of it. The daemon splits a
	// log line at 65,536 terminal cells (the rest follows as
	// `continued` segments), so a line of plain text encodes to at most
	// about 384 KiB of JSON (6 bytes a cell when every character is
	// escaped), which fits half the minimum frame. A line with colour
	// codes on every cell can encode larger; the daemon cuts such a
	// line to fit and sets `truncated` on it.
	MaxFrameBytes int `json:"maxFrameBytes"`
	// Most execution:update frames the daemon keeps sent and not yet
	// acked; it waits for an ack before sending more. Absent = no limit.
	MaxUnackedUpdates int           `json:"maxUnackedUpdates,omitzero"`
	TasksSync         TasksSyncMode `json:"tasksSync"`
}

// What the daemon sends of its task catalog after welcome: `none` (the
// station has the catalog hello's tasksHash names) or `full` (send
// tasks:sync now). An unknown value is handled as `full`.
type TasksSyncMode string

const (
	TasksSyncModeNone TasksSyncMode = "none"
	TasksSyncModeFull TasksSyncMode = "full"
)

var TasksSyncModeValues = []TasksSyncMode{TasksSyncModeNone, TasksSyncModeFull}

// timeoutMs must exceed intervalMs, so a ping's pong arrives before the
// timeout. A daemon raises a value under the minimum to the minimum.
type Heartbeat struct {
	IntervalMs int `json:"intervalMs"`
	TimeoutMs  int `json:"timeoutMs"`
}

type Goodbye struct {
	Code    GoodbyeCode `json:"code"`
	Message string      `json:"message,omitzero"`
	// Authoritative. False: don't reconnect until the daemon's station
	// settings change (or it restarts). True: reconnect after
	// retryAfterMs, plus normal jitter.
	Retry bool `json:"retry"`
	// Wait at least this long before reconnecting (with retrySpread, at
	// most this long). Absent or 0 = the daemon's own reconnect backoff.
	// A daemon takes a larger value as the maximum, an hour.
	RetryAfterMs int `json:"retryAfterMs,omitzero"`
	// Set with retry true when a fleet must not reconnect at once: the
	// daemon then waits a random time in [0, retryAfterMs] instead of
	// retryAfterMs plus jitter.
	RetrySpread bool `json:"retrySpread,omitzero"`
}

// Open. Act on `retry`, `retryAfterMs` and `retrySpread`, not on the code.
type GoodbyeCode string

const (
	GoodbyeCodeUnauthorized        GoodbyeCode = "unauthorized"
	GoodbyeCodeRevoked             GoodbyeCode = "revoked"
	GoodbyeCodeDisabled            GoodbyeCode = "disabled"
	GoodbyeCodeLimitReached        GoodbyeCode = "limit_reached"
	GoodbyeCodeUnsupportedProtocol GoodbyeCode = "unsupported_protocol"
	GoodbyeCodeOverloaded          GoodbyeCode = "overloaded"
	GoodbyeCodeDraining            GoodbyeCode = "draining"
	GoodbyeCodeDuplicateInstall    GoodbyeCode = "duplicate_install"
	GoodbyeCodeShutdown            GoodbyeCode = "shutdown"
	GoodbyeCodeProtocolError       GoodbyeCode = "protocol_error"
)

var GoodbyeCodeValues = []GoodbyeCode{GoodbyeCodeUnauthorized, GoodbyeCodeRevoked, GoodbyeCodeDisabled, GoodbyeCodeLimitReached, GoodbyeCodeUnsupportedProtocol, GoodbyeCodeOverloaded, GoodbyeCodeDraining, GoodbyeCodeDuplicateInstall, GoodbyeCodeShutdown, GoodbyeCodeProtocolError}

type ErrorInfo struct {
	Code    ErrorCode `json:"code"`
	Message string    `json:"message"`
	// Authoritative, so a code added later is still handled right.
	Retryable bool `json:"retryable"`
}

// Open; act on `retryable`, which is authoritative.
// `invalid`: malformed, or a value that doesn't fit; the same command
// fails again.
// `unauthorized`.
// `forbidden`: refused by the receiver's local policy: a feature the
// operator turned off (`disabled`, RUNWISP_ALLOW), controlling a
// service with manual_trigger = false, dispatching a service.
// `not_found`: names something the receiver doesn't have.
// `conflict`: collides with something the receiver holds (a name a
// runwisp.toml task already has; a service message naming a task that
// isn't a service).
// `unsupported`: an unknown command or enum value, a feature the
// receiver doesn't know, or one this host can't provide (`unavailable`).
// `unavailable`: transient, can't now; retry later. Always retryable.
// `busy`: at capacity; retryable.
// `internal`: the receiver failed.
type ErrorCode string

const (
	ErrorCodeInvalid      ErrorCode = "invalid"
	ErrorCodeUnauthorized ErrorCode = "unauthorized"
	ErrorCodeForbidden    ErrorCode = "forbidden"
	ErrorCodeNotFound     ErrorCode = "not_found"
	ErrorCodeConflict     ErrorCode = "conflict"
	ErrorCodeUnsupported  ErrorCode = "unsupported"
	ErrorCodeUnavailable  ErrorCode = "unavailable"
	ErrorCodeBusy         ErrorCode = "busy"
	ErrorCodeInternal     ErrorCode = "internal"
)

var ErrorCodeValues = []ErrorCode{ErrorCodeInvalid, ErrorCodeUnauthorized, ErrorCodeForbidden, ErrorCodeNotFound, ErrorCodeConflict, ErrorCodeUnsupported, ErrorCodeUnavailable, ErrorCodeBusy, ErrorCodeInternal}

// Cumulative. Covers every execution:update with a seq up to and including `seq`.
type Ack struct {
	// A daemon caps it at the highest seq it sent in this session: an
	// ack past that covers nothing more.
	Seq int64 `json:"seq"`
}

// Ends a streaming command (log:subscribe, log:search, usage:subscribe)
// early. An id that names no running command is ignored.
type Cancel struct {
	// The id of the command to end.
	Command string `json:"command"`
}

// Fields set replace what hello said. A station drops an update whose
// agent and features pass hello's 16 KiB.
type AgentUpdate struct {
	Agent *AgentInfo `json:"agent,omitzero"`
	// The complete set, as in hello; it replaces hello's, it doesn't patch it.
	Features map[string]*FeatureStatus `json:"features,omitzero"`
}

// Sampled when sent. A value the daemon can't measure on its platform
// is absent, never a stand-in.
type AgentStats struct {
	Host   *HostStats   `json:"host"`
	Daemon *DaemonStats `json:"daemon"`
}

// The machine the daemon runs on.
type HostStats struct {
	// 1-minute load average, as the OS reports it (not a percent).
	Load1 *float64 `json:"load1,omitzero"`
	// CPU in use, as a share of the whole machine (100 = every core busy).
	CpuPercent    *float64 `json:"cpuPercent,omitzero"`
	MemTotalBytes int64    `json:"memTotalBytes,omitzero"`
	// Total minus available.
	MemUsedBytes int64 `json:"memUsedBytes,omitzero"`
	CpuCores     int   `json:"cpuCores,omitzero"`
}

// The daemon process itself.
type DaemonStats struct {
	UptimeMs int64 `json:"uptimeMs"`
}

// Install release `version` from the daemon's own built-in release source
// (never a station-supplied location), verify it, replace the binary and
// restart. The result is sent before the restart. Refused as feature
// agent.upgrade shows: `forbidden` unless the operator allowed it
// locally, `unsupported` when this daemon can't replace itself.
type AgentUpgrade struct {
	// Release, e.g. 1.10.2 or v1.10.2.
	Version string `json:"version"`
}

// A station never fails a tasks:sync over a value it doesn't know: it
// leaves out a task whose kind or spec type it doesn't know, and reads
// an unknown enum value anywhere else in a task by that enum's
// fallback. It also leaves out a task past a bound in TaskDefinition
// (description, spec, options.env, schedules, service instances), as
// runwisp.toml doesn't bound them; the daemon logs a warning naming it.
// A task left out keeps its stored row, and the station doesn't record
// the sync's hash, so the next hello syncs again. Only a sync over
// `tasks`' maxItems is refused as `invalid`, whole.
type TasksSync struct {
	// Identifies the catalog (hello's tasksHash).
	Hash string `json:"hash"`
	// The daemon's own tasks and services (runwisp.toml), by name.
	Tasks []TaskDefinition `json:"tasks"`
}

// Fields of the `result` answering tasks:sync.
type TasksSyncResult struct {
	Added   int `json:"added,omitzero"`
	Updated int `json:"updated,omitzero"`
	// Tasks marked out of sync.
	Removed int `json:"removed,omitzero"`
	Total   int `json:"total,omitzero"`
}

// A task past one of its bounds is left out of the sync (see TasksSync).
type TaskDefinition struct {
	Name        string   `json:"name"`
	Kind        TaskKind `json:"kind"`
	Group       string   `json:"group,omitzero"`
	Description string   `json:"description,omitzero"`
	// A task is one of the ExecutionSpec types. Units of other kinds are not synced. At most 256 KiB as JSON.
	Spec ExecutionSpec `json:"spec"`
	// Absent = no timeout.
	TimeoutMs int `json:"timeoutMs,omitzero"`
	// options.env's keys and values together at most 64 KiB.
	Options *RunOptions `json:"options,omitzero"`
	// Absent = no limit.
	MaxConcurrent int           `json:"maxConcurrent,omitzero"`
	OnOverlap     OverlapPolicy `json:"onOverlap,omitzero"`
	// Services only; absent for a task. A service's instances restart per this.
	RestartPolicy RestartPolicy `json:"restartPolicy,omitzero"`
	// A task's failed runs (isFailure) are retried up to this many times; the station owns the retries.
	MaxRetries int `json:"maxRetries,omitzero"`
	// Absent = true. False (runwisp.toml's manual_trigger = false): no
	// one may start it by hand. The station still dispatches a task's
	// schedule, retries and chained runs, and refuses a run started by
	// hand itself; the daemon refuses service:control and service:apply
	// on such a service with `forbidden`, so it runs only on its restart
	// policy.
	ManualTrigger *bool `json:"manualTrigger,omitzero"`
	// absent = the daemon default; 0 = retry at once.
	RetryDelayMs *int           `json:"retryDelayMs,omitzero"`
	RetryBackoff Backoff        `json:"retryBackoff,omitzero"`
	Schedules    []TaskSchedule `json:"schedules,omitzero"`
	// Absent = not set locally; 0 = explicitly no jitter.
	JitterMs *int    `json:"jitterMs,omitzero"`
	CatchUp  CatchUp `json:"catchUp,omitzero"`
	// Cap for catchUp all; absent = the station's default.
	MaxCatchUpRuns int `json:"maxCatchUpRuns,omitzero"`
	// In declaration order. Arg params are positional in this order, and options are emitted in it.
	Params []TaskParam `json:"params,omitzero"`
	// A service's instances start when the daemon does. A cron task's shows as its schedules' `enabled`.
	Autostart bool             `json:"autostart,omitzero"`
	Service   *ServiceSettings `json:"service,omitzero"`
	// Set on a task imported from a docker compose file: where it came from, for display.
	Compose *ComposeRef `json:"compose,omitzero"`
	// The names of the task's own secrets (runwisp.toml's secrets and
	// secrets_file, with the defaults that apply), sorted. Never their
	// values. Absent when it has none.
	SecretNames []string `json:"secretNames,omitzero"`
}

// Open. `task` (a cron or one-shot task) or `service`. A station that
// doesn't know a kind leaves the task out.
type TaskKind string

const (
	TaskKindTask    TaskKind = "task"
	TaskKindService TaskKind = "service"
)

var TaskKindValues = []TaskKind{TaskKindTask, TaskKindService}

// Open; a station that doesn't know a value treats it as skip.
type OverlapPolicy string

const (
	OverlapPolicyQueue OverlapPolicy = "queue"
	OverlapPolicySkip  OverlapPolicy = "skip"
	OverlapPolicyKill  OverlapPolicy = "kill"
)

var OverlapPolicyValues = []OverlapPolicy{OverlapPolicyQueue, OverlapPolicySkip, OverlapPolicyKill}

// Open; a station that doesn't know a value treats it as exponential.
type Backoff string

const (
	BackoffConstant    Backoff = "constant"
	BackoffLinear      Backoff = "linear"
	BackoffExponential Backoff = "exponential"
)

var BackoffValues = []Backoff{BackoffConstant, BackoffLinear, BackoffExponential}

// Open; a station that doesn't know a value treats it as never.
type RestartPolicy string

const (
	RestartPolicyNever     RestartPolicy = "never"
	RestartPolicyOnFailure RestartPolicy = "on_failure"
	RestartPolicyAlways    RestartPolicy = "always"
)

var RestartPolicyValues = []RestartPolicy{RestartPolicyNever, RestartPolicyOnFailure, RestartPolicyAlways}

// Missed schedule ticks run: none, the latest one, or up to maxCatchUpRuns. Open; a station that doesn't know a value treats it as skip.
type CatchUp string

const (
	CatchUpSkip   CatchUp = "skip"
	CatchUpLatest CatchUp = "latest"
	CatchUpAll    CatchUp = "all"
)

var CatchUpValues = []CatchUp{CatchUpSkip, CatchUpLatest, CatchUpAll}

// How a param reaches the run. A flag is a boolean. Open; a station that doesn't know a value takes the param as a plain value, as option.
type ParamKind string

const (
	ParamKindEnv    ParamKind = "env"
	ParamKindArg    ParamKind = "arg"
	ParamKindOption ParamKind = "option"
	ParamKindFlag   ParamKind = "flag"
)

var ParamKindValues = []ParamKind{ParamKindEnv, ParamKindArg, ParamKindOption, ParamKindFlag}

// A value type; a param with choices is an enum of them. Open; a station that doesn't know a value treats it as string.
type ParamType string

const (
	ParamTypeString ParamType = "string"
	ParamTypeNumber ParamType = "number"
)

var ParamTypeValues = []ParamType{ParamTypeString, ParamTypeNumber}

// The env a run starts from: the daemon's own, or crond's minimal set.
// Open; a station shows a value it doesn't know as is.
type EnvBase string

const (
	EnvBaseInherit EnvBase = "inherit"
	EnvBaseClean   EnvBase = "clean"
)

var EnvBaseValues = []EnvBase{EnvBaseInherit, EnvBaseClean}

// Open; a station shows a value it doesn't know as is.
type ComposeMode string

const (
	ComposeModeRun   ComposeMode = "run"
	ComposeModeStack ComposeMode = "stack"
	ComposeModeExec  ComposeMode = "exec"
)

var ComposeModeValues = []ComposeMode{ComposeModeRun, ComposeModeStack, ComposeModeExec}

// Open; a station shows a value it doesn't know as is.
type ComposePull string

const (
	ComposePullMissing ComposePull = "missing"
	ComposePullAlways  ComposePull = "always"
	ComposePullNever   ComposePull = "never"
)

var ComposePullValues = []ComposePull{ComposePullMissing, ComposePullAlways, ComposePullNever}

// What a run does when its log reaches logMaxBytes. Open; a station shows a value it doesn't know as the daemon default.
type LogOnFull string

const (
	LogOnFullDropNew LogOnFull = "drop_new"
	LogOnFullDropOld LogOnFull = "drop_old"
	LogOnFullKill    LogOnFull = "kill"
)

var LogOnFullValues = []LogOnFull{LogOnFullDropNew, LogOnFullDropOld, LogOnFullKill}

// json sends `json` as application/json, form sends `fields` URL-encoded. Open; a station shows a kind it doesn't know as is.
type HTTPBodyKind string

const (
	HTTPBodyKindJson HTTPBodyKind = "json"
	HTTPBodyKindForm HTTPBodyKind = "form"
)

var HTTPBodyKindValues = []HTTPBodyKind{HTTPBodyKindJson, HTTPBodyKindForm}

type TaskSchedule struct {
	Cron string `json:"cron"`
	// IANA zone.
	Timezone string `json:"timezone"`
	Enabled  bool   `json:"enabled"`
}

type TaskParam struct {
	// The param's identity, unique within the task: the `inputs` key and
	// how the daemon names it in runwisp.toml, its API and run history.
	// For an option or flag it is also the literal token passed
	// (`--force`, or `--level=` when a trailing `=` glues the value on);
	// for an env param, the variable name; for an arg, its label.
	Key         string    `json:"key"`
	Kind        ParamKind `json:"kind"`
	Type        ParamType `json:"type"`
	Required    bool      `json:"required,omitzero"`
	Default     *string   `json:"default,omitzero"`
	Choices     []string  `json:"choices,omitzero"`
	AllowCustom bool      `json:"allowCustom,omitzero"`
	Description string    `json:"description,omitzero"`
}

type ServiceSettings struct {
	// Absent = 1; on service:apply for a service from the daemon's own config, its own.
	Instances int `json:"instances,omitzero"`
	// Before each restart; 0 = restart at once.
	RestartDelayMs *int    `json:"restartDelayMs,omitzero"`
	RestartBackoff Backoff `json:"restartBackoff,omitzero"`
	// Uptime after which an instance counts as healthy; 0 = at once.
	BackoffResetAfterMs *int `json:"backoffResetAfterMs,omitzero"`
}

type ComposeRef struct {
	File        string `json:"file"`
	ProjectName string `json:"projectName"`
	Service     string `json:"service,omitzero"`
}

// What to run. Discriminated by `type`. In a command to the daemon,
// type X needs feature `exec.X`, so the station puts `exec.X` in
// `requires`, and the daemon refuses a type it doesn't know with
// `unsupported`. A spec in tasks:sync carries no `requires` (the
// station advertises no exec features); a station leaves out a task
// whose type it doesn't know.
type ExecutionSpec = json.RawMessage

type ShellSpec struct {
	Type   string `json:"type"`
	Script string `json:"script"`
	// Absolute interpreter path; absent = /bin/sh.
	Shell      string `json:"shell,omitzero"`
	WorkingDir string `json:"workingDir,omitzero"`
	// 3 or 4 octal digits.
	Umask string `json:"umask,omitzero"`
	// Default inherit.
	EnvBase EnvBase `json:"envBase,omitzero"`
}

type ContainerSpec struct {
	Type      string `json:"type"`
	Script    string `json:"script"`
	BaseImage string `json:"baseImage,omitzero"`
	// Built after baseImage, in order.
	Blocks []DockerfileBlock `json:"blocks,omitzero"`
	// Set in the container; the run's options.env and inputs override it.
	Env     map[string]string `json:"env,omitzero"`
	Volumes []VolumeMount     `json:"volumes,omitzero"`
	Ports   []PortMapping     `json:"ports,omitzero"`
	// Raw Dockerfile. Exactly one of dockerfile and baseImage is set, and blocks only with baseImage; anything else is refused as `invalid`.
	Dockerfile string `json:"dockerfile,omitzero"`
}

type DockerfileBlock struct {
	// Written as a comment above the block.
	Label string `json:"label"`
	// Dockerfile instructions.
	Dockerfile string `json:"dockerfile"`
}

type VolumeMount struct {
	Host      string `json:"host"`
	Container string `json:"container"`
	ReadOnly  bool   `json:"readOnly,omitzero"`
}

type PortMapping struct {
	Host      int          `json:"host"`
	Container int          `json:"container"`
	Protocol  PortProtocol `json:"protocol,omitzero"`
}

// Absent = tcp. Open; a station shows a value it doesn't know as is.
type PortProtocol string

const (
	PortProtocolTcp  PortProtocol = "tcp"
	PortProtocolUdp  PortProtocol = "udp"
	PortProtocolSctp PortProtocol = "sctp"
)

var PortProtocolValues = []PortProtocol{PortProtocolTcp, PortProtocolUdp, PortProtocolSctp}

type KeyValue struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type ComposeSpec struct {
	Type         string      `json:"type"`
	File         string      `json:"file"`
	ProjectName  string      `json:"projectName"`
	Service      string      `json:"service,omitzero"`
	Mode         ComposeMode `json:"mode"`
	Profiles     []string    `json:"profiles,omitzero"`
	EnvFile      []string    `json:"envFile,omitzero"`
	WorkingDir   string      `json:"workingDir,omitzero"`
	WithDeps     bool        `json:"withDeps,omitzero"`
	Pull         ComposePull `json:"pull,omitzero"`
	ServicePorts bool        `json:"servicePorts,omitzero"`
	Command      string      `json:"command,omitzero"`
}

// Part of exec.secrets: in url, header values, a json body's text and
// form field values, `${NAME}` is replaced with the run's value of NAME
// from its environment (the task's env and secrets, options.env,
// options.secrets, env params; not the daemon's own environment).
// `$${` is a literal `${`. A NAME the run doesn't define is left as is.
// A secret's value prints as `[redacted]` in the run's output.
type HTTPSpec struct {
	Type    string     `json:"type"`
	Method  string     `json:"method"`
	URL     string     `json:"url"`
	Headers []KeyValue `json:"headers,omitzero"`
	// Absent = no body.
	Body *HTTPBody `json:"body,omitzero"`
}

type HTTPBody struct {
	Kind HTTPBodyKind `json:"kind"`
	// kind json: the JSON text.
	Json string `json:"json,omitzero"`
	// kind form: the fields, in order.
	Fields []KeyValue `json:"fields,omitzero"`
}

// Run the daemon's own task `taskName`. The dispatch's timeoutMs and
// options apply to this run only; an env that differs from the task's
// own, or any secrets, needs the task's RUNWISP_ALLOW=station-dispatch.
type ConfigSpec struct {
	Type     string `json:"type"`
	TaskName string `json:"taskName"`
}

// Per-run knobs. An absent field means the daemon default (for a config spec, the task's own value).
type RunOptions struct {
	// Replaces the task's own env, not merged into it; `{}` clears it.
	Env map[string]string `json:"env,omitzero"`
	// Feature exec.secrets; a station sends it in `requires` whenever it
	// sets this. Set into the run's environment like env, merged over
	// the task's own secrets (a name in both takes this value). Each
	// value prints as `[redacted]` in the run's output and uploaded
	// logs. A daemon never sends it (tasks:sync carries secretNames).
	// On a config spec it needs the task's
	// RUNWISP_ALLOW=station-dispatch, as a differing env does.
	Secrets map[string]string `json:"secrets,omitzero"`
	// SIGTERM to SIGKILL window; 0 = kill at once.
	GracefulStopMs *int      `json:"gracefulStopMs,omitzero"`
	LogMaxBytes    int64     `json:"logMaxBytes,omitzero"`
	LogOnFull      LogOnFull `json:"logOnFull,omitzero"`
	// Which ends count as failed (isFailure), as runwisp.toml's
	// `failures`. Each entry is an EndReason other than succeeded, an
	// exit code `N` or range `N-M` within 1-255, or `output:<RE2>` (an
	// output line matching). Plain entries replace the default policy;
	// entries all prefixed `+` (add) or `-` (drop) adjust it. Mixing
	// the two, or an entry that doesn't parse, is refused with `invalid`.
	// A daemon refuses an EndReason it doesn't know with `unsupported`;
	// a station keeps such an entry of a tasks:sync as is.
	// Absent keeps the default policy; an empty list means no end
	// counts as failed.
	Failures []string `json:"failures,omitzero"`
}

// Idempotent by executionId: a repeat succeeds again without a second
// run. A result without error is the acceptance; a run that then ends
// before it starts (on_overlap skip, a full queue) says so in its
// finished update. An executionId a stop named first (see
// ExecutionStop) is accepted and finished at once with reason
// `stopped`. A refusal leaves no run behind:
//   - `invalid`: a required field is missing, an executionId or taskId
//     isn't a StationId, or the spec, params, inputs or options don't
//     parse or don't fit (an input naming no param or a reserved
//     environment variable, a secret naming a reserved or invalid
//     environment variable, params with a config
//     spec, a failures list that doesn't parse).
//   - `unsupported`: an unknown spec type or enum value, an unknown end
//     reason in failures, a `requires` feature the daemon lacks, or a
//     spec type whose backend this host lacks (no Docker; a config spec
//     with no runwisp.toml tasks), as its `exec.X` feature shows.
//   - `forbidden`: local policy: the spec type is off (RUNWISP_ALLOW),
//     the config spec names a service, or changes its env or sets
//     secrets without RUNWISP_ALLOW=station-dispatch.
//   - `not_found`: the config spec names no task of the daemon's config.
//   - `conflict`: an inline spec's taskId maps onto a runwisp.toml task's
//     name (`station-<taskId>`).
//   - `unavailable` (retryable): the daemon is shutting down.
//   - `internal`: anything unexpected.
type ExecutionDispatch struct {
	ExecutionID string `json:"executionId"`
	// The station's task this runs. An inline spec runs as the daemon's task `station-<taskId>`.
	TaskID string        `json:"taskId"`
	Spec   ExecutionSpec `json:"spec"`
	// Values of the run's params by key. For a config spec those are the
	// TOML task's params; for any other spec they are the `params` sent
	// with the dispatch. An absent key takes the param's default; a
	// present one, even empty, is that value. A flag's value is `true`
	// or `false`, a number's a decimal. A key that names no param, or a
	// value that doesn't fit its param, is refused as `invalid`.
	Inputs map[string]string `json:"inputs,omitzero"`
	// For a spec other than config: the parameters the run declares, in
	// declaration order, which `inputs` keys. A config spec takes none.
	Params []TaskParam `json:"params,omitzero"`
	// 0 = no timeout. Absent = the task's own for a config spec, else no timeout.
	TimeoutMs *int        `json:"timeoutMs,omitzero"`
	Options   *RunOptions `json:"options,omitzero"`
	LogUpload LogUpload   `json:"logUpload"`
}

// Open; an unknown value is refused as `unsupported`. What the daemon uploads
// of a run's log: none (it stays on the daemon, read through log:subscribe
// and log:search), archive (one log.archive upload when the run ends),
// stream (as archive, plus log.chunk uploads while it runs).
type LogUpload string

const (
	LogUploadNone    LogUpload = "none"
	LogUploadArchive LogUpload = "archive"
	LogUploadStream  LogUpload = "stream"
)

var LogUploadValues = []LogUpload{LogUploadNone, LogUploadArchive, LogUploadStream}

// Stops a running execution, or one accepted and still waiting to start;
// either finishes with reason stopped. Stopping a finished execution
// succeeds. One the daemon can't stop yet (its state is still settling)
// is refused with `unavailable`, retryable.
//
// A stop travels apart from its dispatch and can arrive first. A stop
// for an executionId the daemon never had is refused with `not_found`,
// and the daemon remembers the id for 10 minutes (the latest 1024 such
// ids): a dispatch of it in that time is accepted and at once finished
// with an execution:update of reason `stopped` and no startedAt,
// exitCode or log. Nothing runs. The daemon keeps these ids in memory
// only: a daemon restart forgets them.
type ExecutionStop struct {
	ExecutionID string `json:"executionId"`
}

// CLOSED. accepted (not started yet), running, finished.
type ExecutionStatus string

const (
	ExecutionStatusAccepted ExecutionStatus = "accepted"
	ExecutionStatusRunning  ExecutionStatus = "running"
	ExecutionStatusFinished ExecutionStatus = "finished"
)

var ExecutionStatusValues = []ExecutionStatus{ExecutionStatusAccepted, ExecutionStatusRunning, ExecutionStatusFinished}

// Each update is a full snapshot of the execution, not a patch: a field
// it leaves out is unset. A finished execution gets one update with
// status finished, and, after its log archive is uploaded, a second one
// repeating it with `log` added. Both are sequenced and acked; the
// station keeps the first one's outcome.
//
// A service instance's run is an execution the daemon starts itself: its
// executionId is the daemon's run id, and every update of it carries the
// service (taskId or taskName, as in service:status) and instance, so
// the station records the run from whichever update it sees first.
type ExecutionUpdate struct {
	Seq         int64  `json:"seq"`
	ExecutionID string `json:"executionId"`
	// Set on a run of a service the station declared. Its service:apply taskId.
	TaskID string `json:"taskId,omitzero"`
	// Set on a run of a service from the daemon's own config. Its name.
	TaskName string `json:"taskName,omitzero"`
	// Set on a service instance's run. 0-based instance slot.
	Instance *int `json:"instance,omitzero"`
	// running or finished. A dispatch's result is its acceptance; accepted appears only in hello's inventory.
	Status ExecutionStatus `json:"status"`
	// Unix ms.
	StartedAt int64 `json:"startedAt,omitzero"`
	// Unix ms.
	FinishedAt int64 `json:"finishedAt,omitzero"`
	// Set when finished.
	Reason EndReason `json:"reason,omitzero"`
	// Set when finished. Whether the run failed, under its failures
	// policy; this alone decides it. `reason` only says how the run
	// ended: `failed` can come with isFailure false (an exit code the
	// policy doesn't count, or `failures = []`), `stopped` with
	// isFailure true (`stopped` in failures), and `failed` with exitCode
	// 0 when an `output:` pattern matched. `succeeded` is never a
	// failure.
	IsFailure *bool `json:"isFailure,omitzero"`
	// Set when the process exited on its own. Absent for a run that never started or was killed by a signal.
	ExitCode *int `json:"exitCode,omitzero"`
	// Set when the process was killed by a signal: its POSIX name as the
	// daemon's OS knows it (SIGKILL, SIGTERM), since numbers differ
	// between platforms. A signal with no name is sent as SIG<number>.
	Signal string          `json:"signal,omitzero"`
	Usage  *ExecutionUsage `json:"usage,omitzero"`
	Log    *LogArchive     `json:"log,omitzero"`
}

// Open. How a run ended, not whether it failed (isFailure says that). A
// receiver that doesn't know the value goes by isFailure.
type EndReason string

const (
	EndReasonSucceeded     EndReason = "succeeded"
	EndReasonFailed        EndReason = "failed"
	EndReasonStopped       EndReason = "stopped"
	EndReasonTimeout       EndReason = "timeout"
	EndReasonCrashed       EndReason = "crashed"
	EndReasonSkipped       EndReason = "skipped"
	EndReasonLogOverflow   EndReason = "log_overflow"
	EndReasonQueueFull     EndReason = "queue_full"
	EndReasonDstSkipped    EndReason = "dst_skipped"
	EndReasonDaemonStopped EndReason = "daemon_stopped"
	EndReasonMissed        EndReason = "missed"
	EndReasonStartFailed   EndReason = "start_failed"
	EndReasonUnhealthy     EndReason = "unhealthy"
	EndReasonContainerDown EndReason = "container_down"
	EndReasonAgentFailed   EndReason = "agent_failed"
	EndReasonNeedsInput    EndReason = "needs_input"
	EndReasonOutOfMemory   EndReason = "out_of_memory"
)

var EndReasonValues = []EndReason{EndReasonSucceeded, EndReasonFailed, EndReasonStopped, EndReasonTimeout, EndReasonCrashed, EndReasonSkipped, EndReasonLogOverflow, EndReasonQueueFull, EndReasonDstSkipped, EndReasonDaemonStopped, EndReasonMissed, EndReasonStartFailed, EndReasonUnhealthy, EndReasonContainerDown, EndReasonAgentFailed, EndReasonNeedsInput, EndReasonOutOfMemory}

type ExecutionUsage struct {
	PeakMemoryBytes *int64 `json:"peakMemoryBytes,omitzero"`
	CpuTimeMs       *int64 `json:"cpuTimeMs,omitzero"`
}

type LogArchive struct {
	// The key of the upload:request target used. A station accepts only
	// a key it issued for this executionId's log.archive and ignores the
	// `log` of an update with any other.
	Key string `json:"key"`
	// Gzipped size.
	Bytes int64 `json:"bytes"`
	// Log chunks uploaded (chunk 0..chunks-1); absent = unknown (an archive retried after a daemon restart).
	Chunks *int `json:"chunks,omitzero"`
	// Absolute line index of the archive's first line; absent = 0. The
	// lines before it were rotated away (logOnFull drop_old).
	FirstLine int64 `json:"firstLine,omitzero"`
}

// Streams log:lines (replyTo = this command's id) from fromLine on, then,
// with follow, live lines with no gap or overlap. Ends with a result
// (LogSubscribeResult): when limit lines were sent, when the run finished
// and all lines were sent, without follow once it caught up, or after
// `cancel`. A log the daemon can't read ends it with an `internal` error.
// Follow or not, an executionId the daemon has no run of (never had,
// or retention removed it) is refused with `not_found`, and one it
// accepted whose run isn't set up yet with `unavailable` (retryable).
// Once a run's log.archive is uploaded the daemon deletes its local
// log, so a subscription to that run sends no lines and ends `done`.
type LogSubscribe struct {
	ExecutionID string `json:"executionId"`
	// First absolute line; 0 = start; negative = the last -fromLine lines (a tail).
	FromLine int64 `json:"fromLine"`
	Follow   bool  `json:"follow"`
	// Most lines to send; absent = no limit.
	Limit int64 `json:"limit,omitzero"`
}

type LogSubscribeResult struct {
	NextLine int64            `json:"nextLine"`
	Stopped  LogSubscribeStop `json:"stopped"`
}

// Open. Why a log:subscribe ended: done (the run finished and every line
// was sent), caught_up (no follow: every line written so far was sent;
// the run goes on), limit, cancelled. Only done means there is nothing
// more to read.
type LogSubscribeStop string

const (
	LogSubscribeStopDone      LogSubscribeStop = "done"
	LogSubscribeStopCaughtUp  LogSubscribeStop = "caught_up"
	LogSubscribeStopLimit     LogSubscribeStop = "limit"
	LogSubscribeStopCancelled LogSubscribeStop = "cancelled"
)

var LogSubscribeStopValues = []LogSubscribeStop{LogSubscribeStopDone, LogSubscribeStopCaughtUp, LogSubscribeStopLimit, LogSubscribeStopCancelled}

type LogLines struct {
	Lines []LogLine `json:"lines"`
	Gap   *LogGap   `json:"gap,omitzero"`
}

// Lines [from, to) are gone from the daemon (rotated away under
// logOnFull drop_old) and can't be fetched from it again. A station
// that took the run's log chunks may still have them there. A gap
// covers only lines the subscription asked for: from is never below
// its fromLine.
type LogGap struct {
	From int64 `json:"from"`
	To   int64 `json:"to"`
}

type LogLine struct {
	// Absolute line index.
	N int64 `json:"n"`
	// Unix ms; absent = unknown.
	Ts     int64     `json:"ts,omitzero"`
	Stream LogStream `json:"stream"`
	// No trailing newline.
	Text string `json:"text"`
	// This segment continues the previous line, which the daemon split
	// at its maximum line size. Set on live lines only: the stored log
	// doesn't keep the split, so a log:search hit never carries it.
	Continued bool `json:"continued,omitzero"`
	// The text was cut off: a log:search hit's at 4 KiB, a log:lines
	// line's to fit the frame (see welcome.maxFrameBytes).
	Truncated bool `json:"truncated,omitzero"`
}

// CLOSED. stdout, stderr, or system (lines the daemon writes itself).
type LogStream string

const (
	LogStreamStdout LogStream = "stdout"
	LogStreamStderr LogStream = "stderr"
	LogStreamSystem LogStream = "system"
)

var LogStreamValues = []LogStream{LogStreamStdout, LogStreamStderr, LogStreamSystem}

// Searches the local logs of the daemon's station executions, dispatched
// or service instances' runs: with executionId that run alone, else
// every run taskIds, taskNames, since and until select, newest first,
// one run at a time. Hits stream as log:search:hits (replyTo = this command's id); a
// LogSearchResult ends it once every run is scanned, a cap or timeoutMs
// is reached, or after `cancel`. With executionId, an unknown execution
// is refused with not_found and one not started yet with unavailable.
// A run whose log.archive was uploaded has no local log left, so it
// yields no hits (with executionId, the search ends `done`).
type LogSearch struct {
	// A line matches when it matches every term. Compiled by the station
	// from the user's query. Exactly one of terms and regex is set; a
	// search with both or neither is refused as `invalid`.
	Terms []LogSearchTerm `json:"terms,omitzero"`
	// RE2. A line matches when it matches regex.
	Regex string `json:"regex,omitzero"`
	// False: terms and regex ignore case (terms' parts and the line are
	// both lowercased, as Go's strings.ToLower does).
	CaseSensitive bool `json:"caseSensitive,omitzero"`
	// Search only this execution's log; taskIds, taskNames, since and until are ignored.
	ExecutionID string `json:"executionId,omitzero"`
	// With executionId, start at this absolute line (0 = the first), to resume where nextLine left off.
	FromLine int64 `json:"fromLine,omitzero"`
	// Station tasks to search, by the taskId of execution:dispatch or service:apply.
	TaskIds []string `json:"taskIds,omitzero"`
	// Tasks of the daemon's own config to search, by name (a config
	// spec's taskName, a service's taskName). With taskIds empty too,
	// every task is searched.
	TaskNames []string `json:"taskNames,omitzero"`
	// Unix ms; only runs that overlap [since, until]: still running, or ended at or after since. Absent = no bound.
	Since int64 `json:"since,omitzero"`
	// Unix ms; only runs that overlap [since, until]: started at or before until. Absent = no bound.
	Until int64 `json:"until,omitzero"`
	// Lines before and after each hit.
	Context int `json:"context,omitzero"`
	// Stop after this many hits.
	MaxHits int `json:"maxHits"`
	// Stop after this many bytes of hit text (lines and context). Absent = no limit.
	MaxBytes int `json:"maxBytes,omitzero"`
	// The daemon stops on its own after this long.
	TimeoutMs int `json:"timeoutMs"`
}

// One term: its literal parts in order, separated by `*` (any run of
// characters on the line, including none). A word character is a
// Unicode letter or digit; everything else separates words.
type LogSearchTerm struct {
	// Non-empty literal pieces between the wildcards, in order.
	Parts []string `json:"parts"`
	// Where the first part must begin.
	Start TermAnchor `json:"start"`
	// Where the last part must end.
	End TermAnchor `json:"end"`
}

// Where a term's edge may sit: `any` position, or a `word` boundary.
// A search with an anchor the daemon doesn't know is refused as
// `unsupported`.
type TermAnchor string

const (
	TermAnchorAny  TermAnchor = "any"
	TermAnchorWord TermAnchor = "word"
)

var TermAnchorValues = []TermAnchor{TermAnchorAny, TermAnchorWord}

type LogSearchHits struct {
	Hits     []LogSearchHit     `json:"hits"`
	Progress *LogSearchProgress `json:"progress"`
}

// A matching line and its context. Each line's text is cut to 4 KiB, with truncated set when it was.
type LogSearchHit struct {
	ExecutionID string    `json:"executionId"`
	Line        *LogLine  `json:"line"`
	Before      []LogLine `json:"before,omitzero"`
	After       []LogLine `json:"after,omitzero"`
}

type LogSearchProgress struct {
	RunsScanned  int   `json:"runsScanned"`
	RunsTotal    int   `json:"runsTotal"`
	BytesScanned int64 `json:"bytesScanned"`
}

// Fields of the `result` answering log:search.
type LogSearchResult struct {
	Progress *LogSearchProgress `json:"progress"`
	Stopped  LogSearchStop      `json:"stopped"`
	// With executionId, unless stopped is done, the line to resume the search from.
	NextLine int64 `json:"nextLine,omitzero"`
}

// Open. Why a log:search ended.
type LogSearchStop string

const (
	LogSearchStopDone      LogSearchStop = "done"
	LogSearchStopMaxHits   LogSearchStop = "max_hits"
	LogSearchStopMaxBytes  LogSearchStop = "max_bytes"
	LogSearchStopTimeout   LogSearchStop = "timeout"
	LogSearchStopCancelled LogSearchStop = "cancelled"
)

var LogSearchStopValues = []LogSearchStop{LogSearchStopDone, LogSearchStopMaxHits, LogSearchStopMaxBytes, LogSearchStopTimeout, LogSearchStopCancelled}

// The daemon asks for a run's uploads only after the station acked one
// of that run's execution:updates. The station answers `not_found` for
// a run it hasn't recorded. A retryable error (`busy`, `unavailable`)
// makes the daemon ask again later, with backoff, without reconnecting.
//
// For log.chunk the daemon asks for a batch of targets from the chunk
// it is about to send, uses them in order, and asks again from the next
// chunk once they run out. It stops streaming the run on an empty list
// or a non-retryable error. A target the upload answers 401 or 403
// (an expired or revoked link) makes the daemon drop the targets it
// holds and ask again from the same chunk, once: a 401 or 403 from that
// fresh target stops the stream too. Other failed uploads are retried
// with the same target.
type UploadRequest struct {
	ExecutionID string        `json:"executionId"`
	Purpose     UploadPurpose `json:"purpose"`
	// First chunk (log.chunk); absent = 0.
	FromChunk int `json:"fromChunk,omitzero"`
	// Targets wanted (log.chunk); absent = as many as the station gives at once.
	Count int `json:"count,omitzero"`
}

// Open; an unknown purpose is answered `unsupported`.
type UploadPurpose string

const (
	UploadPurposeLogArchive UploadPurpose = "log.archive"
	UploadPurposeLogChunk   UploadPurpose = "log.chunk"
)

var UploadPurposeValues = []UploadPurpose{UploadPurposeLogArchive, UploadPurposeLogChunk}

// Fewer targets than asked for is fine: the daemon asks again when they
// run out. An empty list means no upload is allowed (the station
// refused it, or a cap is reached): the daemon stops uploading for that
// run and doesn't retry.
type UploadRequestResult struct {
	Uploads []UploadTarget `json:"uploads"`
}

type UploadTarget struct {
	// Set on a log.chunk target: the chunk it takes. The daemon uses it only for that chunk and drops a target for any other.
	Chunk  *int   `json:"chunk,omitzero"`
	URL    string `json:"url"`
	Method string `json:"method"`
	// Send exactly these headers with the upload.
	Headers map[string]string `json:"headers,omitzero"`
	Key     string            `json:"key"`
}

// Feature usage.series. Streams usage:chunks (replyTo = this command's
// id) from byte offset of chunk on; 0 and 0 ask for the whole history
// (see Usage series). With follow, it goes on with each bucket as it
// closes. Ends with a result (UsageSubscribeResult): when the run
// finished and everything was sent, without follow once it caught up,
// or after `cancel`. A run that was never measured sends nothing: one
// that ended within a moment, or doesn't run as a process on the
// daemon's host. So does a cursor past what the daemon has, which
// happens when the daemon was killed before storing what it had sent.
// executionId is refused as in log:subscribe. The history goes with
// the run once retention removes it.
type UsageSubscribe struct {
	ExecutionID string `json:"executionId"`
	Chunk       int    `json:"chunk"`
	Offset      int    `json:"offset"`
	Follow      bool   `json:"follow"`
}

// chunk and offset are where the next usage:subscribe goes on from.
type UsageSubscribeResult struct {
	Chunk   int                `json:"chunk"`
	Offset  int                `json:"offset"`
	Stopped UsageSubscribeStop `json:"stopped"`
}

// Open. Why a usage:subscribe ended: done (the run finished and
// everything was sent), caught_up (no follow: everything so far was
// sent; the run goes on), cancelled. Only done means there is nothing
// more to read.
type UsageSubscribeStop string

const (
	UsageSubscribeStopDone      UsageSubscribeStop = "done"
	UsageSubscribeStopCaughtUp  UsageSubscribeStop = "caught_up"
	UsageSubscribeStopCancelled UsageSubscribeStop = "cancelled"
)

var UsageSubscribeStopValues = []UsageSubscribeStop{UsageSubscribeStopDone, UsageSubscribeStopCaughtUp, UsageSubscribeStopCancelled}

type UsageChunks struct {
	Chunks []UsageChunk `json:"chunks"`
}

// Bytes of one chunk. They always end at the end of a bucket.
type UsageChunk struct {
	// The chunk's number in the run's history.
	Chunk int `json:"chunk"`
	// Unix ms. When the chunk's first bucket starts.
	StartAt int64 `json:"startAt"`
	// Where in the chunk data goes.
	Offset int `json:"offset"`
	// Base64 (RFC 4648, padded).
	Data string `json:"data"`
}

// See Machine history. With no `until` and no chunks it stores nothing
// and only asks how far the station's copy goes. A station leaves out a
// chunk it can't read, one of a series it doesn't know, and one outside
// the time it keeps history for.
type UsageReport struct {
	// The machine's memory; absent when unknown.
	MemoryTotalBytes int64 `json:"memoryTotalBytes,omitzero"`
	// Unix ms. With this report, the station has everything the daemon
	// measured up to then. Absent when more reports follow.
	Until  int64               `json:"until,omitzero"`
	Chunks []MachineUsageChunk `json:"chunks"`
}

type UsageReportResult struct {
	// The `until` the station has for this install; 0 when it has none.
	Until int64 `json:"until"`
}

// A whole chunk of the machine history. A `task` series has exactly one
// of taskId and taskName, as in the service messages.
type MachineUsageChunk struct {
	Series MachineUsageSeries `json:"series"`
	// A task the station dispatched or declared, by its own task id.
	TaskID string `json:"taskId,omitzero"`
	// A task from the daemon's own config, by name.
	TaskName string `json:"taskName,omitzero"`
	// Tells apart chunks written before and after a restart.
	Boot int64 `json:"boot"`
	// Unix ms. When the chunk's first bucket starts.
	StartAt int64 `json:"startAt"`
	// Base64 (RFC 4648, padded).
	Data string `json:"data"`
}

// Open. What a chunk of the machine history measured.
type MachineUsageSeries string

const (
	MachineUsageSeriesHost    MachineUsageSeries = "host"
	MachineUsageSeriesRunwisp MachineUsageSeries = "runwisp"
	MachineUsageSeriesTask    MachineUsageSeries = "task"
)

var MachineUsageSeriesValues = []MachineUsageSeries{MachineUsageSeriesHost, MachineUsageSeriesRunwisp, MachineUsageSeriesTask}

// Idempotent upsert of a service. Re-sent after reconnect. For a
// service from the daemon's own config, each apply is the station's
// whole set of overrides of its TOML definition: an absent field (and
// an absent spec) is the TOML's value, not the last apply's.
//
// Exactly one of taskId and taskName is set, here and in every service
// message; anything else is refused as `invalid`. A taskName the daemon
// has no service of is `not_found`.
type ServiceApply struct {
	// A service the station declared, by its own task id. The daemon runs it as its task `station-<taskId>`.
	TaskID string `json:"taskId,omitzero"`
	// A service from the daemon's own config
	TaskName string `json:"taskName,omitzero"`
	// Absent keeps the command of a service from the daemon's own config.
	Spec     ExecutionSpec    `json:"spec,omitzero"`
	Settings *ServiceSettings `json:"settings"`
	// When the instances restart, as TaskDefinition's. Absent = the
	// daemon's own config's for a service from it, else `always`. An
	// unknown value is refused as `unsupported`.
	RestartPolicy RestartPolicy `json:"restartPolicy,omitzero"`
	Options       *RunOptions   `json:"options,omitzero"`
	State         DesiredState  `json:"state"`
	// What the daemon uploads of each run of this service. Required on
	// every apply. A service no service:apply has named (one only
	// runwisp.toml defines) streams its runs, as `stream`; the station
	// may refuse that upload:request, and then nothing is uploaded.
	LogUpload LogUpload `json:"logUpload"`
}

// Open; an unknown state is refused as `unsupported`. What the daemon makes
// of the service once applied: `running` starts its instances (one
// that already runs what the apply says is left alone, one whose process
// would differ is restarted, one past `instances` is stopped), `stopped`
// stops them all. Holds until the next
// apply or service:control. A daemon restart forgets it: a service from
// the daemon's own config falls back to its autostart, and a
// station-declared one is gone until the station applies it again after
// the next welcome.
type DesiredState string

const (
	DesiredStateRunning DesiredState = "running"
	DesiredStateStopped DesiredState = "stopped"
)

var DesiredStateValues = []DesiredState{DesiredStateRunning, DesiredStateStopped}

type ServiceControl struct {
	// A service the station declared, by its own task id. The daemon runs it as its task `station-<taskId>`.
	TaskID string `json:"taskId,omitzero"`
	// A service from the daemon's own config
	TaskName string        `json:"taskName,omitzero"`
	Action   ServiceAction `json:"action"`
}

// Open; an unknown action is refused with `unsupported`.
type ServiceAction string

const (
	ServiceActionStart   ServiceAction = "start"
	ServiceActionStop    ServiceAction = "stop"
	ServiceActionRestart ServiceAction = "restart"
)

var ServiceActionValues = []ServiceAction{ServiceActionStart, ServiceActionStop, ServiceActionRestart}

// Removes a service the station declared; a taskId the daemon doesn't
// hold succeeds. A taskName (a service from the daemon's own config) is
// refused with `forbidden`.
type ServiceRemove struct {
	// A service the station declared, by its own task id. The daemon runs it as its task `station-<taskId>`.
	TaskID string `json:"taskId,omitzero"`
	// A service from the daemon's own config
	TaskName string `json:"taskName,omitzero"`
}

// Sent on change and after welcome. Lives as long as the connection. A
// service the daemon no longer has (removed, or dropped from its config)
// gets one last status with state removed and no instances; the station
// forgets it. A station drops a status over 64 KiB, and one for a new
// service once it holds 1024 on the connection.
type ServiceStatus struct {
	// A service the station declared, by its own task id. The daemon runs it as its task `station-<taskId>`.
	TaskID string `json:"taskId,omitzero"`
	// A service from the daemon's own config
	TaskName string       `json:"taskName,omitzero"`
	State    ServiceState `json:"state"`
	// One per desired instance, by its slot. A station keeps the first 256.
	Instances []ServiceInstance `json:"instances"`
}

// Open. running, degraded, stopped, fatal, removed (the service is gone).
type ServiceState string

const (
	ServiceStateRunning  ServiceState = "running"
	ServiceStateDegraded ServiceState = "degraded"
	ServiceStateStopped  ServiceState = "stopped"
	ServiceStateFatal    ServiceState = "fatal"
	ServiceStateRemoved  ServiceState = "removed"
)

var ServiceStateValues = []ServiceState{ServiceStateRunning, ServiceStateDegraded, ServiceStateStopped, ServiceStateFatal, ServiceStateRemoved}

type ServiceInstance struct {
	// 0-based slot.
	Instance int                  `json:"instance"`
	State    ServiceInstanceState `json:"state"`
	Pid      *int                 `json:"pid,omitzero"`
	// Unix ms.
	StartedAt int64 `json:"startedAt,omitzero"`
	// Exits of this slot's runs, operator stops and restarts included,
	// counted afresh from the exit of a run that had become healthy (up
	// backoffResetAfterMs, or passed its health check): that exit counts
	// as 1. 0 before the first exit; a daemon restart resets it.
	RestartCount int `json:"restartCount"`
	// Runs in a row that ended failed, or exited 0, before becoming
	// healthy. A healthy run, or one ending any other way (stopped),
	// resets it; past the service's start retries the slot is fatal.
	StartFails int `json:"startFails"`
	// Exit code of the slot's latest ended run, when its process exited
	// on its own. Absent when it was killed by a signal (see lastSignal),
	// never started, or no run ended since the daemon started.
	LastExitCode *int `json:"lastExitCode,omitzero"`
	// Set when the slot's latest ended run was killed by a signal: its
	// name as in ExecutionUpdate.signal. lastExitCode is then absent.
	LastSignal string `json:"lastSignal,omitzero"`
	// The slot's current or latest run, as in execution:update. Absent before its first run.
	ExecutionID string `json:"executionId,omitzero"`
}

// Open. running, restarting, stopped, fatal.
type ServiceInstanceState string

const (
	ServiceInstanceStateRunning    ServiceInstanceState = "running"
	ServiceInstanceStateRestarting ServiceInstanceState = "restarting"
	ServiceInstanceStateStopped    ServiceInstanceState = "stopped"
	ServiceInstanceStateFatal      ServiceInstanceState = "fatal"
)

var ServiceInstanceStateValues = []ServiceInstanceState{ServiceInstanceStateRunning, ServiceInstanceStateRestarting, ServiceInstanceStateStopped, ServiceInstanceStateFatal}
