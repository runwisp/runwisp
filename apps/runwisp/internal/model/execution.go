// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package model

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// shellUmaskPattern mirrors config.umaskPattern. The TOML path validates umask
// at config load; this is the matching guard for the station-dispatch JSON
// boundary, which deserializes peer-supplied bytes straight into ShellExecution
// and whose Umask/Shell values reach a shell wrapper unquoted (executor.wrapScriptUmask).
var shellUmaskPattern = regexp.MustCompile(`^[0-7]{3,4}$`)

// ExecutionDef is a sealed-type discriminant; ExecType() identifies the concrete
// subtype for JSON deserialization. The single-method interface is intentional —
// it exists only to constrain the type set, not as a behavioural abstraction.
type ExecutionDef interface { //NOSONAR: sealed-type discriminant, not a behavioural interface
	ExecType() string
}

// KeyValue is a generic key-value pair used for headers, env vars, etc.
type KeyValue struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// --- Shell execution ---

// ShellExecution runs a script on the host. Shell selects the interpreter
// (absolute path; empty falls back to /bin/sh) and WorkingDir, when set, is the
// resolved absolute directory the process runs in. Umask, when set, is the
// canonical octal file-creation mask applied in the child before the script.
// EnvBase selects what the child's environment starts from.
type ShellExecution struct {
	Script     string  `json:"script"`
	Shell      string  `json:"shell,omitempty"`
	WorkingDir string  `json:"workingDir,omitempty"`
	Umask      string  `json:"umask,omitempty"`
	EnvBase    EnvBase `json:"envBase,omitempty"`
}

func (e *ShellExecution) ExecType() string { return "shell" }

// --- Container execution ---

// DockerfileBlock is a user-editable Dockerfile instruction group.
type DockerfileBlock struct {
	Label      string `json:"label"`
	Dockerfile string `json:"dockerfile"`
	Enabled    bool   `json:"enabled"`
}

// VolumeMount maps a host path into the container.
type VolumeMount struct {
	Host      string `json:"host"`
	Container string `json:"container"`
	ReadOnly  bool   `json:"readonly"`
}

// PortMapping maps a host port to a container port.
type PortMapping struct {
	Host      int    `json:"host"`
	Container int    `json:"container"`
	Protocol  string `json:"protocol"`
}

// ContainerExecution runs a script inside a Docker container.
type ContainerExecution struct {
	Script     string            `json:"script"`
	BaseImage  string            `json:"baseImage"`
	Blocks     []DockerfileBlock `json:"blocks,omitempty"`
	Env        []KeyValue        `json:"env,omitempty"`
	Volumes    []VolumeMount     `json:"volumes,omitempty"`
	Ports      []PortMapping     `json:"ports,omitempty"`
	Dockerfile string            `json:"dockerfile,omitempty"`
}

func (e *ContainerExecution) ExecType() string { return "container" }

// BuildDockerfile generates a Dockerfile from the execution definition.
// If a raw Dockerfile is provided, it is returned as-is.
// Otherwise, one is assembled from the base image and enabled blocks.
func (e *ContainerExecution) BuildDockerfile() string {
	if e.Dockerfile != "" {
		return e.Dockerfile
	}

	var b strings.Builder
	b.WriteString("FROM ")
	b.WriteString(e.BaseImage)
	b.WriteByte('\n')

	for _, block := range e.Blocks {
		if !block.Enabled || block.Dockerfile == "" {
			continue
		}
		// The label is a comment: kept to one line, so a newline in it can't
		// start an instruction.
		b.WriteString("\n# ")
		b.WriteString(strings.Join(strings.Fields(block.Label), " "))
		b.WriteByte('\n')
		b.WriteString(block.Dockerfile)
		b.WriteByte('\n')
	}

	b.WriteString("\nCOPY script.sh /runwisp-script.sh\n")
	b.WriteString("RUN chmod +x /runwisp-script.sh\n")
	if strings.HasPrefix(e.ScriptFile(), "#!") {
		// The script names its interpreter (#!/bin/bash, #!/usr/bin/env
		// python3): exec it so the kernel honours that, as running the file
		// on any host would.
		b.WriteString("ENTRYPOINT [\"/runwisp-script.sh\"]\n")
	} else {
		// -e for the same reason the host shell backend passes it: a
		// multi-line script whose middle line fails must not exit 0 and be
		// recorded as a successful run. See executor.shellArgs.
		b.WriteString("ENTRYPOINT [\"/bin/sh\", \"-e\", \"/runwisp-script.sh\"]\n")
	}

	return b.String()
}

// ScriptFile is the script as written to the image: CRLF line endings become
// LF, since a shell reads the CR as part of each line (X=abc\r) and the
// kernel as part of the shebang's interpreter path.
func (e *ContainerExecution) ScriptFile() string {
	return strings.ReplaceAll(e.Script, "\r\n", "\n")
}

// --- HTTP execution ---

// HTTPBody describes the request body for HTTP executions.
type HTTPBody struct {
	Kind   string     `json:"kind"`
	JSON   string     `json:"json,omitempty"`
	Fields []KeyValue `json:"fields,omitempty"`
}

// HTTPExecution sends an HTTP request and treats the response as output.
type HTTPExecution struct {
	Method  string     `json:"method"`
	URL     string     `json:"url"`
	Headers []KeyValue `json:"headers,omitempty"`
	Body    *HTTPBody  `json:"body,omitempty"`
}

func (e *HTTPExecution) ExecType() string { return "http" }

