// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"context"
	"errors"
	"math"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func durPtr(d time.Duration) *time.Duration { return &d }

// captureLogPath returns a function that, after Execute completes, yields the
// log path published on the run.updated event envelope. The executor no
// longer stamps LogPath on the Run row; tests read it off the event payload.
func captureLogPath(eb *events.Bus) func() string {
	var (
		mu      sync.Mutex
		logPath string
	)
	eb.Subscribe(events.EventRunUpdated, func(e events.Event) {
		re, ok := e.Data.(events.RunEvent)
		if !ok || re.LogPath == "" {
			return
		}
		mu.Lock()
		logPath = re.LogPath
		mu.Unlock()
	})
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return logPath
	}
}

func TestExecuteSuccess(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "executor-test")
	require.NoError(t, err)
	defer os.RemoveAll(tmpDir)

	eb := events.NewEventBus()
	exec := New(Options{LogDir: tmpDir, EventBus: eb, StationDispatchEnabled: true, HasLocalTasks: true})
	getLogPath := captureLogPath(eb)

	task := &model.Task{
		Name: "test-task",
		Run:  "echo 'hello world'",
	}
	run := &model.Run{
		ID:     ulid.Make().String(),
		Status: model.PhaseRunning,
	}

	result := exec.Execute(context.Background(), task, run)
	assert.Equal(t, 0, result.ExitCode)
	assert.NoError(t, result.Error)

	// Check log file
	logContent, err := os.ReadFile(getLogPath())
	require.NoError(t, err)
	assert.Contains(t, string(logContent), "hello world")
}

func TestExecuteFailure(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "executor-test")
	require.NoError(t, err)
	defer os.RemoveAll(tmpDir)

	eb := events.NewEventBus()
	exec := New(Options{LogDir: tmpDir, EventBus: eb, StationDispatchEnabled: true, HasLocalTasks: true})

	task := &model.Task{
		Name: "fail-task",
		Run:  "exit 1",
	}
	run := &model.Run{
		ID:     ulid.Make().String(),
		Status: model.PhaseRunning,
	}

	result := exec.Execute(context.Background(), task, run)
	assert.Equal(t, 1, result.ExitCode)
}

// The result names the run's log file, so the terminal event the run manager
// publishes from it lets notifications quote the output tail.
func TestExecuteResultCarriesLogPath(t *testing.T) {
	tmpDir := t.TempDir()
	eb := events.NewEventBus()
	exec := New(Options{LogDir: tmpDir, EventBus: eb, StationDispatchEnabled: true, HasLocalTasks: true})
	getLogPath := captureLogPath(eb)

	run := &model.Run{ID: ulid.Make().String(), Status: model.PhaseRunning}
	result := exec.Execute(context.Background(), &model.Task{Name: "fail-task", Run: "echo boom; exit 1"}, run)

	require.NotEmpty(t, getLogPath())
	assert.Equal(t, getLogPath(), result.LogPath)
}

// An exit-0 run whose output matches a `failures` output pattern ends failed,
// with a system line in its log explaining why; a non-matching run succeeds.
func TestExecuteOutputPatternFailsExitZero(t *testing.T) {
	spec, err := model.ParseFailures([]string{"+output:(?i)error"})
	require.NoError(t, err)
	failures := spec.Resolve(model.DefaultFailures())

	for _, tc := range []struct {
		script string
		want   model.EndReason
	}{
		{"echo ok; echo 'Error: disk full' >&2; exit 0", model.ReasonFailed},
		{"echo all good", model.ReasonSuccess},
	} {
		t.Run(tc.script, func(t *testing.T) {
			eb := events.NewEventBus()
			exec := New(Options{LogDir: t.TempDir(), EventBus: eb, StationDispatchEnabled: true, HasLocalTasks: true})
			getLogPath := captureLogPath(eb)

			task := &model.Task{Name: "grep-task", Run: tc.script, Failures: failures}
			run := &model.Run{ID: ulid.Make().String(), Status: model.PhaseRunning}

			result := exec.Execute(context.Background(), task, run)
			assert.Equal(t, 0, result.ExitCode)
			assert.Equal(t, tc.want, result.EndReason())

			logContent, err := os.ReadFile(getLogPath())
			require.NoError(t, err)
			hasNote := strings.Contains(string(logContent), "Output matched failures pattern")
			assert.Equal(t, tc.want == model.ReasonFailed, hasNote)
		})
	}
}

