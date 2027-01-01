// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/datadir"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExitCodeFromRun_Nil(t *testing.T) {
	assert.Equal(t, 0, exitCodeFromRun(nil))
}

func TestExitCodeFromRun_Success(t *testing.T) {
	r := model.ReasonSuccess
	run := &model.Run{Exit: new(0), EndReason: &r}
	assert.Equal(t, 0, exitCodeFromRun(run))
}

func TestExitCodeFromRun_FailedPropagatesExitCode(t *testing.T) {
	r := model.ReasonFailed
	run := &model.Run{Exit: new(42), EndReason: &r}
	assert.Equal(t, 42, exitCodeFromRun(run))
}

func TestExitCodeFromRun_FailedWithZeroExitCodeIsNonZero(t *testing.T) {
	for _, r := range []model.EndReason{model.ReasonFailed, model.ReasonTimeout, model.ReasonStopped} {
		run := &model.Run{Exit: new(0), EndReason: &r}
		assert.Equal(t, 1, exitCodeFromRun(run), string(r))
	}
}

// A run that never ran (skipped, rejected by the queue) carries ExitCode -1,
// which os.Exit would turn into 255.
func TestExitCodeFromRun_NegativeExitCodeIsOne(t *testing.T) {
	for _, r := range []model.EndReason{model.ReasonSkipped, model.ReasonQueueFull} {
		run := &model.Run{Exit: new(-1), EndReason: &r}
		assert.Equal(t, 1, exitCodeFromRun(run), string(r))
	}
}

func TestExitCodeFromRun_NoEndReason(t *testing.T) {
	run := &model.Run{Exit: new(99), EndReason: nil}
	assert.Equal(t, 0, exitCodeFromRun(run))
}

func TestIsDaemonRunning_NoPidFile(t *testing.T) {
	t.Parallel()
	assert.False(t, isDaemonRunning(Flags{DataDir: t.TempDir()}), "no PID file → not running")
}

func TestIsDaemonRunning_StalePidFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// PID 0 cannot be signaled — write it so processAlive returns false.
	pidPath := filepath.Join(dir, "daemon.pid")
	require.NoError(t, os.WriteFile(pidPath, []byte(strconv.Itoa(0)), 0o600))

	assert.False(t, isDaemonRunning(Flags{DataDir: dir}), "PID file present but PID dead → not running")
}

func TestIsDaemonRunning_LivePid(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeLivePidFile(t, dir)

	assert.True(t, isDaemonRunning(Flags{DataDir: dir}), "PID file present and locked → running")
}

// A starting daemon holds the lock before it has written its PID; the CLI must
// already treat it as running, or `run` would open the same SQLite file.
func TestIsDaemonRunning_LockedEmptyPidFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f, err := os.OpenFile(datadir.PidFilePath(dir), os.O_CREATE|os.O_RDWR, 0o600)
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.Close() })
	require.NoError(t, syscall.Flock(int(f.Fd()), syscall.LOCK_EX))

	assert.True(t, isDaemonRunning(Flags{DataDir: dir}), "locked PID file with no PID yet → running")
}

func TestExecLogLineHandler_FiltersByTaskName(t *testing.T) {
	var out bytes.Buffer
	h := runLogLineHandler("target", &out)
	h(events.Event{Data: events.LogLineEvent{TaskName: "other", Stream: logutil.StreamStdout, Text: "x"}})
	h(events.Event{Data: events.RunEvent{}})
	assert.Empty(t, out.String(), "another task's lines and non-line events print nothing")
}

func TestExecLogLineHandler_WritesToStdoutAndStderr(t *testing.T) {
	// Redirect stdout/stderr to pipes so we can verify routing.
	oldOut, oldErr := os.Stdout, os.Stderr
	rOut, wOut, err := os.Pipe()
	require.NoError(t, err)
	rErr, wErr, err := os.Pipe()
	require.NoError(t, err)
	os.Stdout = wOut
	os.Stderr = wErr
	t.Cleanup(func() {
		os.Stdout = oldOut
		os.Stderr = oldErr
	})

	h := runLogLineHandler("target", os.Stdout)
	h(events.Event{Data: events.LogLineEvent{TaskName: "target", Stream: logutil.StreamStdout, Text: "hello stdout"}})
	h(events.Event{Data: events.LogLineEvent{TaskName: "target", Stream: logutil.StreamStderr, Text: "hello stderr"}})

	require.NoError(t, wOut.Close())
	require.NoError(t, wErr.Close())

	outBytes := make([]byte, 64)
	n, _ := rOut.Read(outBytes)
	assert.Contains(t, string(outBytes[:n]), "hello stdout")

	errBytes := make([]byte, 64)
	n, _ = rErr.Read(errBytes)
	assert.Contains(t, string(errBytes[:n]), "hello stderr")
}