// --- Config execution (resolved server-side; the daemon should not receive this in dispatch) ---

// ConfigExecution references a daemon-local task by name.
type ConfigExecution struct {
	TaskName string `json:"taskName"`
}

func (e *ConfigExecution) ExecType() string { return "config" }

// --- SDK execution ---

// SDKExecution runs the unit in the app connected over the daemon's local
// socket, which serves it under the unit's name, instead of a process RunWisp
// starts. It comes from a unit's `sdk` key only: it is absent from
// executionFactories, so the station peer can't dispatch into an app.
type SDKExecution struct{}

func (e *SDKExecution) ExecType() string { return "sdk" }

// --- Compose execution ---

// ComposeMode is how a compose-backed task is executed. Each value names the
// `docker compose` subcommand it turns into, so the TOML spelling and the
// runtime behaviour match: `run` starts a fresh managed container
// (`docker compose run`), `stack` brings the whole project up
// (`docker compose up`), `exec` runs inside an already-running container.
const (
	// ComposeModeRun starts a fresh RunWisp-managed container for the service
	// (`docker compose run --rm`). RunWisp names, labels, and reclaims it.
	ComposeModeRun   = "run"
	ComposeModeStack = "stack"
	// ComposeModeExec runs Command inside the service's *already running*
	// container (`docker compose exec`) instead of starting a new one. The
	// container is not ours: RunWisp neither creates, names, labels, nor
	// removes it, so the reclaim/cleanup paths that guard run mode are
	// deliberately skipped.
	ComposeModeExec = "exec"
)

// ComposePull controls the --pull flag passed to docker compose run.
const (
	ComposePullMissing = "missing"
	ComposePullAlways  = "always"
	ComposePullNever   = "never"
)

// ComposeExecution runs a service (or whole project) defined in a docker
// compose file. The backend shells out to `docker compose`; the daemon never
// parses the compose file at runtime — enumeration happens at config load.
type ComposeExecution struct {
	File        string   `json:"file"`
	ProjectName string   `json:"projectName"`
	Service     string   `json:"service,omitempty"` // empty when Mode == stack
	Mode        string   `json:"mode"`              // "run" | "stack" | "exec"
	Profiles    []string `json:"profiles,omitempty"`
	EnvFile     []string `json:"envFile,omitempty"`
	WorkingDir  string   `json:"workingDir,omitempty"`
	WithDeps    bool     `json:"withDeps,omitempty"`
	Pull        string   `json:"pull,omitempty"` // "missing" | "always" | "never"
	// ServicePorts makes a run-mode container publish the service's ports and
	// take its network aliases, as `docker compose up` would. Only the services
	// a [compose.*] block imports set it: they stand in for the running stack. A
	// scheduled job beside a running stack must not, or it would clash on host
	// ports and answer to the service's name.
	ServicePorts bool `json:"servicePorts,omitempty"`
	// Command is the script handed to the container's shell. Required when
	// Mode == exec (there is nothing to exec otherwise) and unused by the
	// other modes, which run the service's own compose-declared command.
	Command string `json:"command,omitempty"`
}

func (e *ComposeExecution) ExecType() string { return "compose" }

// --- JSON parsing ---

var executionFactories = map[string]func() ExecutionDef{
	"shell":     func() ExecutionDef { return &ShellExecution{} },
	"container": func() ExecutionDef { return &ContainerExecution{} },
	"http":      func() ExecutionDef { return &HTTPExecution{} },
	"config":    func() ExecutionDef { return &ConfigExecution{} },
	"compose":   func() ExecutionDef { return &ComposeExecution{} },
}

func ParseExecutionDef(data json.RawMessage) (ExecutionDef, error) {
	if len(data) == 0 || string(data) == "null" {
		return nil, errors.New("empty execution definition")
	}

	var envelope struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil, fmt.Errorf("failed to read execution type: %w", err)
	}

	factory, ok := executionFactories[envelope.Type]
	if !ok {
		return nil, fmt.Errorf("unsupported execution type: %q", envelope.Type)
	}

	def := factory()
	if err := json.Unmarshal(data, def); err != nil {
		return nil, fmt.Errorf("invalid %s execution: %w", envelope.Type, err)
	}
	if err := validateExecutionDef(def); err != nil {
		return nil, err
	}
	return def, nil
}

// validateExecutionDef enforces the shell-safety invariants the executor relies
// on for fields that are interpolated into a shell wrapper unquoted (umask) or
// used as the interpreter path (shell). Only ShellExecution carries these; other
// types have no equivalent unquoted surface.
func validateExecutionDef(def ExecutionDef) error {
	sh, ok := def.(*ShellExecution)
	if !ok {
		return nil
	}
	if sh.Umask != "" && !shellUmaskPattern.MatchString(sh.Umask) {
		return fmt.Errorf("invalid shell umask %q: must be 3 or 4 octal digits", sh.Umask)
	}
	if sh.Shell != "" && !filepath.IsAbs(sh.Shell) {
		return fmt.Errorf("invalid shell %q: must be an absolute path", sh.Shell)
	}
	return nil
}

// MarshalExecutionDef serializes an ExecutionDef to JSON, including the type discriminator.
func MarshalExecutionDef(def ExecutionDef) (json.RawMessage, error) {
	raw, err := json.Marshal(def)
	if err != nil {
		return nil, err
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("execution def did not marshal to a JSON object: %w", err)
	}
	obj["type"] = json.RawMessage(strconv.Quote(def.ExecType()))
	return json.Marshal(obj)
}
