// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/runwisp/runwisp/apps/runwisp/internal/composespec"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// Exec mode (compose_service + run) runs the command in the service's running
// container through the Docker API, the way `docker compose exec` does, rather
// than through the CLI. So the plain RunWisp image, with only the Docker socket
// mounted, can schedule jobs in the stack's containers, and a stop or timeout
// can reach the command inside the container (see execRun.stop).

// runIDEnvKey marks every process of an exec run inside the target container.
// The Docker API cannot signal an exec'd process, and the host PID it reports
// is useless from inside RunWisp's own container, so a stop finds the run's
// processes by this variable instead. Children inherit it, so the whole tree is
// found.
const runIDEnvKey = "RUNWISP_RUN_ID"

// More of Compose's labels on the containers it creates (see
// composeProjectLabel).
const (
	composeOneoffLabel = "com.docker.compose.oneoff"
	composeNumberLabel = "com.docker.compose.container-number"
)

// execClient is the part of the Docker API exec mode uses.
type execClient interface {
	ContainerList(ctx context.Context, options client.ContainerListOptions) (client.ContainerListResult, error)
	ContainerInspect(ctx context.Context, containerID string, options client.ContainerInspectOptions) (client.ContainerInspectResult, error)
	ExecCreate(ctx context.Context, containerID string, options client.ExecCreateOptions) (client.ExecCreateResult, error)
	ExecAttach(ctx context.Context, execID string, options client.ExecAttachOptions) (client.ExecAttachResult, error)
	ExecInspect(ctx context.Context, execID string, options client.ExecInspectOptions) (client.ExecInspectResult, error)
}

// containerDownError is a start failure because the target container is not
// running. The executor records it as model.ReasonContainerDown.
type containerDownError struct{ msg string }

func (e *containerDownError) Error() string { return e.msg }

// execTarget is the running container an exec run goes into.
type execTarget struct{ id, name string }

// api returns the Docker API client, connecting on first use. Only a success
// is cached, so an engine that is still starting is retried by the next run.
func (b *ComposeBackend) api(ctx context.Context) (execClient, error) {
	b.apiMu.Lock()
	defer b.apiMu.Unlock()
	if b.apiClient == nil {
		connect := b.connect
		if connect == nil {
			connect = func(ctx context.Context) (execClient, error) { return connectDocker(ctx) }
		}
		probeCtx, cancel := context.WithTimeout(ctx, containerConnectTimeout)
		defer cancel()
		cli, err := connect(probeCtx)
		if err != nil {
			return nil, err
		}
		b.apiClient = cli
	}
	return b.apiClient, nil
}

// startExec runs ce's command in the service's running container.
func (b *ComposeBackend) startExec(ctx context.Context, task *model.Task, run *model.Run, ce *model.ComposeExecution) (*Process, error) {
	cli, err := b.api(ctx)
	if err != nil {
		return nil, fmt.Errorf("docker unavailable: %w (mount /var/run/docker.sock or set DOCKER_HOST)", err)
	}
	project, err := b.execProject(ctx, cli, ce)
	if err != nil {
		return nil, err
	}
	target, err := findExecTarget(ctx, cli, project, ce)
	if err != nil {
		return nil, err
	}

	instanceIndex, runID := 0, ""
	var runParams map[string]string
	if run != nil {
		instanceIndex, runID, runParams = run.InstanceIndex, run.ID, run.Params
	}
	env := composeEnv(task, run, instanceIndex)
	if runID != "" {
		env = append(env, runIDEnvKey+"="+runID)
	}
	// Through `sh -e` for the same reason the host shell backend does it
	// (see shellArgs): a multi-line script whose middle line fails must fail
	// the run. The target container needs a POSIX sh, which every image with
	// a shell has. composeExecShell is POSIX, so appendArgTokens cannot refuse.
	script, _ := appendArgTokens(composeExecShell, ce.Command, model.ParamArgTokens(task.Parameters, runParams))

	created, err := cli.ExecCreate(ctx, target.id, client.ExecCreateOptions{
		AttachStdout: true,
		AttachStderr: true,
		Env:          env,
		Cmd:          []string{composeExecShell, "-e", "-c", script},
	})
	if err != nil {
		return nil, fmt.Errorf("exec in %s: %w", target.name, err)
	}
	attach, err := cli.ExecAttach(ctx, created.ID, client.ExecAttachOptions{})
	if err != nil {
		return nil, fmt.Errorf("exec in %s: %w", target.name, err)
	}

	e := &execRun{
		cli:     cli,
		target:  target,
		execID:  created.ID,
		runID:   runID,
		signal:  cmp.Or(signalName(task.StopSignal), "TERM"),
		grace:   task.GracefulStopValue(),
		cleanup: containerCleanupTimeout,
		attach:  attach.HijackedResponse,
		notices: make(chan string, 4),
		pumped:  make(chan struct{}),
	}
	stdout, stderr := e.pump()
	go e.watch(ctx)

	return &Process{
		Stdout:    stdout,
		Stderr:    stderr,
		Notices:   e.notices,
		Wait:      e.wait,
		ForceKill: e.forceKill,
		Cleanup:   e.closeAttach,
	}, nil
}

