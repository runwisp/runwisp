// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

type ShellBackend struct{}

func (b *ShellBackend) Start(ctx context.Context, task *model.Task, run *model.Run, def model.ExecutionDef) (*Process, error) {
	shell, ok := def.(*model.ShellExecution)
	if !ok {
		return nil, fmt.Errorf("ShellBackend received non-shell execution: %s", def.ExecType())
	}

	if shell.Script == "" {
		return nil, fmt.Errorf("shell execution has an empty script")
	}

	shellPath := shell.Shell
	if shellPath == "" {
		shellPath = model.DefaultShell
	}
	// Parameters are env (resolveHostProcess) and argv tokens. The tokens are
	// shell-quoted, so a supplied value can never break out into the shell.
	script, err := appendArgTokens(shellPath, wrapScriptUmask(shell.Umask, shell.Script), model.ParamArgTokens(task.Parameters, runParams(run)))
	if err != nil {
		return nil, err
	}
	host, err := resolveHostProcess(task, run, shellPath, shell.EnvBase, shell.WorkingDir)
	if err != nil {
		return nil, err
	}

	start := func() (*Process, error) {
		cmd := exec.CommandContext(ctx, shellPath, shellArgs(shellPath, script)...)
		cmd.Env = host.env
		cmd.Dir = host.dir
		return startCmd(cmd, task.GracefulStopValue(), signalFromName(task.StopSignal), host.cred, "start command")
	}
	proc, err := start()
	if err != nil {
		return nil, err
	}
	if task.Kind.IsService() {
		proc = adoptNameConflict(ctx, task, proc, start)
	}
	proc.Notice = host.notice
	return proc, nil
}

// hostProcess is the environment, directory and account of a task's processes
// on this host, shared by its command and its agent.
type hostProcess struct {
	env  []string
	dir  string
	cred *syscall.Credential
	// notice is a line for the run's log; see resolveWorkingDir.
	notice string
}

func resolveHostProcess(task *model.Task, run *model.Run, shellPath string, envBase model.EnvBase, workingDir string) (hostProcess, error) {
	var h hostProcess
	// RunUser is read from the task, never from the execution def, so a run
	// dispatched by Station can't pick a uid. Only TOML can.
	var identity []string
	var ra *runAs
	if task.RunUser != "" {
		var err error
		ra, err = resolveRunAs(task.RunUser)
		if err != nil {
			return h, fmt.Errorf("resolve run-as for task %q: %w", task.Name, err)
		}
		if ra != nil {
			h.cred = ra.cred
			identity = ra.identity
		}
	}

	// env_base = "clean" is the minimal set crond gives a job, which a task
	// imported from a crontab was written against.
	base := os.Environ()
	if envBase == model.EnvBaseClean {
		base = cleanEnvBase(shellPath)
	}

	// Always through buildProcessEnv: a nil cmd.Env would make Go pass on the
	// daemon's env, RUNWISP_* secrets included. The run-as identity is below
	// task.Env, which can override it.
	h.env = buildProcessEnv(append(base, identity...), InstanceIndexEnv(run), task.Env, task.Secrets, model.ParamEnvLayer(task.Parameters, runParams(run)))

	var err error
	h.dir, h.notice, err = resolveWorkingDir(workingDir, ra, task.Source == model.SourceCron, os.Stat)
	return h, err
}

// runParams is nil without a run (a probe).
func runParams(run *model.Run) map[string]string {
	if run == nil {
		return nil
	}
	return run.Params
}

func runSlot(run *model.Run) (instanceIndex int, runID string) {
	if run == nil {
		return 0, ""
	}
	return run.InstanceIndex, run.ID
}

// resolveWorkingDir expands a leading `~` to the run-as user's home, known only
// now; config.Load made every other path absolute.
//
// No home, or one that doesn't exist, is an error, never the daemon's home. The
// exception is a crontab task with a bare `~`: cron runs such a job anyway, so
// it runs in `/` and notice says why.
func resolveWorkingDir(spec string, ra *runAs, cronSourced bool, stat func(string) (os.FileInfo, error)) (dir, notice string, err error) {
	if spec != "~" && !strings.HasPrefix(spec, "~/") {
		return spec, "", nil
	}
	if ra == nil || ra.home == "" {
		return "", "", fmt.Errorf("cannot expand working_dir %q: the run-as user has no home directory", spec)
	}
	if _, statErr := stat(ra.home); errors.Is(statErr, fs.ErrNotExist) {
		missing := fmt.Sprintf("home directory of %s (%s) doesn't exist", ra.name, ra.home)
		if cronSourced && spec == "~" {
			return "/", missing + "; running in / like cron does", nil
		}
		return "", "", errors.New(missing)
	}
	return filepath.Join(ra.home, strings.TrimPrefix(spec, "~")), "", nil
}