func TestExecRunTerminalHandler_DispatchesMatching(t *testing.T) {
	done := make(chan *events.RunEvent, 1)
	h := runTerminalHandler("foo", done)

	// Non-RunEvent data (LogLineEvent) → ignored
	h(events.Event{Data: events.LogLineEvent{}})
	select {
	case <-done:
		t.Fatal("expected no event for non-RunEvent data")
	default:
	}

	// RunEvent with wrong task → ignored
	h(events.Event{Data: events.RunEvent{Run: &model.Run{TaskName: "bar"}}})
	select {
	case <-done:
		t.Fatal("expected no event for wrong task")
	default:
	}

	// nil Run → ignored
	h(events.Event{Data: events.RunEvent{Run: nil}})
	select {
	case <-done:
		t.Fatal("expected no event for nil run")
	default:
	}

	// Matching event → delivered
	h(events.Event{Data: events.RunEvent{Run: &model.Run{TaskName: "foo"}}})
	select {
	case got := <-done:
		require.NotNil(t, got.Run)
		assert.Equal(t, "foo", got.Run.TaskName)
	default:
		t.Fatal("expected event to be delivered")
	}
}

func TestRunExec_DaemonFlagRequiresDaemon(t *testing.T) {
	origFlag := runFlags.Daemon
	runFlags.Daemon = true
	t.Cleanup(func() { runFlags.Daemon = origFlag })

	exitCode, err := runExec(t.Context(), "anything", Flags{DataDir: testutil.ShortTempDir(t)})
	assert.Equal(t, 0, exitCode)
	require.ErrorContains(t, err, "no daemon is running")
}

func TestRunExec_StandaloneFlagForbidsDaemon(t *testing.T) {
	dir := t.TempDir()
	// Hold the PID-file lock so isDaemonRunning sees a live daemon.
	writeLivePidFile(t, dir)

	origFlag := runFlags.Standalone
	runFlags.Standalone = true
	t.Cleanup(func() { runFlags.Standalone = origFlag })

	exitCode, err := runExec(t.Context(), "anything", Flags{DataDir: dir})
	assert.Equal(t, 0, exitCode)
	require.ErrorContains(t, err, "--standalone was set")
}

func TestRunExecCLI_MutuallyExclusiveFlags(t *testing.T) {
	origDaemon, origStandalone := runFlags.Daemon, runFlags.Standalone
	runFlags.Daemon, runFlags.Standalone = true, true
	t.Cleanup(func() { runFlags.Daemon, runFlags.Standalone = origDaemon, origStandalone })

	var buf bytes.Buffer
	exitCode, err := runTaskCLI(t.Context(), &buf, "anything", Flags{DataDir: t.TempDir()})
	assert.Equal(t, 0, exitCode)
	require.ErrorContains(t, err, "mutually exclusive")
	assert.Empty(t, buf.String(), "no --json flag set → nothing written")
}

func TestRunExecCLI_JSONFlagEmitsErrorDocOnFailure(t *testing.T) {
	origJSON := runFlags.JSON
	runFlags.JSON = true
	t.Cleanup(func() { runFlags.JSON = origJSON })

	var buf bytes.Buffer
	_, err := runTaskCLI(t.Context(), &buf, "missing", Flags{CfgFile: "/does/not/exist/runwisp.toml", DataDir: t.TempDir()})
	require.Error(t, err)

	var doc runJSONDoc
	require.NoError(t, json.Unmarshal(buf.Bytes(), &doc), "stdout must be valid JSON even on failure")
	assert.Equal(t, "missing", doc.Task)
	assert.Equal(t, err.Error(), doc.Error)
	assert.Empty(t, doc.RunID, "error doc omits the identity fields of a real run")
}

func TestRunExecStandalone_UnknownTaskName(t *testing.T) {
	// Write a minimal valid runwisp.toml that has no tasks named "missing".
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "runwisp.toml")
	const minimalCfg = `
[daemon]
timezone = "UTC"

[tasks.exists]
cron = "* * * * *"
run = "echo hi"
`
	require.NoError(t, os.WriteFile(cfgPath, []byte(minimalCfg), 0o600))

	exitCode, err := runExecStandalone(t.Context(), "missing", Flags{CfgFile: cfgPath}, nil, false)
	assert.Equal(t, 0, exitCode)
	require.ErrorContains(t, err, `task "missing" not found`)
}

