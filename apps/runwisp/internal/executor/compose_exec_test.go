// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"github.com/oklog/ulid/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// fakeEngine plays a Docker engine for exec mode: one compose project's
// containers, and one exec'd command that runs until it prints and exits on
// its own, or until the kill script sends it a signal it doesn't ignore.
type fakeEngine struct {
	mu sync.Mutex
	// labels of the containers inspect can find, by reference.
	self map[string]map[string]string
	// running containers of the project and service the test targets.
	containers []container.Summary
	listed     client.Filters

	// The exec'd command: what it prints, its exit code when it exits on
	// its own (hold keeps it running until signalled), and the signals it
	// ignores.
	output string
	exit   int
	hold   bool
	ignore map[string]bool
	// killErr fails every kill-script exec.
	killErr error

	creates  []client.ExecCreateOptions
	targets  []string // container of each exec, in creates order
	signals  []string
	execs    map[string]*fakeExecProc
	nextExec int
}

type fakeExecProc struct {
	main     bool
	w        *io.PipeWriter
	exitCode int
	running  bool
}

func (f *fakeEngine) ContainerList(_ context.Context, opts client.ContainerListOptions) (client.ContainerListResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listed = opts.Filters
	return client.ContainerListResult{Items: f.containers}, nil
}

func (f *fakeEngine) ContainerInspect(_ context.Context, ref string, _ client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
	labels, ok := f.self[ref]
	if !ok {
		return client.ContainerInspectResult{}, errors.New("no such container")
	}
	return client.ContainerInspectResult{Container: container.InspectResponse{Config: &container.Config{Labels: labels}}}, nil
}

func (f *fakeEngine) ExecCreate(_ context.Context, containerID string, opts client.ExecCreateOptions) (client.ExecCreateResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.execs == nil {
		f.execs = map[string]*fakeExecProc{}
	}
	f.nextExec++
	id := "exec-" + strconv.Itoa(f.nextExec)
	f.creates = append(f.creates, opts)
	f.targets = append(f.targets, containerID)
	f.execs[id] = &fakeExecProc{main: len(opts.Cmd) < 3 || opts.Cmd[2] != killScript, running: true}
	return client.ExecCreateResult{ID: id}, nil
}

func (f *fakeEngine) ExecAttach(_ context.Context, id string, _ client.ExecAttachOptions) (client.ExecAttachResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	proc := f.execs[id]
	opts := f.creates[len(f.creates)-1]
	if !proc.main {
		if f.killErr != nil {
			proc.running, proc.exitCode = false, 1
			return hijacked(bytes.NewReader(stderrFrame(f.killErr.Error()))), nil
		}
		sig := opts.Cmd[len(opts.Cmd)-1]
		f.signals = append(f.signals, sig)
		proc.running = false
		if !f.ignore[sig] {
			f.endMain(128 + int(signalFromName("SIG"+sig)))
		}
		return hijacked(bytes.NewReader(dockerStdoutFrame("1\n"))), nil
	}
	r, w := io.Pipe()
	proc.w = w
	go func() {
		_, _ = w.Write(dockerStdoutFrame(f.output))
		if !f.hold {
			f.mu.Lock()
			f.endMain(f.exit)
			f.mu.Unlock()
		}
	}()
	return hijacked(r), nil
}

// endMain makes the exec'd command exit with code. Called with f.mu held.
func (f *fakeEngine) endMain(code int) {
	for _, p := range f.execs {
		if p.main && p.running {
			p.running, p.exitCode = false, code
			p.w.Close()
		}
	}
}

func (f *fakeEngine) ExecInspect(_ context.Context, id string, _ client.ExecInspectOptions) (client.ExecInspectResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.execs[id]
	return client.ExecInspectResult{ID: id, Running: p.running, ExitCode: p.exitCode}, nil
}

func (f *fakeEngine) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.signals)
}

// closingConn is a hijacked connection whose Close ends the reader, like a
// real socket, so closeAttach can cut a stream that never ends by itself.
type closingConn struct {
	mockConn
	closer io.Closer
}