func TestExecuteTimeout(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "executor-test")
	require.NoError(t, err)
	defer os.RemoveAll(tmpDir)

	eb := events.NewEventBus()
	exec := New(Options{LogDir: tmpDir, EventBus: eb, StationDispatchEnabled: true, HasLocalTasks: true})

	task := &model.Task{
		Name: "sleep-task",
		Run:  "sleep 2",
	}
	run := &model.Run{
		ID:     ulid.Make().String(),
		Status: model.PhaseRunning,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	result := exec.Execute(ctx, task, run)
	assert.NotEqual(t, 0, result.ExitCode) // Should be killed
}

// TestExecuteReturnsWhenBackgroundedChildEscapesProcessGroup is the bug-first
// regression for the WaitDelay/hang-risk finding: a task that backgrounds a
// child via `setsid` (a new session, hence a new process group) leaves that
// child holding the run's stdout/stderr pipes open long after the tracked
// shell process itself has exited. Before the fix, RoutingExecutor.Execute
// drains those pipes to EOF *before* calling Process.Wait, and nothing ever
// closed them, so Execute (and the daemon's shutdown drain, which waits on
// the same call) hung forever — signalling -pgid on stop/timeout never
// reaches a process that escaped the group. The fix force-closes the pipes a
// bounded time after the stop ladder fires, if the run still hasn't been
// reaped by then. stdioCloseGrace is shrunk here so the test doesn't have to
// wait out the real (10s) production delay.
func TestExecuteReturnsWhenBackgroundedChildEscapesProcessGroup(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid not available on this host")
	}

	origGrace := stdioCloseGrace
	stdioCloseGrace = 200 * time.Millisecond
	t.Cleanup(func() { stdioCloseGrace = origGrace })

	tmpDir := t.TempDir()
	eb := events.NewEventBus()
	e := New(Options{LogDir: tmpDir, EventBus: eb, StationDispatchEnabled: true, HasLocalTasks: true})

	// setsid detaches `sleep 30` into a new session/process group, still
	// inheriting the shell's stdout/stderr fds, then the shell itself exits.
	// The backgrounded sleep is never signalled by a -pgid kill, so only the
	// stdio-close backstop can unblock the executor's stream read.
	task := &model.Task{
		Name: "escaped-child",
		Run:  "setsid sleep 30 >&1 2>&2 < /dev/null &\nexit 0\n",
	}
	run := &model.Run{ID: ulid.Make().String(), Status: model.PhaseRunning}

	// A short ctx timeout stands in for an operator stop or a task timeout —
	// either way, it's what starts the stop ladder that arms the backstop.
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	resultCh := make(chan *ExecuteResult, 1)
	go func() { resultCh <- e.Execute(ctx, task, run) }()

	select {
	case result := <-resultCh:
		require.NotNil(t, result)
	case <-time.After(5 * time.Second):
		t.Fatal("Execute must return within a bounded time even when a backgrounded child keeps stdout/stderr open past the tracked process's own exit")
	}
}

func TestExecuteStderr(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "executor-test")
	require.NoError(t, err)
	defer os.RemoveAll(tmpDir)

	eb := events.NewEventBus()
	exec := New(Options{LogDir: tmpDir, EventBus: eb, StationDispatchEnabled: true, HasLocalTasks: true})
	getLogPath := captureLogPath(eb)

	task := &model.Task{
		Name: "stderr-task",
		Run:  "echo 'error message' >&2",
	}
	run := &model.Run{
		ID:     ulid.Make().String(),
		Status: model.PhaseRunning,
	}

	result := exec.Execute(context.Background(), task, run)
	assert.Equal(t, 0, result.ExitCode)

	logContent, err := os.ReadFile(getLogPath())
	require.NoError(t, err)
	assert.Contains(t, string(logContent), "error message")
	assert.Contains(t, string(logContent), "[ERR]")
}