// Regression: --standalone talks to the run manager directly, bypassing the
// internal/server.runService.TriggerRun guard that the daemon/station paths
// enforce — so it must reject manual_trigger = false itself, or the task
// stops being cron/schedule-only-everywhere as documented.
func TestRunExecStandalone_ManualTriggerDisabled(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "runwisp.toml")
	const cfg = `
[daemon]
timezone = "UTC"

[tasks.locked]
cron = "* * * * *"
run = "echo hi"
manual_trigger = false
`
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfg), 0o600))

	exitCode, err := runExecStandalone(t.Context(), "locked", Flags{CfgFile: cfgPath}, nil, false)
	assert.Equal(t, 0, exitCode)
	require.ErrorContains(t, err, "cannot be run manually")
}

// Regression: a [services.*] entry must not be runnable via `runwisp run
// --standalone` either — services are supervisor-managed, not one-shot.
func TestRunExecStandalone_ServiceRejected(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "runwisp.toml")
	const cfg = `
[services.web]
run = "exec ./bin/web"
`
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfg), 0o600))

	exitCode, err := runExecStandalone(t.Context(), "web", Flags{CfgFile: cfgPath}, nil, false)
	assert.Equal(t, 0, exitCode)
	require.Error(t, err)
	assert.ErrorIs(t, err, server.ErrServiceNotRunnable)
}

// An sdk task's callback lives in the app: with no daemon to hand it to, say
// so instead of "unsupported execution type".
func TestRunExecStandalone_SDKTaskRejected(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "runwisp.toml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("[tasks.digest]\nsdk = true\n"), 0o600))

	exitCode, err := runExecStandalone(t.Context(), "digest", Flags{CfgFile: cfgPath, DataDir: dir}, nil, false)
	assert.Equal(t, 0, exitCode)
	require.ErrorContains(t, err, `task "digest" runs in your app`)
	assert.NotContains(t, err.Error(), "unsupported execution type")
}

func TestRunExecStandalone_BadConfigFile(t *testing.T) {
	t.Parallel()
	_, err := runExecStandalone(t.Context(), "anything", Flags{CfgFile: "/does/not/exist/runwisp.toml"}, nil, false)
	require.Error(t, err)
}

func TestRunExec_DetachNeedsADaemon(t *testing.T) {
	t.Setenv("RUNWISP_URL", "")
	runFlags.Detach = true
	t.Cleanup(func() { runFlags.Detach, runFlags.Standalone = false, false })
	_, err := runExec(t.Context(), "anything", Flags{DataDir: testutil.ShortTempDir(t)})
	require.ErrorContains(t, err, "no daemon is running", "it must not quietly run in this process")

	runFlags.Standalone = true
	_, err = runExec(t.Context(), "anything", Flags{DataDir: testutil.ShortTempDir(t)})
	require.ErrorContains(t, err, "--detach cannot be combined with --standalone")
}

func TestRunExecViaDaemon_DaemonUnreachable(t *testing.T) {
	t.Parallel()
	// No socket created — apiclient.NewUnix will fail HealthCheck.
	exitCode, err := runExecViaDaemon(t.Context(), "anything", Flags{DataDir: testutil.ShortTempDir(t)}, nil, false, false)
	assert.Equal(t, 0, exitCode)
	require.ErrorContains(t, err, "no daemon is running")
}

func TestRunExecStandalone_HappyPath_EchoTaskExitsZero(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns a subprocess")
	}

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "runwisp.toml")
	cfg := `
[daemon]
timezone = "UTC"

[tasks.greet]
cron = "* * * * *"
run = "echo runwisp-exec-test"
`
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfg), 0o600))

	exitCode, err := runExecStandalone(t.Context(), "greet", Flags{CfgFile: cfgPath, DataDir: dir}, nil, false)
	require.NoError(t, err)
	assert.Equal(t, 0, exitCode)
}

// Ctrl+C used to end runwisp alone and leave the command running.
func TestRunExecStandalone_InterruptStopsTheTask(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns a subprocess")
	}

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "runwisp.toml")
	pidFile := filepath.Join(dir, "pid")
	cfg := fmt.Sprintf("[tasks.slow]\nrun = \"echo $$ > %s.tmp && mv %s.tmp %s && exec sleep 60\"\n", pidFile, pidFile, pidFile)
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfg), 0o600))

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(pidFile); err == nil {
				cancel()
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()

	exitCode, err := runExecStandalone(ctx, "slow", Flags{CfgFile: cfgPath, DataDir: dir}, nil, false)
	require.NoError(t, err)
	assert.Equal(t, exitInterrupted, exitCode)

	raw, err := os.ReadFile(pidFile)
	require.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	require.NoError(t, err)
	assert.ErrorIs(t, syscall.Kill(pid, 0), syscall.ESRCH)
}