func (c *closingConn) Close() error { return c.closer.Close() }

func hijacked(r io.Reader) client.ExecAttachResult {
	conn := &closingConn{mockConn: mockConn{Reader: r}, closer: io.NopCloser(nil)}
	if c, ok := r.(io.Closer); ok {
		conn.closer = c
	}
	return client.ExecAttachResult{HijackedResponse: client.NewHijackedResponse(conn, "")}
}

// stderrFrame is dockerStdoutFrame for the stderr stream.
func stderrFrame(payload string) []byte {
	frame := dockerStdoutFrame(payload)
	frame[0] = 2
	return frame
}

func appContainer(id, number string) container.Summary {
	return container.Summary{ID: id, Names: []string{"/shop-app-" + number}, Labels: map[string]string{composeNumberLabel: number}}
}

func newExecBackend(f *fakeEngine) *ComposeBackend {
	return &ComposeBackend{
		connect:  func(context.Context) (execClient, error) { return f, nil },
		selfRefs: func() []string { return []string{"unknown", "self"} },
	}
}

func ownProjectEngine() *fakeEngine {
	return &fakeEngine{
		self:       map[string]map[string]string{"self": {composeProjectLabel: "shop"}},
		containers: []container.Summary{appContainer("c2", "2"), appContainer("c1", "1")},
	}
}

// runExec starts an exec run of `php artisan schedule:run` in service app and
// returns its process, with the output drained in the background: stdout reads
// it once the stream has ended.
func runExec(t *testing.T, ctx context.Context, b *ComposeBackend, task *model.Task) (*Process, func() string) {
	t.Helper()
	ce := &model.ComposeExecution{Service: "app", Mode: model.ComposeModeExec, Command: "php artisan schedule:run"}
	proc, err := b.Start(ctx, task, &model.Run{ID: "run-1"}, ce)
	require.NoError(t, err)
	out := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(proc.Stdout)
		out <- string(b)
	}()
	go drain(proc.Stderr)
	return proc, func() string { return <-out }
}

// notices drains proc.Notices; it returns once the backend closes it.
func notices(proc *Process) []string {
	var got []string
	for n := range proc.Notices {
		got = append(got, n)
	}
	return got
}

// A unit with only compose_service runs in the first replica of the service in
// RunWisp's own project, through the API: no docker CLI involved.
func TestComposeExec_RunsInOwnProjectServiceContainer(t *testing.T) {
	f := ownProjectEngine()
	f.output = "hello\n"
	b := newExecBackend(f)
	task := &model.Task{Name: "schedule", Env: map[string]string{"LOG_LEVEL": "info"}}

	proc, out := runExec(t, context.Background(), b, task)
	assert.Empty(t, notices(proc))
	code, err := proc.Wait()
	require.NoError(t, err)
	assert.Equal(t, 0, code)
	assert.Equal(t, "hello\n", out())

	assert.Equal(t, "shop", b.selfProject, "a found project is cached")
	assert.True(t, f.listed["label"][composeProjectLabel+"=shop"])
	assert.True(t, f.listed["label"][composeServiceLabel+"=app"])
	assert.True(t, f.listed["status"]["running"])
	require.Len(t, f.creates, 1)
	created := f.creates[0]
	assert.Equal(t, []string{"/bin/sh", "-e", "-c", "php artisan schedule:run"}, created.Cmd)
	assert.False(t, created.TTY, "a TTY would fold stderr into stdout")
	assert.Subset(t, created.Env, []string{"LOG_LEVEL=info", "RUNWISP_INSTANCE_INDEX=0", "RUNWISP_RUN_ID=run-1"})
}

func TestComposeExec_SkipsOneOffContainers(t *testing.T) {
	f := ownProjectEngine()
	oneOff := appContainer("run-c", "1")
	oneOff.Labels[composeOneoffLabel] = "True"
	f.containers = []container.Summary{oneOff, appContainer("c2", "2")}
	b := newExecBackend(f)

	proc, _ := runExec(t, context.Background(), b, &model.Task{Name: "schedule"})
	_, err := proc.Wait()
	require.NoError(t, err)
	assert.Equal(t, []string{"c2"}, f.targets, "a `compose run` container is never the target")
}

