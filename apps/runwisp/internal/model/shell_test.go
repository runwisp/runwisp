// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package model

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestShellSupportsErrexit(t *testing.T) {
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"", true}, // empty falls back to /bin/sh
		{"/bin/sh", true},
		{"/bin/bash", true},
		{"/bin/dash", true},
		{"/usr/local/bin/dash", true},
		{"/nix/store/abc123-bash-5.2/bin/bash", true},
		{"/opt/homebrew/bin/zsh", true},
		{"/bin/busybox", true},
		{"/usr/bin/python3", false},
		{"/usr/bin/perl", false},
		{"/usr/bin/fish", false},
		{"/opt/node/bin/node", false},
		{"/usr/bin/bash5", false}, // exact basenames only, no suffix guessing
	} {
		assert.Equal(t, tc.want, ShellSupportsErrexit(tc.path), "shell %q", tc.path)
	}
}

// TestBuildDockerfile_ArmsErrexit pins the container backend to the same
// fail-fast contract as the host shell backend: a multi-line script whose
// middle line fails must not exit 0 and be recorded as a successful run.
func TestBuildDockerfile_ArmsErrexit(t *testing.T) {
	exec := &ContainerExecution{BaseImage: "alpine:3.22", Script: "echo hi"}

	dockerfile := exec.BuildDockerfile()

	assert.Contains(t, dockerfile, `ENTRYPOINT ["/bin/sh", "-e", "/runwisp-script.sh"]`)
}

// A script that names its interpreter runs under it (a #!/bin/bash script with
// arrays used to fail under /bin/sh), also when written with CRLF line endings.
func TestBuildDockerfile_HonoursShebang(t *testing.T) {
	exec := &ContainerExecution{BaseImage: "alpine:3.22", Script: "#!/bin/bash\r\na=(x y)\r\necho ${a[1]}\r\n"}

	assert.Contains(t, exec.BuildDockerfile(), `ENTRYPOINT ["/runwisp-script.sh"]`)
	assert.Equal(t, "#!/bin/bash\na=(x y)\necho ${a[1]}\n", exec.ScriptFile())
}

// A block's label becomes a one-line comment: a newline in it used to start
// a Dockerfile instruction of its own.
func TestBuildDockerfile_LabelStaysOneComment(t *testing.T) {
	exec := &ContainerExecution{BaseImage: "alpine:3.22", Blocks: []DockerfileBlock{
		{Label: "tools\r\nRUN touch /pwned", Dockerfile: "RUN true", Enabled: true},
	}}

	dockerfile := exec.BuildDockerfile()

	assert.Contains(t, dockerfile, "\n# tools RUN touch /pwned\nRUN true\n")
	assert.NotContains(t, dockerfile, "\nRUN touch")
}

// TestBuildDockerfile_RawDockerfileWins documents that an explicit Dockerfile
// is passed through untouched — including its ENTRYPOINT, so the errexit
// default above is ours to set only when we generate the file.
func TestBuildDockerfile_RawDockerfileWins(t *testing.T) {
	exec := &ContainerExecution{Dockerfile: "FROM scratch\n", BaseImage: "ignored"}

	assert.Equal(t, "FROM scratch\n", exec.BuildDockerfile())
}

// A container run's timeout starts with its container, which the container
// backend arms; the run's own ctx carries no deadline through the build.
func TestWithTimeout_ContainerDefersToBackend(t *testing.T) {
	timeout := time.Minute
	shell := &Task{Run: "true", Timeout: &timeout}
	ctr := &Task{Timeout: &timeout, ExecutionDef: &ContainerExecution{BaseImage: "alpine"}}

	ctx, cancel := shell.WithTimeout(context.Background())
	defer cancel()
	_, hasDeadline := ctx.Deadline()
	assert.True(t, hasDeadline)

	ctx, cancel = ctr.WithTimeout(context.Background())
	defer cancel()
	_, hasDeadline = ctx.Deadline()
	assert.False(t, hasDeadline)
}
