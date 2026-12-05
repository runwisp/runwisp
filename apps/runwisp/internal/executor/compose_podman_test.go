// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package executor

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A Podman-only host has no docker CLI; the probe falls back to `podman
// compose` and notices when the provider behind it is podman-compose.
func TestComposeBackend_ProbeFallsBackToPodman(t *testing.T) {
	dir := t.TempDir()
	shim := filepath.Join(dir, "podman")
	require.NoError(t, os.WriteFile(shim, []byte("#!/bin/sh\necho 'podman-compose version 1.6.0'\n"), 0o755))
	t.Setenv("PATH", dir)

	b := NewComposeBackend("fp")
	require.True(t, b.available(context.Background()))
	assert.Equal(t, "podman", b.dockerCmd)
	assert.True(t, b.podmanCompose)
}

// podman-compose ignores `run --label`, crashes on a value-less `-e KEY` and
// rejects --pull and --use-aliases, so those reach `podman run` through
// --podman-run-args instead, with values still kept off argv.
func TestComposeBackend_BuildArgs_PodmanComposeRun(t *testing.T) {
	ce := &model.ComposeExecution{
		File: "./compose.yaml", ProjectName: "myapp", Service: "web",
		Mode: model.ComposeModeRun, Pull: model.ComposePullAlways, ServicePorts: true,
	}
	task := &model.Task{Name: "boxes web", Env: map[string]string{"LOG_LEVEL": "info"}}
	args := buildComposeArgs(ce, task, &model.Run{InstanceIndex: 2, ID: "r1"}, "fp", "myapp_web_2", true)

	assert.Equal(t, []string{"compose", "-f", "./compose.yaml", "-p", "myapp", "--podman-run-args",
		"--label 'com.runwisp.managed=true' --label 'com.runwisp.task=boxes web' --label 'com.runwisp.instance=2' " +
			"--label 'com.runwisp.instance-fp=fp' --label 'com.runwisp.run=r1' " +
			"--env 'LOG_LEVEL' --env 'RUNWISP_INSTANCE_INDEX' --pull 'always'",
		"run", "--rm", "-T", "--service-ports", "--no-deps", "--name", "myapp_web_2", "web"}, args)
}

func TestComposeBackend_BuildArgs_PodmanComposeStack(t *testing.T) {
	ce := &model.ComposeExecution{File: "./compose.yaml", Mode: model.ComposeModeStack}
	args := buildComposeArgs(ce, &model.Task{}, nil, "", "", true)
	assert.Equal(t, []string{"compose", "-f", "./compose.yaml", "up", "--abort-on-container-exit"}, args)
}
