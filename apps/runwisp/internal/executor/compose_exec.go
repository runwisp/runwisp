// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/composespec"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// Exec mode (compose_service + run) uses `docker compose exec`, which Docker
// cannot cancel: killing the client leaves the command running. So a stop
// signals the command inside the container, and the client then exits on its
// own.

// runIDEnvKey marks every process of an exec run. RunWisp has no PID to signal
// in the container, so a stop finds the processes by this inherited variable.
const runIDEnvKey = "RUNWISP_RUN_ID"

// containerDownError means the target container is not running. The executor
// records it as model.ReasonContainerDown.
type containerDownError struct{ msg string }

func (e *containerDownError) Error() string { return e.msg }

func (b *ComposeBackend) startExec(ctx context.Context, task *model.Task, run *model.Run, ce *model.ComposeExecution) (*Process, error) {
	if err := b.checkRunning(ctx, ce); err != nil {
		return nil, err
	}
	args, err := buildComposeArgs(ce, task, run, b.fingerprint, "", b.podmanCompose)
	if err != nil {
		return nil, err
	}
	_, runID := runSlot(run)

	// Not cancelled with ctx: a signal to the client never reaches the command, so
	// execStop owns stopping the run.
	cmd := exec.CommandContext(context.WithoutCancel(ctx), b.dockerCmd, args...)
	cmd.Dir = ce.WorkingDir
	// As in Start: no daemon secrets, plus the values for the `-e KEY` flags.
	cmd.Env = append(buildProcessEnv(os.Environ()), podmanComposeQuiet)
	cmd.Env = append(cmd.Env, composeEnv(task, run)...)

	proc, err := startCmd(cmd, task.GracefulStopValue(), signalFromName(task.StopSignal), hostProcess{}, "start docker compose")
	if err != nil {
		return nil, err
	}
	// This is only the compose CLI; the workload runs in the container.
	proc.Pid, proc.Rusage = 0, nil

	s := &execStop{
		b:       b,
		ce:      ce,
		runID:   runID,
		signal:  cmp.Or(signalName(task.StopSignal), "TERM"),
		grace:   task.GracefulStopValue(),
		cleanup: composeHousekeepingTimeout,
		client:  proc.ForceKill,
		notices: make(chan string, 4),
		exited:  make(chan struct{}),
	}
	proc.Stdout = &eofReader{ReadCloser: proc.Stdout, done: sync.OnceFunc(func() { close(s.exited) })}
	proc.Notices = s.notices
	proc.ForceKill = func() {
		_ = s.kill("KILL")
		s.client()
	}
	go s.watch(ctx)
	return proc, nil
}

// checkRunning fails with a containerDownError when the service has no running
// container. When Docker can't tell, it lets the exec try.
func (b *ComposeBackend) checkRunning(ctx context.Context, ce *model.ComposeExecution) error {
	project := ce.ProjectName
	if project == "" {
		p, err := composespec.Load(ce.File, ce.Profiles, ce.EnvFile)
		if err != nil {
			return fmt.Errorf("read compose file: %w", err)
		}
		project = p.Name
	}
	// By label, since podman-compose doesn't take `compose ps SERVICE`.
	lookupCtx, cancel := context.WithTimeout(ctx, composeHousekeepingTimeout)
	defer cancel()
	out, err := exec.CommandContext(lookupCtx, b.dockerCmd, "ps", "-q",
		"--filter", "label="+composeProjectLabel+"="+project,
		"--filter", "label="+composeServiceLabel+"="+ce.Service).Output()
	if err != nil || strings.TrimSpace(string(out)) != "" {
		return nil
	}
	return &containerDownError{msg: notRunningMessage(project, ce, b.dockerCmd)}
}

// notRunningMessage explains a target with no running container. When the stack
// is up, the usual cause is a project resolved from the wrong directory (a
// compose file mounted into RunWisp's container at another path).
func notRunningMessage(project string, ce *model.ComposeExecution, dockerCmd string) string {
	if ce.File == "" {
		return fmt.Sprintf("No running %q container in compose project %q, the project RunWisp's own container belongs to. "+
			"Start that service, or check its name with `%s compose ps`.", ce.Service, project, dockerCmd)
	}
	return fmt.Sprintf("No running %q container in compose project %q (from %s). "+
		"Start the stack, or if it runs under another project name (see `%s ps -a`), "+
		"set that name as the top-level `name:` in the compose file.", ce.Service, project, ce.File, dockerCmd)
}

