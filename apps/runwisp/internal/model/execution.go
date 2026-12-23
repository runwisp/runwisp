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

// shellUmaskPattern mirrors config.umaskPattern for station dispatch, whose JSON
// skips config validation and whose umask reaches a shell wrapper unquoted
// (executor.wrapScriptUmask).
var shellUmaskPattern = regexp.MustCompile(`^[0-7]{3,4}$`)

// ExecutionDef is a sealed union; ExecType() is its JSON discriminator.
type ExecutionDef interface { //NOSONAR: sealed-type discriminant, not a behavioural interface
	ExecType() string
}

type KeyValue struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// ShellExecution runs a script on the host. An empty Shell means /bin/sh,
// WorkingDir is absolute, and Umask is octal.
type ShellExecution struct {
	Script     string  `json:"script"`
	Shell      string  `json:"shell,omitempty"`
	WorkingDir string  `json:"workingDir,omitempty"`
	Umask      string  `json:"umask,omitempty"`
	EnvBase    EnvBase `json:"envBase,omitempty"`
}

func (e *ShellExecution) ExecType() string { return "shell" }

type DockerfileBlock struct {
	Label      string `json:"label"`
	Dockerfile string `json:"dockerfile"`
	Enabled    bool   `json:"enabled"`
}

type VolumeMount struct {
	Host      string `json:"host"`
	Container string `json:"container"`
	ReadOnly  bool   `json:"readonly"`
}

type PortMapping struct {
	Host      int    `json:"host"`
	Container int    `json:"container"`
	Protocol  string `json:"protocol"`
}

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

// BuildDockerfile returns the raw Dockerfile if there is one, else one made from
// the base image and the enabled blocks.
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
		// On one line, so a newline in the label can't start an instruction.
		b.WriteString("\n# ")
		b.WriteString(strings.Join(strings.Fields(block.Label), " "))
		b.WriteByte('\n')
		b.WriteString(block.Dockerfile)
		b.WriteByte('\n')
	}

	b.WriteString("\nCOPY script.sh /runwisp-script.sh\n")
	b.WriteString("RUN chmod +x /runwisp-script.sh\n")
	if strings.HasPrefix(e.ScriptFile(), "#!") {
		// The script has a #! line: exec it so the kernel honours that.
		b.WriteString("ENTRYPOINT [\"/runwisp-script.sh\"]\n")
	} else {
		// -e as on the host: a script whose middle line fails must not
		// count as a success. See executor.shellArgs.
		b.WriteString("ENTRYPOINT [\"/bin/sh\", \"-e\", \"/runwisp-script.sh\"]\n")
	}

	return b.String()
}

// ScriptFile is the script for the image, with CRLF turned into LF: a shell
// would read the CR as part of the line, the kernel as part of the #! path.
func (e *ContainerExecution) ScriptFile() string {
	return strings.ReplaceAll(e.Script, "\r\n", "\n")
}

type HTTPBody struct {
	Kind   string     `json:"kind"`
	JSON   string     `json:"json,omitempty"`
	Fields []KeyValue `json:"fields,omitempty"`
}

type HTTPExecution struct {
	Method  string     `json:"method"`
	URL     string     `json:"url"`
	Headers []KeyValue `json:"headers,omitempty"`
	Body    *HTTPBody  `json:"body,omitempty"`
}

func (e *HTTPExecution) ExecType() string { return "http" }

// ConfigExecution references a daemon-local task by name. The station resolves
// it, so a dispatch should not carry one.
type ConfigExecution struct {
	TaskName string `json:"taskName"`
}

func (e *ConfigExecution) ExecType() string { return "config" }

// SDKExecution runs the unit in the app connected over the local socket. It
// comes only from the `sdk` key: it is absent from executionFactories, so the
// station can't dispatch into an app.
type SDKExecution struct{}

func (e *SDKExecution) ExecType() string { return "sdk" }

// ComposeMode names the `docker compose` subcommand a compose task turns into.
const (
	ComposeModeRun   = "run"
	ComposeModeStack = "stack"
	// ComposeModeExec runs Command in the service's already running container.
	// That container isn't ours, so cleanup must never remove it.
	ComposeModeExec = "exec"
)

const (
	ComposePullMissing = "missing"
	ComposePullAlways  = "always"
	ComposePullNever   = "never"
)

// ComposeExecution runs a service, or the whole project, of a compose file
// through `docker compose`. The file is only parsed at config load.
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
	// ServicePorts publishes the service's ports and network aliases in run mode.
	// Only services a [compose.*] block imports set it. A scheduled job beside a
	// running stack must not: it would clash on ports and answer to the
	// service's name.
	ServicePorts bool `json:"servicePorts,omitempty"`
	// Command is the script for the container's shell: required in exec mode,
	// unused in the others.
	Command string `json:"command,omitempty"`
}

func (e *ComposeExecution) ExecType() string { return "compose" }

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

// validateExecutionDef checks what the executor puts into a shell wrapper
// unquoted (umask) or runs as the interpreter (shell).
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
