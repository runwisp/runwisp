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

func TestComposeLimitsFile(t *testing.T) {
	both := &model.Task{MaxMemory: new(int64(64 << 20)), MaxCPUs: new(0.5)}
	assert.JSONEq(t, `{"services":{"web":{"mem_limit":"67108864","memswap_limit":"67108864","cpus":0.5,
		"deploy":{"resources":{"limits":{"memory":"67108864","cpus":"0.5"}}}}}}`, string(composeLimitsFile("web", both, false)))
	assert.JSONEq(t, `{"services":{"web":{"restart":"no","deploy":{"resources":{"limits":{"memory":"67108864","cpus":"0.5"}}}}}}`,
		string(composeLimitsFile("web", both, true)))
	assert.JSONEq(t, `{"services":{"web":{"cpus":2,"deploy":{"resources":{"limits":{"cpus":"2"}}}}}}`,
		string(composeLimitsFile("web", &model.Task{MaxCPUs: new(2.0)}, false)), "the file's memory limit stays")
	assert.Nil(t, composeLimitsFile("web", &model.Task{MaxMemory: new(int64(0)), MaxCPUs: new(0.0)}, false))
}

func TestComposeBackend_BuildArgs_PodmanComposeLimits(t *testing.T) {
	ce := &model.ComposeExecution{File: "./compose.yaml", Service: "web", Mode: model.ComposeModeRun}
	args := composeArgs(t, ce, &model.Task{MaxMemory: new(int64(64 << 20))}, &model.Run{ID: "r1"}, "fp", "web_0", true)
	assert.Equal(t, []string{"compose", "-f", "./compose.yaml", "-f", "-", "--podman-run-args"}, args[:6])
	assert.Contains(t, args[6], "--memory-swap 67108864")
	assert.NotContains(t, args, "--rm")
}

func TestComposeBackend_OutOfMemory(t *testing.T) {
	for state, want := range map[string]model.EndReason{
		"true 137":  model.ReasonOutOfMemory,
		"true 0":    "", // a child was killed, the service coped
		"false 137": "",
	} {
		dir := t.TempDir()
		log, stdin, file := filepath.Join(dir, "calls.log"), filepath.Join(dir, "stdin"), filepath.Join(dir, "compose.yaml")
		installDockerShimScript(t, dir, `#!/bin/sh
echo "$@" >> '`+log+`'
case "$1 $2" in
"compose version") echo v2 ;;
"compose -f") cat > '`+stdin+`'; exit 137 ;;
"ps "*) echo abc ;;
"inspect "*) echo '`+state+`' ;;
esac
`)
		b := &ComposeBackend{dockerCmd: "docker", fingerprint: "fp"}
		ce := &model.ComposeExecution{File: file, Service: "web", Mode: model.ComposeModeRun}
		proc, err := b.Start(context.Background(), &model.Task{Name: "t", MaxMemory: new(int64(64 << 20))}, &model.Run{ID: "r1"}, ce)
		require.NoError(t, err)
		go drain(proc.Stdout)
		go drain(proc.Stderr)
		_, _ = proc.Wait()
		proc.Cleanup()
		assert.Equal(t, want, proc.EndReason(), state)

		calls := readDockerCalls(t, log)
		assert.Contains(t, calls, "compose -f "+file+" -f - run --no-deps", "without --rm, or the reason would be gone")
		assert.Contains(t, calls, "rm -f -v abc")
		sent, err := os.ReadFile(stdin)
		require.NoError(t, err)
		assert.Contains(t, string(sent), `"mem_limit":"67108864"`)
	}
}
