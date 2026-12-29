// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"golang.org/x/sys/unix"
)

type ExecuteResult struct {
	// ExitCode is -1 when the process never exited on its own; Signal is the signal
	// that killed it, 0 when none did.
	ExitCode int
	Signal   int
	Error    error
	TimedOut bool
	Stopped  bool
	// KillReason is why a policy stopped the run (log_on_full = "kill", a failing
	// health check) or why the backend ended it (Process.EndReason), else empty.
	KillReason    model.EndReason
	OutputMatched bool // an output line matched a `failures` output pattern
	// Resource totals; nil when unknown or the backend has no process to measure.
	PeakMemoryBytes  *int64
	CPUTimeMs        *int64
	MemoryKiBSeconds *int64
	// Lines the process printed per stream; nil when it never started.
	StdoutLines *int64
	StderrLines *int64
	// LogPath is empty when the log could not be created. The run manager puts it
	// on the terminal event, where notify reads the output tail from.
	LogPath string
	// SkipReason is why the app skipped the run, if it said, or that there was none.
	SkipReason string
	// startedAt is after a container's build; zero when the process never started.
	startedAt time.Time
}

// EndReason maps the process outcome to a terminal reason. Whether ReasonFailed
// counts as a failure is decided later, per task (Task.IsFailureReason).
func (r *ExecuteResult) EndReason() model.EndReason {
	switch {
	case r.TimedOut:
		return model.ReasonTimeout
	case r.KillReason != "":
		return r.KillReason
	case r.Stopped:
		return model.ReasonStopped
	case r.ExitCode == 0 && !r.OutputMatched:
		return model.ReasonSuccess
	default:
		return model.ReasonFailed
	}
}

// explainExit writes system lines for an end its exit code alone doesn't
// explain.
func (r *RoutingExecutor) explainExit(writer *LogWriter, task *model.Task, run *model.Run, proc *Process, result *ExecuteResult, uptime time.Duration) {
	if result.KillReason == model.ReasonOutOfMemory {
		r.systemLine(writer, task, run, outOfMemoryMessage(task))
	}
	if msg := abnormalExitMessage(result.Error); msg != "" {
		r.systemLine(writer, task, run, msg)
	}
	if proc.ExitHint != nil && result.ExitCode != 0 && !result.TimedOut && !result.Stopped && result.KillReason == "" {
		if msg := proc.ExitHint(); msg != "" {
			r.systemLine(writer, task, run, msg)
		}
	}
	if msg := daemonizeHint(task, result, uptime); msg != "" {
		r.systemLine(writer, task, run, msg)
	}
}

func outOfMemoryMessage(task *model.Task) string {
	return fmt.Sprintf("Killed for using more than max_memory (%s).", config.FormatByteSize(task.MaxMemoryValue()))
}

// daemonizeHint explains a service that exited 0 before healthy_after, usually
// a command that forks into the background, which counts as a failed start.
func daemonizeHint(task *model.Task, result *ExecuteResult, uptime time.Duration) string {
	if !task.Kind.IsService() || result.ExitCode != 0 || result.Error != nil || result.TimedOut || result.Stopped || result.KillReason != "" {
		return ""
	}
	if uptime >= model.OrDefault(task.HealthyAfter, config.DefaultHealthyAfter) {
		return ""
	}
	return fmt.Sprintf("Exited 0 after %s, before healthy_after. A service must stay in the foreground: "+
		"if this command daemonizes (a --daemonize or -D flag, or a trailing &), run it in foreground mode.",
		uptime.Round(time.Millisecond))
}

// waitSignal is the signal that killed the process, 0 when none did.
func waitSignal(err error) int {
	exitErr, ok := errors.AsType[*exec.ExitError](err)
	if !ok {
		return 0
	}
	ws, ok := exitErr.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() {
		return 0
	}
	return int(ws.Signal())
}

// abnormalExitMessage describes a wait error the exit code alone doesn't
// explain, else "". It only sees deaths RunWisp did not cause.
func abnormalExitMessage(err error) string {
	if err == nil {
		return ""
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return "Could not wait for the run to finish: " + err.Error()
	}
	if code := exitErr.ExitCode(); code >= 0 {
		return shellSignalMessage(code)
	}
	ws, ok := exitErr.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() {
		return "Process terminated abnormally: " + err.Error()
	}
	return "Process " + signalCause(ws.Signal())
}

// shellSignalMessage explains exit codes 128+n. When the command `sh -c` runs
// dies from a signal, the shell exits 128+n itself, so an OOM kill shows as 137
// and not as SIGKILL.
func shellSignalMessage(code int) string {
	if code <= 128 {
		return ""
	}
	sig := syscall.Signal(code - 128)
	if unix.SignalName(sig) == "" {
		return ""
	}
	return fmt.Sprintf("Exit code %d: a process the run started %s", code, signalCause(sig))
}

func signalCause(sig syscall.Signal) string {
	if sig == syscall.SIGKILL {
		return "was killed by SIGKILL from outside RunWisp. The kernel's out-of-memory killer is the usual cause: check `journalctl -k | grep -i oom` or `dmesg`."
	}
	return fmt.Sprintf("died from signal %s (%s).", unix.SignalName(sig), sig)
}

// sealEndReason returns the policy kill, else the backend's own reason when no
// timeout or stop explains the end.
func sealEndReason(ctx context.Context, killer *runKiller, proc *Process) model.EndReason {
	reason := killer.seal()
	if reason != "" || ctx.Err() != nil || proc.EndReason == nil {
		return reason
	}
	return proc.EndReason()
}

// classifyExecuteResult turns wait state and cancellation cause into the
// result. A wait error is expected after a timeout, stop or policy kill, so it
// is only kept without one.
func classifyExecuteResult(ctx context.Context, killReason model.EndReason, exitCode int, waitErr error) *ExecuteResult {
	timedOut := errors.Is(ctx.Err(), context.DeadlineExceeded)
	killed := !timedOut && killReason != ""
	stopped := !timedOut && !killed && errors.Is(ctx.Err(), context.Canceled)

	var resultErr error
	if waitErr != nil && !timedOut && !stopped && !killed {
		resultErr = waitErr
	}

	result := &ExecuteResult{
		ExitCode: exitCode,
		Signal:   waitSignal(waitErr),
		Error:    resultErr,
		TimedOut: timedOut,
		Stopped:  stopped,
	}
	if killed {
		result.KillReason = killReason
	}
	return result
}