func TestExecuteEvents(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "executor-test")
	require.NoError(t, err)
	defer os.RemoveAll(tmpDir)

	eb := events.NewEventBus()
	exec := New(Options{LogDir: tmpDir, EventBus: eb, StationDispatchEnabled: true, HasLocalTasks: true})

	var receivedLogs strings.Builder
	var mu sync.Mutex
	unsub := eb.Subscribe(events.EventLogLine, func(e events.Event) {
		if logEvent, ok := e.Data.(events.LogLineEvent); ok {
			mu.Lock()
			receivedLogs.WriteString(logEvent.Text)
			receivedLogs.WriteString("\n")
			mu.Unlock()
		}
	})
	defer unsub()

	task := &model.Task{
		Name: "event-task",
		Run:  "echo 'line 1'\necho 'line 2'",
	}
	run := &model.Run{
		ID:     ulid.Make().String(),
		Status: model.PhaseRunning,
	}

	exec.Execute(context.Background(), task, run)

	// Wait a bit for async events
	time.Sleep(500 * time.Millisecond)

	mu.Lock()
	logs := receivedLogs.String()
	mu.Unlock()

	assert.Contains(t, logs, "line 1")
	assert.Contains(t, logs, "line 2")
}

func TestRunUpdateCallback(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "executor-test")
	require.NoError(t, err)
	defer os.RemoveAll(tmpDir)

	eb := events.NewEventBus()
	called := false
	exec := newTestExecutor(t, Options{
		LogDir:                 tmpDir,
		EventBus:               eb,
		StationDispatchEnabled: true,
		HasLocalTasks:          true,
	})
	exec.SetRunUpdateCallback(func(r *model.Run) {
		called = true
	})
	getLogPath := captureLogPath(eb)

	task := &model.Task{
		Name: "callback-task",
		Run:  "echo hi",
	}
	run := &model.Run{
		ID:     ulid.Make().String(),
		Status: model.PhaseRunning,
	}

	exec.Execute(context.Background(), task, run)
	assert.True(t, called)
	assert.NotEmpty(t, getLogPath(), "executor must publish LogPath on the run.updated event")
}

func TestLogDirCreationFailure(t *testing.T) {
	// Use a file as logDir to force mkdir failure
	tmpFile, err := os.CreateTemp("", "executor-test-file")
	require.NoError(t, err)
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	eb := events.NewEventBus()
	exec := New(Options{LogDir: tmpFile.Name(), EventBus: eb, StationDispatchEnabled: true, HasLocalTasks: true})

	task := &model.Task{Name: "fail", Run: "echo hi"}
	run := &model.Run{ID: ulid.Make().String()}

	result := exec.Execute(context.Background(), task, run)
	assert.Equal(t, -1, result.ExitCode)
	assert.Error(t, result.Error)
	assert.Contains(t, result.Error.Error(), "failed to create log directory")
}

func TestLogFileCreationFailure(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "executor-test")
	require.NoError(t, err)
	defer os.RemoveAll(tmpDir)

	// Make dir read-only
	os.Chmod(tmpDir, 0500)

	eb := events.NewEventBus()
	exec := New(Options{LogDir: tmpDir, EventBus: eb, StationDispatchEnabled: true, HasLocalTasks: true})

	task := &model.Task{Name: "fail", Run: "echo hi"}
	run := &model.Run{ID: ulid.Make().String()}

	result := exec.Execute(context.Background(), task, run)
	// If running as root (e.g. in some containers), chmod might not stop root.
	// But assuming normal user.
	if os.Geteuid() != 0 {
		assert.Equal(t, -1, result.ExitCode)
		assert.Error(t, result.Error)
		assert.Contains(t, result.Error.Error(), "create task log dir")
	}

}