func TestComposeExec_ProjectFromComposeFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "compose.yaml")
	require.NoError(t, os.WriteFile(file, []byte("name: shop\nservices:\n  app:\n    image: alpine\n"), 0o644))
	f := &fakeEngine{}
	b := newExecBackend(f)

	_, err := b.Start(context.Background(), &model.Task{Name: "schedule"}, &model.Run{ID: "run-1"},
		&model.ComposeExecution{File: file, Service: "app", Mode: model.ComposeModeExec, Command: "true"})

	var down *containerDownError
	require.ErrorAs(t, err, &down)
	assert.Contains(t, err.Error(), `No running "app" container in compose project "shop" (from `+file+`)`)
	assert.True(t, f.listed["label"][composeProjectLabel+"=shop"])
}

func TestComposeExec_ContainerDown(t *testing.T) {
	f := ownProjectEngine()
	f.containers = nil
	_, err := newExecBackend(f).Start(context.Background(), &model.Task{}, &model.Run{ID: "run-1"},
		&model.ComposeExecution{Service: "app", Mode: model.ComposeModeExec, Command: "true"})

	var down *containerDownError
	require.ErrorAs(t, err, &down)
	assert.Contains(t, err.Error(), `No running "app" container in compose project "shop", the project RunWisp's own container belongs to`)
}

func TestComposeExec_OwnProjectNotFound(t *testing.T) {
	f := &fakeEngine{}
	b := newExecBackend(f)
	_, err := b.Start(context.Background(), &model.Task{}, &model.Run{},
		&model.ComposeExecution{Service: "app", Mode: model.ComposeModeExec, Command: "true"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), composeProjectLabel)
	assert.Empty(t, b.selfProject, "a failed lookup is not cached")
}

// The bug this backend fixes: a stop or timeout used to kill only the
// `docker compose exec` client, and the command kept running in the container.
func TestComposeExec_StopSignalsTheCommandInsideTheContainer(t *testing.T) {
	f := ownProjectEngine()
	f.hold = true
	ctx, cancel := context.WithCancel(context.Background())
	proc, _ := runExec(t, ctx, newExecBackend(f), &model.Task{GracefulStop: new(time.Second)})

	cancel()
	assert.Empty(t, notices(proc))
	code, err := proc.Wait()
	require.NoError(t, err)
	assert.Equal(t, 143, code)
	assert.Equal(t, []string{"TERM"}, f.sent())
}

func TestComposeExec_StopUsesStopSignal(t *testing.T) {
	f := ownProjectEngine()
	f.hold = true
	ctx, cancel := context.WithCancel(context.Background())
	proc, _ := runExec(t, ctx, newExecBackend(f), &model.Task{StopSignal: "SIGINT", GracefulStop: new(time.Second)})

	cancel()
	notices(proc)
	_, _ = proc.Wait()
	assert.Equal(t, []string{"INT"}, f.sent())
}

func TestComposeExec_StopEscalatesToKillAfterGracefulStop(t *testing.T) {
	f := ownProjectEngine()
	f.hold = true
	f.ignore = map[string]bool{"TERM": true}
	ctx, cancel := context.WithCancel(context.Background())
	proc, _ := runExec(t, ctx, newExecBackend(f), &model.Task{GracefulStop: new(10 * time.Millisecond)})

	cancel()
	assert.Empty(t, notices(proc))
	code, _ := proc.Wait()
	assert.Equal(t, 137, code)
	assert.Equal(t, []string{"TERM", "KILL"}, f.sent())
}

func TestComposeExec_StopThatCannotSignalSaysSoAndEndsTheRun(t *testing.T) {
	f := ownProjectEngine()
	f.hold = true
	f.killErr = errors.New("sh: tr: not found")
	ctx, cancel := context.WithCancel(context.Background())
	proc, _ := runExec(t, ctx, newExecBackend(f), &model.Task{})

	cancel()
	got := notices(proc)
	require.Len(t, got, 1)
	assert.Contains(t, got[0], "Could not send SIGTERM to the command in container shop-app-1")
	assert.Contains(t, got[0], "tr: not found")
	assert.Contains(t, got[0], "may still be running")
	_, _ = proc.Wait()
}