// startCmd starts cmd in its own process group with stdio pipes and the stop
// ladder: stopSig, then SIGKILL after grace (at once when grace isn't positive
// or stopSig is SIGKILL). A non-nil cred drops the child to another uid and
// gid.
func startCmd(cmd *exec.Cmd, grace time.Duration, stopSig syscall.Signal, cred *syscall.Credential, startErrPrefix string) (*Process, error) {
	if err := validateWorkingDir(cmd.Dir, startErrPrefix); err != nil {
		return nil, err
	}

	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Credential: cred}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("stderr pipe: %w", err)
	}

	done := make(chan struct{})
	cmd.Cancel = makeCancelFunc(cmd, grace, stopSig, done, stdout, stderr)

	if err := cmd.Start(); err != nil {
		return nil, startError(err, cred, startErrPrefix)
	}

	closeDone := sync.OnceFunc(func() { close(done) })
	return &Process{
		Stdout: stdout,
		Stderr: stderr,
		Wait: func() (int, error) {
			err := cmd.Wait()
			closeDone()
			return exitCodeFromError(err), err
		},
		ForceKill: func() {
			if cmd.Process != nil {
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			}
		},
		Pid: cmd.Process.Pid,
		Rusage: func() *syscall.Rusage {
			if cmd.ProcessState == nil {
				return nil
			}
			ru, _ := cmd.ProcessState.SysUsage().(*syscall.Rusage)
			return ru
		},
	}, nil
}

// validateWorkingDir runs here, not at config load, so a missing directory
// fails the run with a clear message instead of a raw chdir error.
func validateWorkingDir(dir, startErrPrefix string) error {
	if dir == "" {
		return nil
	}
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("%s: working_dir %q: %w", startErrPrefix, dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s: working_dir %q is not a directory", startErrPrefix, dir)
	}
	return nil
}

// stdioCloseGrace bounds how long the pipes may stay open after the stop ladder
// fires. A child that escaped the process group (setsid, a double fork) holds
// them open, and the run and a shutdown would hang on it forever. cmd.WaitDelay
// doesn't cover pipes from StdoutPipe. A var so tests can shrink it.
var stdioCloseGrace = 10 * time.Second

// makeCancelFunc builds the cmd.Cancel that runs the stop ladder (see
// startCmd). done aborts the pending kill once the process has been reaped. The
// pipes are force-closed when that hasn't happened stdioCloseGrace after the
// kill.
func makeCancelFunc(cmd *exec.Cmd, grace time.Duration, stopSig syscall.Signal, done <-chan struct{}, stdout, stderr io.Closer) func() error {
	return func() error {
		if cmd.Process == nil {
			return nil
		}
		pgid := cmd.Process.Pid
		if grace <= 0 || stopSig == syscall.SIGKILL {
			err := syscall.Kill(-pgid, syscall.SIGKILL)
			go closeStdioAfterGrace(done, stdout, stderr, stdioCloseGrace)
			return err
		}
		_ = syscall.Kill(-pgid, stopSig)
		go func() {
			select {
			case <-time.After(grace):
				_ = syscall.Kill(-pgid, syscall.SIGKILL)
			case <-done:
			}
		}()
		go closeStdioAfterGrace(done, stdout, stderr, grace+stdioCloseGrace)
		return nil
	}
}

// closeStdioAfterGrace closes the pipes unless the run is reaped within d. That
// unblocks the output capture, so Execute can reach Process.Wait.
func closeStdioAfterGrace(done <-chan struct{}, stdout, stderr io.Closer, d time.Duration) {
	select {
	case <-done:
	case <-time.After(d):
		_ = stdout.Close()
		_ = stderr.Close()
	}
}

func startError(err error, cred *syscall.Credential, startErrPrefix string) error {
	if cred != nil {
		return fmt.Errorf("%s as uid=%d gid=%d: %w (the daemon must run as root to drop privileges)", startErrPrefix, cred.Uid, cred.Gid, err)
	}
	return fmt.Errorf("%s: %w", startErrPrefix, err)
}

// shellArgs builds the interpreter's argv. `-e` stops a multi-line `run` at its
// first failing command, so it isn't recorded as a success. A prepended `set
// -e` would shift the line numbers in the shell's messages.
func shellArgs(shellPath, script string) []string {
	if model.ShellSupportsErrexit(shellPath) {
		return []string{"-e", "-c", script}
	}
	return []string{"-c", script}
}

// wrapScriptUmask sets the mask in the script, so only in the child.
// syscall.Umask is process-global and would race every other run. The value is
// digits only (checked at config load), so it can't inject anything.
func wrapScriptUmask(umask, script string) string {
	if umask == "" {
		return script
	}
	return "umask " + umask + "\n" + script
}

// appendArgTokens appends parameter tokens to a script, quoted for shellPath so
// an API-supplied value is never interpreted. A shell whose quoting RunWisp
// doesn't know refuses them.
//
// Trailing whitespace must go first: after a `run` block's final newline the
// tokens would be a command of their own, so the value `id` would run `id`.
func appendArgTokens(shellPath, script string, tokens []string) (string, error) {
	if len(tokens) == 0 {
		return script, nil
	}
	var b strings.Builder
	b.WriteString(strings.TrimRight(script, " \t\r\n"))
	for _, t := range tokens {
		q, ok := model.QuoteShellArg(shellPath, t)
		if !ok {
			return "", fmt.Errorf("shell %q does not take arg or option parameters: RunWisp cannot quote values for it safely", shellPath)
		}
		b.WriteByte(' ')
		b.WriteString(q)
	}
	return b.String(), nil
}

func exitCodeFromError(err error) int {
	if err == nil {
		return 0
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return exitErr.ExitCode()
	}
	return -1
}