// A run refused for low disk space still gets a log with the reason in it.
func TestExecuteLowDiskReasonIsInLog(t *testing.T) {
	eb := events.NewEventBus()
	getLogPath := captureLogPath(eb)
	exec := New(Options{LogDir: t.TempDir(), EventBus: eb, MinFreeDisk: math.MaxInt64, StationDispatchEnabled: true, HasLocalTasks: true})

	result := exec.Execute(context.Background(), &model.Task{Name: "t", Run: "echo hi"}, &model.Run{ID: ulid.Make().String()})

	assert.Equal(t, -1, result.ExitCode)
	require.Error(t, result.Error)
	logContent, err := os.ReadFile(getLogPath())
	require.NoError(t, err)
	assert.Contains(t, string(logContent), "insufficient disk space")
	assert.NotContains(t, string(logContent), "hi")
}

// A process killed by a signal leaves its reason in the log, not just exit -1.
func TestExecuteSignalDeathReasonIsInLog(t *testing.T) {
	eb := events.NewEventBus()
	getLogPath := captureLogPath(eb)
	exec := New(Options{LogDir: t.TempDir(), EventBus: eb, StationDispatchEnabled: true, HasLocalTasks: true})

	result := exec.Execute(context.Background(), &model.Task{Name: "t", Run: "kill -9 $$"}, &model.Run{ID: ulid.Make().String()})

	assert.Equal(t, -1, result.ExitCode)
	logContent, err := os.ReadFile(getLogPath())
	require.NoError(t, err)
	assert.Contains(t, string(logContent), "Process was killed by SIGKILL from outside RunWisp")
}

// A plain non-zero exit is already shown as the exit code; no extra line.
func TestAbnormalExitMessage(t *testing.T) {
	assert.Empty(t, abnormalExitMessage(nil))
	assert.Empty(t, abnormalExitMessage(exec.Command("sh", "-c", "exit 3").Run()))
	assert.Equal(t, "Could not wait for the run to finish: docker gone",
		abnormalExitMessage(errors.New("docker gone")), "a backend error is not a signal death")
	assert.Contains(t, abnormalExitMessage(exec.Command("sh", "-c", "kill -9 $$").Run()), "out-of-memory killer",
		"an outside SIGKILL points at the OOM killer")
	assert.Equal(t, "Process died from signal SIGSEGV (segmentation fault).",
		abnormalExitMessage(exec.Command("sh", "-c", "kill -SEGV $$").Run()))

	// Under `sh -c` the shell outlives the command and exits 128+n, so the
	// signal only shows in the exit code.
	assert.Contains(t, abnormalExitMessage(exec.Command("sh", "-c", "exit 137").Run()), "out-of-memory killer",
		"a shell's 137 is a SIGKILL of the command it ran")
	assert.Equal(t, "Exit code 139: a process the run started died from signal SIGSEGV (segmentation fault).",
		abnormalExitMessage(exec.Command("sh", "-c", `sh -c 'kill -SEGV $$'; exit $?`).Run()))
	assert.Empty(t, abnormalExitMessage(exec.Command("sh", "-c", "exit 255").Run()), "255 names no signal")
}

// A backend's ExitHint explains a non-zero exit as a system line; a clean exit
// never asks for one.
func TestExecuteExitHint(t *testing.T) {
	for _, tc := range []struct {
		name     string
		exitCode int
		want     bool
	}{
		{"failed exit gets the hint", 1, true},
		{"clean exit asks for none", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			r, eb := newScriptedExecutor(t, &scriptedBackend{exitCode: tc.exitCode, exitHint: func() string {
				calls++
				return "no running container"
			}})
			getLogPath := captureLogPath(eb)

			r.Execute(context.Background(), &model.Task{Name: "t", Run: "x"}, newRun())

			logContent, err := os.ReadFile(getLogPath())
			require.NoError(t, err)
			assert.Equal(t, tc.want, strings.Contains(string(logContent), "no running container"))
			assert.Equal(t, tc.want, calls == 1)
		})
	}
}