// execProject is the compose project the target service runs in: the one
// named on the unit, the one RunWisp's own container belongs to when the unit
// has no compose file, or the one compose resolves from the file (its `name:`,
// COMPOSE_PROJECT_NAME, or its directory).
func (b *ComposeBackend) execProject(ctx context.Context, cli execClient, ce *model.ComposeExecution) (string, error) {
	switch {
	case ce.ProjectName != "":
		return ce.ProjectName, nil
	case ce.File == "":
		return b.ownProject(ctx, cli)
	}
	p, err := composespec.Load(ce.File, ce.Profiles, ce.EnvFile)
	if err != nil {
		return "", fmt.Errorf("read compose file: %w", err)
	}
	return p.Name, nil
}

// findExecTarget picks the service's running container, the first replica as
// `docker compose exec` does. None running is a containerDownError.
//
// One-off containers (`compose run`, including RunWisp's own run-mode ones) are
// dropped here rather than by a oneoff=False filter, because podman-compose
// doesn't set that label on the service's containers.
func findExecTarget(ctx context.Context, cli execClient, project string, ce *model.ComposeExecution) (execTarget, error) {
	list, err := cli.ContainerList(ctx, client.ContainerListOptions{
		Filters: make(client.Filters).
			Add("label", composeProjectLabel+"="+project).
			Add("label", composeServiceLabel+"="+ce.Service).
			Add("status", "running"),
	})
	if err != nil {
		return execTarget{}, fmt.Errorf("list containers: %w", err)
	}
	items := slices.DeleteFunc(slices.Clone(list.Items), func(c container.Summary) bool {
		return strings.EqualFold(c.Labels[composeOneoffLabel], "true")
	})
	if len(items) == 0 {
		return execTarget{}, &containerDownError{msg: notRunningMessage(project, ce)}
	}
	slices.SortFunc(items, func(a, b container.Summary) int {
		return cmpReplica(a.Labels[composeNumberLabel], b.Labels[composeNumberLabel])
	})
	c := items[0]
	name := c.ID
	if len(c.Names) > 0 {
		name = strings.TrimPrefix(c.Names[0], "/")
	}
	return execTarget{id: c.ID, name: name}, nil
}

// cmpReplica orders compose container numbers numerically, unnumbered last.
func cmpReplica(a, b string) int {
	ai, aErr := strconv.Atoi(a)
	bi, bErr := strconv.Atoi(b)
	switch {
	case aErr != nil && bErr != nil:
		return strings.Compare(a, b)
	case aErr != nil:
		return 1
	case bErr != nil:
		return -1
	}
	return ai - bi
}

// notRunningMessage explains a target with no running container. A project
// resolved from the wrong directory (the compose file mounted into the RunWisp
// container at another path) is the usual cause when the stack is up.
func notRunningMessage(project string, ce *model.ComposeExecution) string {
	if ce.File == "" {
		return fmt.Sprintf("No running %q container in compose project %q, the project RunWisp's own container belongs to. "+
			"Start that service, or check its name with `docker compose ps`.", ce.Service, project)
	}
	return fmt.Sprintf("No running %q container in compose project %q (from %s). "+
		"Start the stack, or if it runs under another project name (see `docker compose ls`), "+
		"set that name as the top-level `name:` in the compose file.", ce.Service, project, ce.File)
}

// execRun is one exec'd command: its output pump, stop ladder, and exit.
type execRun struct {
	cli    execClient
	target execTarget
	execID string
	runID  string
	signal string // stop_signal without the SIG prefix, for `kill -s`
	grace  time.Duration
	// cleanup bounds each Docker call of the stop ladder and the exit-code
	// read, captured at start because tests shrink the package var.
	cleanup time.Duration
	attach  client.HijackedResponse

	attachOnce sync.Once
	// cut is set once RunWisp stopped following the command (closeAttach),
	// which may then still be running: wait doesn't wait for its exit.
	cut atomic.Bool
	// notices carries system lines about the stop ladder. It is closed once
	// the output pump has ended and watch has returned, so no line is lost.
	notices chan string
	// pumped closes when the output stream ends: the command and everything
	// holding its output have exited, or closeAttach cut the stream.
	pumped chan struct{}
}

// pump demultiplexes the exec's output into stdout and stderr.
func (e *execRun) pump() (io.ReadCloser, io.ReadCloser) {
	stdoutPR, stdoutPW := io.Pipe()
	stderrPR, stderrPW := io.Pipe()
	go func() {
		_, err := stdcopy.StdCopy(stdoutPW, stderrPW, e.attach.Reader)
		stdoutPW.CloseWithError(err)
		stderrPW.CloseWithError(err)
		close(e.pumped)
	}()
	return stdoutPR, stderrPR
}