// eofReader calls done when its reader ends, and again on each later read.
type eofReader struct {
	io.ReadCloser
	done func()
}

func (r *eofReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if err != nil {
		r.done()
	}
	return n, err
}

type execStop struct {
	b       *ComposeBackend
	ce      *model.ComposeExecution
	runID   string
	signal  string // stop_signal without the SIG prefix, for `kill -s`
	grace   time.Duration
	cleanup time.Duration // bounds each step after the grace period
	client  func()        // SIGKILLs the local compose client
	// notices carries system lines about the stop. watch closes it once the
	// client's output has ended.
	notices chan string
	// exited closes when the client's output ends: the command exited, or the
	// client was killed.
	exited chan struct{}
}

// watch runs the stop ladder when ctx ends before the command does, then closes
// notices.
func (s *execStop) watch(ctx context.Context) {
	defer func() {
		<-s.exited
		close(s.notices)
	}()
	select {
	case <-s.exited:
		return
	case <-ctx.Done():
	}
	s.stop()
}

// stop is the stop_signal, graceful_stop, SIGKILL ladder inside the target
// container. If the command outlives it, RunWisp stops following it and says
// so.
func (s *execStop) stop() {
	if !s.signalRun(s.signal) {
		s.client()
		return
	}
	if waitClosed(s.exited, s.grace) {
		return
	}
	if !s.signalRun("KILL") {
		s.client()
		return
	}
	if !waitClosed(s.exited, s.cleanup) {
		s.notices <- fmt.Sprintf("The command in service %s did not exit after SIGKILL. "+
			"RunWisp stopped following it, but it may still be running there.", s.ce.Service)
		s.client()
	}
}

func (s *execStop) signalRun(sig string) bool {
	if err := s.kill(sig); err != nil {
		s.notices <- fmt.Sprintf("Could not send SIG%s to the command in service %s: %v. It may still be running there.",
			sig, s.ce.Service, err)
		return false
	}
	return true
}

// killScript sends signal $2 to every process whose environment holds
// RUNWISP_RUN_ID=$1 and prints how many it hit. It needs only sh, tr and grep,
// so it runs on busybox too, and skips itself.
const killScript = `n=0
for d in /proc/[0-9]*; do
	p=${d#/proc/}
	[ "$p" = "$$" ] && continue
	if tr '\000' '\n' < "$d/environ" 2>/dev/null | grep -qx "` + runIDEnvKey + `=$1"; then
		kill -s "$2" "$p" 2>/dev/null && n=$((n+1))
	fi
done
echo "$n"`

// kill runs killScript with a second `compose exec`, which picks the same
// container as the run's.
func (s *execStop) kill(sig string) error {
	if s.runID == "" {
		return fmt.Errorf("the run has no ID")
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.cleanup)
	defer cancel()
	args := append(composeProjectArgs(s.ce), "exec", "-T", s.ce.Service,
		composeExecShell, "-c", killScript, "sh", s.runID, sig)
	cmd := exec.CommandContext(ctx, s.b.dockerCmd, args...)
	cmd.Dir = s.ce.WorkingDir
	cmd.Env = append(buildProcessEnv(os.Environ()), podmanComposeQuiet)
	out, err := cmd.Output()
	if ee, ok := errors.AsType[*exec.ExitError](err); ok && len(ee.Stderr) > 0 {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(ee.Stderr)))
	}
	if err != nil {
		return err
	}
	slog.Debug("compose exec: signalled run", "service", s.ce.Service, "signal", sig, "processes", strings.TrimSpace(string(out)))
	return nil
}

// signalName is stop_signal as `kill -s` takes it: TERM, not SIGTERM. Empty for
// an unset or unknown signal.
func signalName(stopSignal string) string {
	canonical, ok := model.NormalizeSignalName(stopSignal)
	if !ok {
		return ""
	}
	return strings.TrimPrefix(canonical, "SIG")
}