// A backend's Notice lands in the run log as a system line ahead of the output.
func TestExecuteBackendNotice(t *testing.T) {
	r, eb := newScriptedExecutor(t, &scriptedBackend{output: "hello\n", notice: "Attached to blog-web-1"})
	getLogPath := captureLogPath(eb)

	r.Execute(context.Background(), &model.Task{Name: "t", Run: "x"}, newRun())

	logContent, err := os.ReadFile(getLogPath())
	require.NoError(t, err)
	log := string(logContent)
	require.Contains(t, log, "Attached to blog-web-1")
	assert.Less(t, strings.Index(log, "Attached to blog-web-1"), strings.Index(log, "hello"))
}

// A backend's EndReason names how the run ended, unless a timeout or stop
// already explains it.
func TestExecuteBackendEndReason(t *testing.T) {
	skipped := func() model.EndReason { return model.ReasonSkipped }

	r, _ := newScriptedExecutor(t, &scriptedBackend{exitCode: -1, endReason: skipped, why: "when(false)"})
	result := r.Execute(context.Background(), &model.Task{Name: "t", Run: "x"}, newRun())
	assert.Equal(t, model.ReasonSkipped, result.EndReason())
	assert.Equal(t, "when(false)", result.SkipReason)

	r, _ = newScriptedExecutor(t, &scriptedBackend{hang: true, endReason: skipped})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result = r.Execute(ctx, &model.Task{Name: "t", Run: "x"}, newRun())
	assert.Equal(t, model.ReasonStopped, result.EndReason())
	assert.Empty(t, result.SkipReason, "a stopped run has no skip reason")
}

func TestExecuteCommandStartFailure(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "executor-test")
	require.NoError(t, err)
	defer os.RemoveAll(tmpDir)

	eb := events.NewEventBus()
	exec := New(Options{LogDir: tmpDir, EventBus: eb, StationDispatchEnabled: true, HasLocalTasks: true})

	// A bare name that PATH lookup misses reports 127 ("command not found") on
	// every shell we arm errexit for. An absolute path that does not exist is
	// less portable: dash still reports 127, but bash-as-/bin/sh collapses it to
	// 1 under -e, so all we can pin there is "the run failed".
	t.Run("missing command on PATH reports 127", func(t *testing.T) {
		task := &model.Task{Name: "fail-start", Run: "nonexistent_runwisp_command"}
		run := &model.Run{ID: ulid.Make().String(), Status: model.PhaseRunning}

		result := exec.Execute(context.Background(), task, run)

		assert.Equal(t, 127, result.ExitCode)
	})

	t.Run("missing absolute path fails the run", func(t *testing.T) {
		task := &model.Task{Name: "fail-start-abs", Run: "/path/to/non/existent/command"}
		run := &model.Run{ID: ulid.Make().String(), Status: model.PhaseRunning}

		result := exec.Execute(context.Background(), task, run)

		assert.NotEqual(t, 0, result.ExitCode)
	})
}

// recordingBackend is a Backend that records the def it was asked to start and
// returns a no-op process that exits cleanly. It lets routing tests assert the
// executor dispatched to the right backend without spawning anything.
type recordingBackend struct {
	mu      sync.Mutex
	started int
	lastDef model.ExecutionDef
}

func (b *recordingBackend) Start(_ context.Context, _ *model.Task, _ *model.Run, def model.ExecutionDef) (*Process, error) {
	b.mu.Lock()
	b.started++
	b.lastDef = def
	b.mu.Unlock()
	return &Process{
		Wait: func() (int, error) { return 0, nil },
	}, nil
}

func newComposeTask(name string) *model.Task {
	return &model.Task{
		Name:         name,
		ExecutionDef: &model.ComposeExecution{File: "./docker-compose.yml", Service: "web", Mode: model.ComposeModeRun},
	}
}