func (e *execRun) closeAttach() {
	e.cut.Store(true)
	e.attachOnce.Do(e.attach.Close)
}

// watch runs the stop ladder when ctx ends (a stop, timeout or shutdown)
// before the command does, then closes notices.
func (e *execRun) watch(ctx context.Context) {
	defer func() {
		<-e.pumped
		close(e.notices)
	}()
	select {
	case <-e.pumped:
		return
	case <-ctx.Done():
	}
	e.stop()
}

// stop is the SIGTERM, graceful_stop, SIGKILL ladder of the shell backend,
// applied inside the target container. If the command still holds its output
// open after SIGKILL, RunWisp stops following it and says so.
func (e *execRun) stop() {
	if !e.signalRun(e.signal) {
		e.closeAttach()
		return
	}
	if waitClosed(e.pumped, e.grace) {
		return
	}
	if !e.signalRun("KILL") {
		e.closeAttach()
		return
	}
	if !waitClosed(e.pumped, e.cleanup) {
		e.notices <- fmt.Sprintf("The command in container %s did not exit after SIGKILL. "+
			"RunWisp stopped following it, but it may still be running there.", e.target.name)
		e.closeAttach()
	}
}

// forceKill is the daemon shutdown's fast path: SIGKILL, then stop following.
func (e *execRun) forceKill() {
	e.signalRun("KILL")
	e.closeAttach()
}

// killScript signals every process in the container whose environment holds
// RUNWISP_RUN_ID=$1, with signal $2, and prints how many it signalled. It
// needs only sh, tr and grep, so it runs on busybox and on full distros. It
// skips itself; its pipeline's processes don't carry the marker.
const killScript = `n=0
for d in /proc/[0-9]*; do
	p=${d#/proc/}
	[ "$p" = "$$" ] && continue
	if tr '\000' '\n' < "$d/environ" 2>/dev/null | grep -qx "` + runIDEnvKey + `=$1"; then
		kill -s "$2" "$p" 2>/dev/null && n=$((n+1))
	fi
done
echo "$n"`

// signalRun sends sig to the run's processes inside the container. It reports
// false when it could not (no run ID, or the exec failed), after saying why in
// the run log.
func (e *execRun) signalRun(sig string) bool {
	if e.runID == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), e.cleanup)
	defer cancel()
	out, err := execOutput(ctx, e.cli, e.target.id, []string{composeExecShell, "-c", killScript, "sh", e.runID, sig})
	if err != nil {
		e.notices <- fmt.Sprintf("Could not send SIG%s to the command in container %s: %v. It may still be running there.",
			sig, e.target.name, err)
		return false
	}
	slog.Debug("compose exec: signalled run", "container", e.target.name, "signal", sig, "processes", strings.TrimSpace(out))
	return true
}

// wait reports the exit code once the output stream has ended.
func (e *execRun) wait() (int, error) {
	<-e.pumped
	ctx, cancel := context.WithTimeout(context.Background(), e.cleanup)
	defer cancel()
	// The stream can end a moment before Docker records the exit.
	for {
		res, err := e.cli.ExecInspect(ctx, e.execID, client.ExecInspectOptions{})
		if err != nil {
			return -1, err
		}
		if !res.Running {
			return res.ExitCode, nil
		}
		if e.cut.Load() {
			return -1, nil
		}
		select {
		case <-ctx.Done():
			return -1, errors.New("the command in container " + e.target.name + " did not report an exit code")
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// execOutput runs cmd in container id and returns its stdout. A non-zero exit
// is an error carrying its stderr.
func execOutput(ctx context.Context, cli execClient, id string, cmd []string) (string, error) {
	created, err := cli.ExecCreate(ctx, id, client.ExecCreateOptions{AttachStdout: true, AttachStderr: true, Cmd: cmd})
	if err != nil {
		return "", err
	}
	attach, err := cli.ExecAttach(ctx, created.ID, client.ExecAttachOptions{})
	if err != nil {
		return "", err
	}
	defer attach.Close()
	var stdout, stderr bytes.Buffer
	copied := make(chan error, 1)
	go func() {
		_, err := stdcopy.StdCopy(&stdout, &stderr, attach.Reader)
		copied <- err
	}()
	select {
	case err = <-copied:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	if err != nil {
		return "", err
	}
	res, err := cli.ExecInspect(ctx, created.ID, client.ExecInspectOptions{})
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("exit %d: %s", res.ExitCode, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// signalName is stop_signal as `kill -s` takes it: TERM, not SIGTERM. Empty
// for an unset or unknown signal.
func signalName(stopSignal string) string {
	canonical, ok := model.NormalizeSignalName(stopSignal)
	if !ok {
		return ""
	}
	return strings.TrimPrefix(canonical, "SIG")
}
