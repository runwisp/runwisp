// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// execShim fakes the docker CLI for exec mode. `ps` prints ps. The run's exec
// waits until $dir/exited exists, then exits 143. The kill script's exec
// appends "<runID> <signal>" to $dir/signals and runs onSignal.
func execShim(t *testing.T, ps, onSignal string) string {
	t.Helper()
	dir := t.TempDir()
	installDockerShimScript(t, dir, "#!/bin/sh\n"+
		"d='"+dir+"'\n"+
		"if [ \"$1\" = compose ] && [ \"$2\" = version ]; then exit 0; fi\n"+
		"if [ \"$1\" = ps ]; then printf '%s' '"+ps+"'; exit 0; fi\n"+
		"case \"$*\" in *'/proc/[0-9]'*)\n"+
		"  for a; do prev=$last; last=$a; done\n"+
		"  echo \"$prev $last\" >> \"$d/signals\"\n"+
		"  sig=$last\n"+
		"  "+onSignal+"\n"+
		"  exit 0;;\n"+
		"esac\n"+
		"echo started\n"+
		"while [ ! -f \"$d/exited\" ]; do sleep 0.02; done\n"+
		"exit 143\n")
	return dir
}

type execResult struct {
	notices []string
	exit    int
}

// runExec starts an exec run, cancels ctx once it has printed, and collects
// its notices and exit code.
func runExec(t *testing.T, task *model.Task) execResult {
	t.Helper()
	ce := &model.ComposeExecution{File: "compose.yaml", ProjectName: "shop", Service: "app", Mode: model.ComposeModeExec, Command: "sleep 60"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	proc, err := (&ComposeBackend{dockerCmd: "docker"}).Start(ctx, task, &model.Run{ID: "run-1"}, ce)
	require.NoError(t, err)
	go drain(proc.Stderr)
	buf := make([]byte, 64)
	_, err = proc.Stdout.Read(buf)
	require.NoError(t, err)
	cancel()
	go drain(proc.Stdout)

	var res execResult
	for n := range proc.Notices {
		res.notices = append(res.notices, n)
	}
	res.exit, _ = proc.Wait()
	return res
}

func signalsSent(t *testing.T, dir string) string {
	t.Helper()
	data, _ := os.ReadFile(filepath.Join(dir, "signals"))
	return string(data)
}

func TestComposeExec_ContainerDown(t *testing.T) {
	file := filepath.Join(t.TempDir(), "compose.yaml")
	require.NoError(t, os.WriteFile(file, []byte("name: shop\nservices:\n  app:\n    image: alpine\n"), 0o644))
	execShim(t, "", "")
	ce := &model.ComposeExecution{File: file, Service: "app", Mode: model.ComposeModeExec, Command: "true"}

	_, err := (&ComposeBackend{dockerCmd: "docker"}).Start(context.Background(), &model.Task{}, &model.Run{}, ce)
	_, down := errors.AsType[*containerDownError](err)
	require.True(t, down, "got %v", err)
	assert.Contains(t, err.Error(), `No running "app" container in compose project "shop"`)
	assert.Contains(t, err.Error(), file)
}

// The stop signal reaches the command in the container; the client is left to
// exit with it, so its exit code is the command's.
func TestComposeExec_StopSignalsInContainer(t *testing.T) {
	dir := execShim(t, "abc\n", `touch "$d/exited"`)
	res := runExec(t, &model.Task{StopSignal: "SIGINT", GracefulStop: new(time.Second)})
	assert.Equal(t, "run-1 INT\n", signalsSent(t, dir))
	assert.Empty(t, res.notices)
	assert.Equal(t, 143, res.exit)
}

func TestComposeExec_StopEscalatesToKill(t *testing.T) {
	dir := execShim(t, "abc\n", `[ "$sig" = KILL ] && touch "$d/exited"`)
	res := runExec(t, &model.Task{GracefulStop: new(50 * time.Millisecond)})
	assert.Equal(t, "run-1 TERM\nrun-1 KILL\n", signalsSent(t, dir))
	assert.Empty(t, res.notices)
	assert.Equal(t, 143, res.exit)
}

// When the command can't be signalled, the run still ends and the log says it
// may still be running.
func TestComposeExec_StopThatCannotSignalSaysSo(t *testing.T) {
	execShim(t, "abc\n", `echo 'no sh here' >&2; exit 126`)
	res := runExec(t, &model.Task{GracefulStop: new(time.Second)})
	require.Len(t, res.notices, 1)
	assert.Contains(t, res.notices[0], "Could not send SIGTERM")
	assert.Contains(t, res.notices[0], "no sh here")
	assert.NotEqual(t, 0, res.exit)
}

func TestComposeExec_RunIDReachesTheContainer(t *testing.T) {
	ce := &model.ComposeExecution{Service: "app", Mode: model.ComposeModeExec, Command: "true"}
	args := strings.Join(composeArgs(t, ce, &model.Task{}, &model.Run{ID: "run-1"}, "", "", false), " ")
	assert.Contains(t, args, "-e "+runIDEnvKey+"=run-1 app")
}

func composeArgs(t *testing.T, ce *model.ComposeExecution, task *model.Task, run *model.Run, fingerprint, containerName string, podmanCompose bool) []string {
	t.Helper()
	args, err := buildComposeArgs(ce, task, run, fingerprint, containerName, podmanCompose)
	require.NoError(t, err)
	return args
}