// TestExecuteRoutesComposeToComposeBackend is the critical routing test: a task
// whose resolved execution def is a *model.ComposeExecution must reach the
// backend registered under Options.Compose.
func TestExecuteRoutesComposeToComposeBackend(t *testing.T) {
	tmpDir := t.TempDir()
	eb := events.NewEventBus()
	be := &recordingBackend{}
	exec := New(Options{LogDir: tmpDir, EventBus: eb, Compose: be, HasLocalTasks: true})

	run := &model.Run{ID: ulid.Make().String(), Status: model.PhaseRunning}
	result := exec.Execute(context.Background(), newComposeTask("compose-route"), run)

	require.NoError(t, result.Error)
	assert.Equal(t, 0, result.ExitCode)
	be.mu.Lock()
	defer be.mu.Unlock()
	assert.Equal(t, 1, be.started, "compose backend should be started exactly once")
	_, ok := be.lastDef.(*model.ComposeExecution)
	assert.True(t, ok, "backend should receive the ComposeExecution def")
}

func newTestExecutor(t *testing.T, opts Options) *RoutingExecutor {
	t.Helper()
	if opts.EventBus == nil {
		opts.EventBus = events.NewEventBus()
	}
	if opts.LogDir == "" {
		opts.LogDir = t.TempDir()
	}
	return New(opts)
}

func TestRoutingExecutor_Availability_DefaultsConfigOnly(t *testing.T) {
	e := newTestExecutor(t, Options{})
	avail := e.Availability()

	assert.False(t, avail.HTTP.Available, "HTTP dispatch requires the opt-in")
	assert.NotEmpty(t, avail.HTTP.Reason)
	assert.False(t, avail.Shell.Available, "shell defaults to unavailable when station dispatch is disabled")
	assert.NotEmpty(t, avail.Shell.Reason)
	assert.False(t, avail.Container.Available, "container defaults to unavailable when station dispatch is disabled")
	assert.False(t, avail.Compose.Available, "compose defaults to unavailable when station dispatch is disabled")
	assert.False(t, avail.Config.Available, "no local tasks declared")
}

func TestRoutingExecutor_Availability_StationDispatchEnabled(t *testing.T) {
	e := newTestExecutor(t, Options{StationDispatchEnabled: true})
	avail := e.Availability()
	assert.True(t, avail.HTTP.Available)
	assert.True(t, avail.Shell.Available)
}

// TestRoutingExecutor_Availability_ContainerGatedOnDispatch proves the opt-in,
// not merely backend presence, governs container dispatch: a backend is present
// in both cases, yet container is unavailable until station dispatch is enabled.
func TestRoutingExecutor_Availability_ContainerGatedOnDispatch(t *testing.T) {
	disabled := newTestExecutor(t, Options{Docker: &recordingBackend{}})
	status := disabled.Availability().Container
	assert.False(t, status.Available, "container must require the dispatch opt-in even with a backend present")
	assert.Contains(t, status.Reason, "RUNWISP_ALLOW=station-dispatch")

	enabled := newTestExecutor(t, Options{StationDispatchEnabled: true, Docker: &recordingBackend{}})
	assert.True(t, enabled.Availability().Container.Available)
}

// probingBackend is a backend whose engine check returns err.
type probingBackend struct {
	recordingBackend
	err    error
	probed atomic.Int32
}

func (b *probingBackend) Probe(context.Context) error {
	b.probed.Add(1)
	return b.err
}

func TestRoutingExecutor_ProbedAvailability(t *testing.T) {
	docker := &probingBackend{err: errors.New("docker backend unavailable: no Docker or Podman daemon found")}
	compose := &probingBackend{}
	e := newTestExecutor(t, Options{StationDispatchEnabled: true, Docker: docker, Compose: compose})

	avail := e.ProbedAvailability(t.Context())
	assert.Equal(t, BackendStatus{Reason: "docker backend unavailable: no Docker or Podman daemon found"}, avail.Container)
	assert.Equal(t, BackendStatus{Available: true}, avail.Compose)
	assert.True(t, e.Availability().Container.Available, "probing doesn't change the policy view")

	// A type the policy refuses isn't probed and keeps its policy reason.
	off := &probingBackend{}
	disabled := newTestExecutor(t, Options{Docker: off, Compose: off})
	assert.Contains(t, disabled.ProbedAvailability(t.Context()).Container.Reason, "RUNWISP_ALLOW=station-dispatch")
	assert.Zero(t, off.probed.Load())
}