func TestComposeExec_StopsFollowingACommandThatSurvivesKill(t *testing.T) {
	orig := containerCleanupTimeout
	containerCleanupTimeout = 20 * time.Millisecond
	t.Cleanup(func() { containerCleanupTimeout = orig })

	f := ownProjectEngine()
	f.hold = true
	f.ignore = map[string]bool{"TERM": true, "KILL": true}
	ctx, cancel := context.WithCancel(context.Background())
	proc, _ := runExec(t, ctx, newExecBackend(f), &model.Task{GracefulStop: new(time.Millisecond)})

	cancel()
	got := notices(proc)
	require.Len(t, got, 1)
	assert.Contains(t, got[0], "did not exit after SIGKILL")
	_, _ = proc.Wait()
}

func TestComposeExec_ForceKill(t *testing.T) {
	f := ownProjectEngine()
	f.hold = true
	proc, _ := runExec(t, context.Background(), newExecBackend(f), &model.Task{})

	proc.ForceKill()
	notices(proc)
	code, _ := proc.Wait()
	assert.Equal(t, 137, code)
	assert.Equal(t, []string{"KILL"}, f.sent())
}

// The executor records a start that found no running container as its own
// end reason, so `failures = ["-container_down"]` can keep a deploy window
// from paging.
func TestExecuteRecordsContainerDown(t *testing.T) {
	f := ownProjectEngine()
	f.containers = nil
	exec := New(Options{LogDir: t.TempDir(), EventBus: events.NewEventBus(), Compose: newExecBackend(f), HasLocalTasks: true})
	task := &model.Task{Name: "schedule", ExecutionDef: &model.ComposeExecution{Service: "app", Mode: model.ComposeModeExec, Command: "true"}}

	result := exec.Execute(context.Background(), task, &model.Run{ID: ulid.Make().String(), Status: model.PhaseRunning})

	assert.Equal(t, model.ReasonContainerDown, result.EndReason())
	assert.True(t, task.IsFailureReason(model.ReasonContainerDown, -1, false), "a failure by default")
}

// killScript runs for real against this machine's /proc: it must signal every
// process carrying the run's marker, children included, and nothing else.
func TestKillScriptSignalsOnlyTheRunsProcesses(t *testing.T) {
	if _, err := os.Stat("/proc/self/environ"); err != nil {
		t.Skip("needs /proc")
	}
	start := func(env string) *exec.Cmd {
		// A parent shell with a child, so the marker has to reach the tree.
		cmd := exec.Command("/bin/sh", "-c", "sleep 30 & wait")
		cmd.Env = append(os.Environ(), env)
		require.NoError(t, cmd.Start())
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		return cmd
	}
	ours := start(runIDEnvKey + "=run-a")
	other := start(runIDEnvKey + "=run-ab")
	time.Sleep(100 * time.Millisecond) // let the shells fork their sleeps

	out, err := exec.Command("/bin/sh", "-c", killScript, "sh", "run-a", "TERM").Output()
	require.NoError(t, err)
	assert.Equal(t, "2", strings.TrimSpace(string(out)), "the shell and its sleep")

	waitErr := ours.Wait()
	var exitErr *exec.ExitError
	require.ErrorAs(t, waitErr, &exitErr)
	assert.Equal(t, syscall.SIGTERM, exitErr.Sys().(syscall.WaitStatus).Signal())
	assert.NoError(t, other.Process.Signal(syscall.Signal(0)), "a run whose ID merely starts the same is untouched")
}

func TestSignalName(t *testing.T) {
	for in, want := range map[string]string{"": "", "SIGINT": "INT", "term": "TERM", "bogus": ""} {
		assert.Equal(t, want, signalName(in), fmt.Sprintf("%q", in))
	}
}