// TestRunExecStandalone_OutputMatchFailureExitsNonZero covers a run the
// `failures` policy ends as failed although the process exited 0 (an
// output:<regex> match). The standalone path must report a non-zero exit code
// the same way the daemon-backed path does (exitCodeFromRun), or a script
// chained on `runwisp run --standalone` sails past the failure.
func TestRunExecStandalone_OutputMatchFailureExitsNonZero(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns a subprocess")
	}

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "runwisp.toml")
	cfg := `
[daemon]
timezone = "UTC"

[tasks.noisy]
run = "echo ERROR: disk full"
failures = ["output:ERROR"]
`
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfg), 0o600))

	exitCode, err := runExecStandalone(t.Context(), "noisy", Flags{CfgFile: cfgPath, DataDir: dir}, nil, false)
	require.NoError(t, err)
	assert.Equal(t, 1, exitCode)
}

// TestRunExecStandalone_ParamsReachTheRun proves --param values actually
// reach runtime.TriggerRunOptions instead of being silently dropped: a
// required parameter with no default fails the run when omitted and succeeds
// when supplied through the same params argument runExec threads down from
// parseParamFlags.
func TestRunExecStandalone_ParamsReachTheRun(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns a subprocess")
	}

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "runwisp.toml")
	cfg := `
[daemon]
timezone = "UTC"

[tasks.greet]
run = "echo hello $MSG"

[[tasks.greet.params]]
env = "MSG"
required = true
`
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfg), 0o600))

	_, err := runExecStandalone(t.Context(), "greet", Flags{CfgFile: cfgPath, DataDir: dir}, nil, false)
	require.ErrorContains(t, err, "\"MSG\" is required")

	value := "param-value"
	exitCode, err := runExecStandalone(t.Context(), "greet", Flags{CfgFile: cfgPath, DataDir: dir}, map[string]*string{"MSG": &value}, false)
	require.NoError(t, err)
	assert.Equal(t, 0, exitCode)
}

func TestParseParamFlags(t *testing.T) {
	t.Parallel()

	got, err := parseParamFlags(nil)
	require.NoError(t, err)
	assert.Nil(t, got)

	got, err = parseParamFlags([]string{"source=/data", "dest=/mnt/backup", "note="})
	require.NoError(t, err)
	require.Len(t, got, 3)
	require.NotNil(t, got["source"])
	assert.Equal(t, "/data", *got["source"])
	require.NotNil(t, got["dest"])
	assert.Equal(t, "/mnt/backup", *got["dest"])
	require.NotNil(t, got["note"])
	assert.Equal(t, "", *got["note"])

	_, err = parseParamFlags([]string{"no-equals-sign"})
	require.ErrorContains(t, err, "expected key=value")
}

func TestRunExecStandalone_InvalidConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "runwisp.toml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("not valid toml ============="), 0o600))

	_, err := runExecStandalone(t.Context(), "x", Flags{CfgFile: cfgPath}, nil, false)
	require.Error(t, err)
}

func TestExecRunTerminalHandler_ConcurrentSafe(t *testing.T) {
	done := make(chan *events.RunEvent, 10)
	h := runTerminalHandler("t", done)

	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h(events.Event{Data: events.RunEvent{Run: &model.Run{TaskName: "t"}}})
		}()
	}
	wg.Wait()
	assert.Len(t, done, 5)
}

// `runwisp run` used to stop after the output, so a quiet run that timed out
// looked the same as one that succeeded. It now ends with how the run ended.
func TestRunOutcomeLogSaysHowTheRunEnded(t *testing.T) {
	start := time.Unix(100, 0)
	end := start.Add(6 * time.Second)
	reason := model.ReasonTimeout
	level, msg, args := runOutcomeLog("backup", &model.Run{EndReason: &reason, IsFailure: true, Exit: new(-1), StartedAt: &start, EndedAt: &end})
	assert.Equal(t, slog.LevelError, level)
	assert.Equal(t, "Task failed", msg)
	assert.Equal(t, []any{"name", "backup", "reason", "timeout", "duration", "6s", "exit", 1}, args)

	ok := model.ReasonSuccess
	_, msg, _ = runOutcomeLog("backup", &model.Run{EndReason: &ok})
	assert.Equal(t, "Task completed", msg)

	_, msg, _ = runOutcomeLog("backup", nil)
	assert.Empty(t, msg, "no outcome to report")

	// A process that never started has no exit code to quote.
	failed := model.ReasonFailed
	noStart := &model.Run{Status: model.PhaseEnded, EndReason: &failed, IsFailure: true, Exit: new(-1)}
	level, msg, args = runOutcomeLog("backup", noStart)
	assert.Equal(t, slog.LevelError, level)
	assert.Equal(t, "Task didn't start", msg)
	assert.Equal(t, []any{"name", "backup", "reason", "failed"}, args)
	assert.Equal(t, 1, exitCodeFromRun(noStart), "the command still exits 1")
}