func TestRoutingExecutor_Availability_HasLocalTasks(t *testing.T) {
	e := newTestExecutor(t, Options{HasLocalTasks: true})
	assert.True(t, e.Availability().Config.Available)
}

func TestRoutingExecutor_SetRunUpdateCallback_ReceivesUpdates(t *testing.T) {
	e := newTestExecutor(t, Options{})

	called := false
	e.SetRunUpdateCallback(func(r *model.Run) {
		called = true
	})

	// notifyRunUpdated forwards to whichever callback is installed; reach
	// in through the package-internal method to verify the wiring.
	e.notifyRunUpdated(&model.Run{ID: "r1"}, "")
	assert.True(t, called)
}

// TestRoutingExecutor_notifyRunUpdated_PublishesCopy pins the H3 fix: the run
// pointer handed to notifyRunUpdated is still being mutated by the execute
// goroutine (recordRunOutcome → run.End()) while SSE/station subscribers marshal
// the event on their own goroutines. notifyRunUpdated must publish a copy, not
// the shared pointer, so a subscriber never races the mutation. We assert the
// published Run is a distinct pointer and that a later mutation of the original
// does not leak into the already-published event.
func TestRoutingExecutor_notifyRunUpdated_PublishesCopy(t *testing.T) {
	eb := events.NewEventBus()
	e := newTestExecutor(t, Options{EventBus: eb})

	var (
		mu        sync.Mutex
		published *model.Run
	)
	unsub := eb.Subscribe(events.EventRunUpdated, func(ev events.Event) {
		re, ok := ev.Data.(events.RunEvent)
		if !ok {
			return
		}
		mu.Lock()
		published = re.Run
		mu.Unlock()
	})
	defer unsub()

	original := &model.Run{ID: "r-copy", Status: model.PhaseRunning}
	e.notifyRunUpdated(original, "")

	mu.Lock()
	got := published
	mu.Unlock()

	require.NotNil(t, got, "run.updated must carry a Run payload")
	assert.NotSame(t, original, got, "notifyRunUpdated must publish a copy, not the shared pointer")
	assert.Equal(t, original.ID, got.ID, "the copy must preserve the run's fields")

	// The execute goroutine keeps mutating the original after publish; that
	// must not be observable through the already-published (copied) event.
	reason := model.ReasonSuccess
	original.End(nil, reason, 0, time.Now())
	assert.Equal(t, model.PhaseRunning, got.Status,
		"post-publish mutation of the original must not leak into the published copy")
}

func TestRoutingExecutor_SetOnProcessStarted_ReceivesCall(t *testing.T) {
	e := newTestExecutor(t, Options{})

	gotID := ""
	e.SetOnProcessStarted(func(runID string, _ *Process) {
		gotID = runID
	})

	// Manually invoke the registered hook — startBackend would call it in
	// production, but we cover the registration wiring here.
	require.NotNil(t, e.onProcessStarted)
	e.onProcessStarted("r1", &Process{})
	assert.Equal(t, "r1", gotID)
}

func TestRoutingExecutor_Execute_MissingExecutionDefinition(t *testing.T) {
	e := newTestExecutor(t, Options{StationDispatchEnabled: true})
	// Task with no run and no resolved execution definition → resolveBackend
	// returns the "missing execution definition" error.
	task := &model.Task{Name: "nodef"}
	run := &model.Run{ID: ulid.Make().String(), Status: model.PhaseRunning}
	result := e.Execute(context.Background(), task, run)
	require.NotNil(t, result.Error)
	assert.Equal(t, -1, result.ExitCode)
	assert.Contains(t, result.Error.Error(), "missing execution definition")
}

func TestRoutingExecutor_Execute_BlockedURLSurfacesStartFailure(t *testing.T) {
	// HTTPBackend.Start rejects private IPs; routing executor must surface that
	// via startBackend's error path with a system log line.
	e := newTestExecutor(t, Options{})
	task := &model.Task{
		Name:         "blocked",
		ExecutionDef: &model.HTTPExecution{Method: "GET", URL: "http://127.0.0.1/admin"},
	}
	run := &model.Run{ID: ulid.Make().String(), Status: model.PhaseRunning}
	result := e.Execute(context.Background(), task, run)
	require.NotNil(t, result.Error)
	assert.Equal(t, -1, result.ExitCode)
	assert.Contains(t, result.Error.Error(), "failed to start")
	assert.Nil(t, result.StdoutLines, "a process that never started has no line counts")
	assert.Nil(t, result.StderrLines)
}

// A service that daemonizes exits 0 at once. Its log says why it keeps
// failing to start, instead of showing a clean, empty run.
func TestExecuteServiceCleanExitHintsAtDaemonizing(t *testing.T) {
	eb := events.NewEventBus()
	getLogPath := captureLogPath(eb)
	exec := New(Options{LogDir: t.TempDir(), EventBus: eb, StationDispatchEnabled: true, HasLocalTasks: true})

	exec.Execute(context.Background(), &model.Task{Name: "t", Kind: model.KindService, Run: "true"}, &model.Run{ID: ulid.Make().String()})

	logContent, err := os.ReadFile(getLogPath())
	require.NoError(t, err)
	assert.Contains(t, string(logContent), "A service must stay in the foreground")
}

func TestDaemonizeHint(t *testing.T) {
	healthy := 10 * time.Second
	svc := &model.Task{Kind: model.KindService, HealthyAfter: &healthy}
	assert.NotEmpty(t, daemonizeHint(svc, &ExecuteResult{}, time.Second))
	assert.Empty(t, daemonizeHint(svc, &ExecuteResult{}, healthy), "it stayed up long enough")
	assert.Empty(t, daemonizeHint(svc, &ExecuteResult{ExitCode: 1}, time.Second), "a crash is shown as its exit code")
	assert.Empty(t, daemonizeHint(svc, &ExecuteResult{Stopped: true}, time.Second), "the operator stopped it")
	assert.Empty(t, daemonizeHint(&model.Task{HealthyAfter: &healthy}, &ExecuteResult{}, time.Second), "tasks may exit at once")
}

// TestExecuteCancelledBeforeStartIsStopped is the bug-first regression for a
// run whose context ends before its process spawns (an operator stop, kill
// overlap policy or shutdown landing in that window). exec.CommandContext
// refuses to start, and the run used to be classified `failed`, which is
// retry-eligible, instead of `stopped`.
func TestExecuteCancelledBeforeStartIsStopped(t *testing.T) {
	exec := New(Options{LogDir: t.TempDir(), EventBus: events.NewEventBus(), HasLocalTasks: true})
	task := &model.Task{Name: "cancelled-early", Run: "echo never"}
	run := &model.Run{ID: ulid.Make().String(), Status: model.PhaseRunning}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result := exec.Execute(ctx, task, run)

	assert.Equal(t, model.ReasonStopped, result.EndReason())
}

// TestExecuteTimedOutBeforeStartIsTimeout: same window, deadline instead of cancel.
func TestExecuteTimedOutBeforeStartIsTimeout(t *testing.T) {
	exec := New(Options{LogDir: t.TempDir(), EventBus: events.NewEventBus(), HasLocalTasks: true})
	task := &model.Task{Name: "timeout-early", Run: "echo never"}
	run := &model.Run{ID: ulid.Make().String(), Status: model.PhaseRunning}

	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	result := exec.Execute(ctx, task, run)

	assert.Equal(t, model.ReasonTimeout, result.EndReason())
}
