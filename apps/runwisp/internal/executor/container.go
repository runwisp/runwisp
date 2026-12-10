// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"log/slog"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// allowedVolumePrefixes lists host path prefixes that may be bind-mounted.
// Only /tmp and the current working directory are allowed by default.
var allowedVolumePrefixes = []string{
	"/tmp",
}

// containerCleanupTimeout bounds every Docker SDK call issued outside a run's
// own context: ContainerRemove/ImageRemove from Process.Cleanup, ContainerKill
// from ForceKill, and ContainerStop from the graceful-stop watcher. ForceKill
// runs under the task manager's lock (see forceKillSurvivors), so a hung
// Docker/Podman engine would otherwise freeze every task operation, not just
// shutdown. A var so tests can shrink it.
var containerCleanupTimeout = 10 * time.Second

// validateVolumeMount rejects host paths that are not under an allowed prefix.
// Symlinks are resolved to prevent bypass via indirection.
func validateVolumeMount(hostPath string) error {
	clean := filepath.Clean(hostPath)

	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		// If the path doesn't exist yet, use the cleaned path.
		resolved = clean
	}

	cwd, _ := os.Getwd()
	allowed := append(allowedVolumePrefixes, cwd)

	for _, prefix := range allowed {
		if resolved == prefix || strings.HasPrefix(resolved, prefix+"/") {
			return nil
		}
	}
	return fmt.Errorf("mounting %q is not allowed; only paths under /tmp or the working directory are permitted", hostPath)
}

// validateContainerExecution checks what can be checked without the engine:
// every volume's host path, and every port mapping (an out-of-range port would
// otherwise panic in network.MustParsePort).
func validateContainerExecution(ctr *model.ContainerExecution) error {
	for _, vol := range ctr.Volumes {
		if err := validateVolumeMount(vol.Host); err != nil {
			return fmt.Errorf("container volume mount rejected: %w", err)
		}
	}
	for _, p := range ctr.Ports {
		if p.Container < 1 || p.Container > 65535 || p.Host < 0 || p.Host > 65535 {
			return fmt.Errorf("container port mapping %d:%d rejected: port out of range", p.Host, p.Container)
		}
		switch strings.ToLower(p.Protocol) {
		case "", "tcp", "udp", "sctp":
		default:
			return fmt.Errorf("container port mapping %d:%d rejected: unknown protocol %q", p.Host, p.Container, p.Protocol)
		}
	}
	return nil
}

// dockerClient abstracts the Docker SDK methods used by ContainerBackend for testability.
type dockerClient interface {
	ImageBuild(ctx context.Context, buildContext io.Reader, options client.ImageBuildOptions) (client.ImageBuildResult, error)
	ContainerCreate(ctx context.Context, options client.ContainerCreateOptions) (client.ContainerCreateResult, error)
	ContainerAttach(ctx context.Context, containerID string, options client.ContainerAttachOptions) (client.ContainerAttachResult, error)
	ContainerStart(ctx context.Context, containerID string, options client.ContainerStartOptions) (client.ContainerStartResult, error)
	ContainerWait(ctx context.Context, containerID string, options client.ContainerWaitOptions) client.ContainerWaitResult
	ContainerStop(ctx context.Context, containerID string, options client.ContainerStopOptions) (client.ContainerStopResult, error)
	ContainerKill(ctx context.Context, containerID string, options client.ContainerKillOptions) (client.ContainerKillResult, error)
	ContainerRemove(ctx context.Context, containerID string, options client.ContainerRemoveOptions) (client.ContainerRemoveResult, error)
	ImageRemove(ctx context.Context, imageRef string, options client.ImageRemoveOptions) (client.ImageRemoveResult, error)
}

// ContainerBackend executes tasks inside Docker containers using the Docker SDK.
type ContainerBackend struct {
	docker  dockerClient
	builder *ImageBuilder
}

// NewContainerBackend tries the environment-configured host first (DOCKER_HOST),
// then falls back to well-known socket paths including the Podman Docker-compatible socket.
func NewContainerBackend(ctx context.Context) (*ContainerBackend, error) {
	// If DOCKER_HOST is set, try only that.
	if os.Getenv("DOCKER_HOST") != "" {
		return tryDockerClient(ctx)
	}

	// Try the default Docker socket first.
	if cli, err := tryDockerClient(ctx); err == nil {
		return cli, nil
	}

	// Fall back to well-known Podman socket paths.
	uid := os.Getuid()
	candidates := []string{
		fmt.Sprintf("/run/user/%d/podman/podman.sock", uid), // rootless Podman
		"/run/podman/podman.sock",                           // rootful Podman
	}

	var lastErr error
	for _, sock := range candidates {
		if _, err := os.Stat(sock); err != nil {
			continue
		}
		host := "unix://" + sock
		cli, err := client.NewClientWithOpts(
			client.WithHost(host),
			client.WithAPIVersionNegotiation(),
		)
		if err != nil {
			lastErr = fmt.Errorf("create client for %s: %w", sock, err)
			continue
		}
		if _, err := cli.Ping(ctx, client.PingOptions{}); err != nil {
			cli.Close()
			lastErr = fmt.Errorf("daemon at %s unreachable: %w", sock, err)
			continue
		}
		return newContainerBackend(cli), nil
	}

	if lastErr != nil {
		return nil, lastErr
	}
	return nil, fmt.Errorf("no Docker or Podman daemon found; install Docker or enable the Podman socket (systemctl --user enable --now podman.socket)")
}

// tryDockerClient attempts to connect using the default Docker client options.
func tryDockerClient(ctx context.Context) (*ContainerBackend, error) {
	cli, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		return nil, fmt.Errorf("create docker client: %w", err)
	}

	if _, err := cli.Ping(ctx, client.PingOptions{}); err != nil {
		cli.Close()
		return nil, fmt.Errorf("docker daemon unreachable: %w", err)
	}

	return newContainerBackend(cli), nil
}

// newContainerBackend wraps a connected Docker client; the image builder shares it.
func newContainerBackend(docker dockerClient) *ContainerBackend {
	return &ContainerBackend{docker: docker, builder: &ImageBuilder{docker: docker}}
}

func (b *ContainerBackend) Start(ctx context.Context, task *model.Task, run *model.Run, def model.ExecutionDef) (*Process, error) {
	ctr, ok := def.(*model.ContainerExecution)
	if !ok {
		return nil, fmt.Errorf("ContainerBackend received non-container execution: %s", def.ExecType())
	}

	// Everything checkable without the engine is checked before the build, so
	// a spec that can't run fails at once instead of after a full build.
	if err := validateContainerExecution(ctr); err != nil {
		return nil, err
	}

	imageTag, err := b.builder.Build(ctx, ctr)
	if err != nil {
		return nil, err
	}

	containerID, attachResp, err := b.createAndStartContainer(ctx, imageTag, ctr, task, run)
	if err != nil {
		// Detached: a start that failed because ctx was cancelled must still
		// remove the image.
		b.builder.Remove(context.WithoutCancel(ctx), imageTag)
		return nil, err
	}

	stdoutPR, stderrPR := demuxAttachStream(attachResp)

	// Capture the cleanup budget once: the closures below outlive Start and must
	// not re-read the package var, which tests mutate.
	cleanupTimeout := containerCleanupTimeout

	// closeAttach severs our end of the hijacked attach connection, which makes
	// the StdCopy pump in demuxAttachStream close the stdout/stderr pipes the
	// executor's stream capture is blocked on. A wedged engine never EOFs that
	// stream, so without it the run would hang before reaching Process.Wait.
	// Guarded so the give-up path and Cleanup can both call it.
	var attachOnce sync.Once
	closeAttach := func() { attachOnce.Do(func() { attachResp.Close() }) }

	// waitCtx decouples ContainerWait from the run ctx so a stop/timeout runs the
	// signal ladder below instead of an instant force-remove. cancelWait is the
	// escape hatch for an engine that never reports the exit: the give-up path
	// cancels it so the run still finalizes with a terminal status.
	waitCtx, cancelWait := context.WithCancel(context.WithoutCancel(ctx))
	waitFn := b.waitFunc(waitCtx, containerID)

	done := make(chan struct{})
	var doneOnce sync.Once
	closeDone := func() { doneOnce.Do(func() { close(done) }) }

	// forceKill SIGKILLs the container (bounded), then tears down the local
	// stream + wait so the run finalizes even if the engine never confirms the
	// kill. It is both the shutdown fast path (skips the graceful window) and the
	// watcher's final escalation step; both may call it, so every step is
	// idempotent. It runs under the task manager's lock via forceKillSurvivors,
	// so it never blocks beyond the bounded ContainerKill.
	forceKill := func() {
		killCtx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cancel()
		if _, err := b.docker.ContainerKill(killCtx, containerID, client.ContainerKillOptions{Signal: "SIGKILL"}); err != nil {
			slog.Warn("Failed to kill container", "id", containerID, "err", err)
		}
		closeAttach()
		cancelWait()
	}

	go func() {
		select {
		case <-ctx.Done():
		case <-done:
			return
		}
		// Execute cancels ctx on return after done is closed, so both channels
		// can be ready and select picks at random. Re-check done so a run that
		// already exited never stops a container Cleanup has already removed.
		select {
		case <-done:
			return
		default:
		}
		// A stop/timeout/shutdown asked the run to end. Run Docker's native
		// graceful ladder first (stop_signal, then SIGKILL after graceful_stop);
		// if the container still hasn't exited afterwards (a wedged engine),
		// escalate to a direct kill plus local teardown so the run can't hang.
		b.gracefulStopContainer(containerID, task, cleanupTimeout)
		if waitClosed(done, cleanupTimeout) {
			return
		}
		forceKill()
	}()

	return &Process{
		Stdout: stdoutPR,
		Stderr: stderrPR,
		Wait: func() (int, error) {
			code, waitErr := waitFn()
			closeDone()
			return code, waitErr
		},
		ForceKill: forceKill,
		Cleanup: func() {
			closeDone()
			cancelWait()
			closeAttach()
			cleanupCtx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
			defer cancel()
			b.removeContainer(cleanupCtx, containerID)
			b.builder.Remove(cleanupCtx, imageTag)
		},
	}, nil
}

// waitClosed reports whether done is closed within d. Used by the container
// stop watcher to decide whether Docker's graceful ladder actually stopped the
// container before escalating to a force kill.
func waitClosed(done <-chan struct{}, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// gracefulStopContainer sends the task's stop_signal to the container and lets
// Docker force-kill it after the graceful_stop window (its native ladder:
// signal, wait Timeout seconds, then SIGKILL). A non-positive graceful_stop maps
// to Timeout=0 (immediate kill), matching the shell ladder.
func (b *ContainerBackend) gracefulStopContainer(containerID string, task *model.Task, cleanupTimeout time.Duration) {
	opts := client.ContainerStopOptions{}
	if sig, ok := model.NormalizeSignalName(task.StopSignal); ok {
		opts.Signal = sig
	}
	secs := gracefulStopSeconds(task.GracefulStopValue())
	opts.Timeout = &secs
	// The call blocks for the graceful_stop window by design; cleanupTimeout is
	// added on top as a margin against an engine that never honours its own
	// timeout, and must never cut the configured window short.
	stopCtx, cancel := context.WithTimeout(context.Background(), time.Duration(secs)*time.Second+cleanupTimeout)
	defer cancel()
	if _, err := b.docker.ContainerStop(stopCtx, containerID, opts); err != nil {
		slog.Warn("Failed to stop container gracefully", "id", containerID, "err", err)
	}
}

// gracefulStopSeconds converts a graceful_stop Duration to Docker's whole-second
// stop timeout, rounding up so a sub-second window still grants one second of
// grace rather than collapsing to an immediate kill.
func gracefulStopSeconds(d time.Duration) int {
	if d <= 0 {
		return 0
	}
	return int((d + time.Second - 1) / time.Second)
}

// createAndStartContainer configures, creates, attaches to, and starts the
// container. On any failure it removes the container it created; the caller
// removes the image. It returns the container ID and the live attach response
// on success.
func (b *ContainerBackend) createAndStartContainer(ctx context.Context, imageTag string, ctr *model.ContainerExecution, task *model.Task, run *model.Run) (string, client.ContainerAttachResult, error) {
	containerConfig, hostConfig := b.buildContainerConfig(imageTag, ctr, task, run)

	// Cleanup must run on a context detached from ctx: a start that fails
	// *because* ctx was cancelled (timeout, manager stop) would otherwise pass
	// the already-cancelled ctx to ContainerRemove, which returns immediately
	// and leaks the container. WithoutCancel keeps ctx's values but is never
	// cancelled itself.
	cleanupCtx := context.WithoutCancel(ctx)

	created, err := b.docker.ContainerCreate(ctx, client.ContainerCreateOptions{
		Config:     containerConfig,
		HostConfig: hostConfig,
	})
	if err != nil {
		return "", client.ContainerAttachResult{}, fmt.Errorf("container create: %w", err)
	}

	containerID := created.ID

	// Attach to get stdout/stderr before starting.
	attachResp, err := b.docker.ContainerAttach(ctx, containerID, client.ContainerAttachOptions{
		Stream: true,
		Stdout: true,
		Stderr: true,
	})
	if err != nil {
		b.removeContainer(cleanupCtx, containerID)
		if port, inUse := hostPortInUse(ctr.Ports); inUse {
			return "", client.ContainerAttachResult{}, fmt.Errorf("container attach: host port %d is already in use: %w", port, err)
		}
		return "", client.ContainerAttachResult{}, fmt.Errorf("container attach: %w", err)
	}

	if _, err := b.docker.ContainerStart(ctx, containerID, client.ContainerStartOptions{}); err != nil {
		attachResp.Close()
		b.removeContainer(cleanupCtx, containerID)
		return "", client.ContainerAttachResult{}, fmt.Errorf("container start: %w", err)
	}

	return containerID, attachResp, nil
}

// hostPortInUse returns the first tcp or udp host port in ports that is
// already bound on this host. Podman reports a host port clash only as a
// failed attach ("unable to upgrade to tcp, received 500": the client drops
// the error body), so a failed attach checks for one itself.
func hostPortInUse(ports []model.PortMapping) (int, bool) {
	for _, p := range ports {
		if p.Host == 0 {
			continue
		}
		addr := ":" + strconv.Itoa(p.Host)
		var err error
		switch strings.ToLower(p.Protocol) {
		case "", "tcp":
			var l net.Listener
			if l, err = net.Listen("tcp", addr); err == nil {
				l.Close()
			}
		case "udp":
			var c net.PacketConn
			if c, err = net.ListenPacket("udp", addr); err == nil {
				c.Close()
			}
		}
		if errors.Is(err, syscall.EADDRINUSE) {
			return p.Host, true
		}
	}
	return 0, false
}

// demuxAttachStream demultiplexes the Docker attach stream into separate
// stdout/stderr readers. Without a TTY, Docker frames each chunk with an 8-byte
// header (stream type + size).
func demuxAttachStream(attachResp client.ContainerAttachResult) (io.ReadCloser, io.ReadCloser) {
	stdoutPR, stdoutPW := io.Pipe()
	stderrPR, stderrPW := io.Pipe()
	go func() {
		_, err := stdcopy.StdCopy(stdoutPW, stderrPW, attachResp.Reader)
		stdoutPW.CloseWithError(err)
		stderrPW.CloseWithError(err)
	}()
	return stdoutPR, stderrPR
}

// waitFunc returns the Process.Wait callback that blocks on container exit and
// reports its status code.
func (b *ContainerBackend) waitFunc(ctx context.Context, containerID string) func() (int, error) {
	return func() (int, error) {
		waitRes := b.docker.ContainerWait(ctx, containerID, client.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
		statusCh, errCh := waitRes.Result, waitRes.Error
		for {
			select {
			case err := <-errCh:
				if err != nil {
					return -1, err
				}
				errCh = nil // already drained, ignore further reads
			case status := <-statusCh:
				return int(status.StatusCode), nil
			}
		}
	}
}

func (b *ContainerBackend) removeContainer(ctx context.Context, containerID string) {
	if _, err := b.docker.ContainerRemove(ctx, containerID, client.ContainerRemoveOptions{Force: true}); err != nil {
		slog.Warn("Failed to remove container", "id", containerID, "err", err)
	}
}

func (b *ContainerBackend) buildContainerConfig(imageTag string, ctr *model.ContainerExecution, task *model.Task, run *model.Run) (*container.Config, *container.HostConfig) {
	ctrEnv := make(map[string]string, len(ctr.Env))
	for _, kv := range ctr.Env {
		ctrEnv[kv.Key] = kv.Value
	}
	// Overlay Task.Env, Task.Secrets, then env-kind per-run params on top of the
	// container-execution env, matching the shell backend's precedence. Only env
	// params apply: the image entrypoint is not an argv we control.
	//
	// ctr.Env is the execution's own declared vars, not the daemon's process
	// env, so it goes in as a layer rather than as buildProcessEnv's parent
	// (which strips RUNWISP_* keys).
	var paramEnv map[string]string
	var taskEnv, taskSecrets map[string]string
	if task != nil {
		taskEnv = task.Env
		taskSecrets = task.Secrets
		if run != nil {
			paramEnv = model.ParamEnvLayer(task.Parameters, run.Params)
		}
	}
	env := buildProcessEnv(nil, InstanceIndexEnv(run), ctrEnv, taskEnv, taskSecrets, paramEnv)

	exposedPorts := network.PortSet{}
	portBindings := network.PortMap{}
	for _, p := range ctr.Ports {
		proto := strings.ToLower(p.Protocol)
		if proto == "" {
			proto = "tcp"
		}
		containerPort := network.MustParsePort(strconv.Itoa(p.Container) + "/" + proto)
		exposedPorts[containerPort] = struct{}{}
		portBindings[containerPort] = []network.PortBinding{
			{HostPort: strconv.Itoa(p.Host)},
		}
	}

	mounts := make([]mount.Mount, 0, len(ctr.Volumes))
	for _, vol := range ctr.Volumes {
		mounts = append(mounts, mount.Mount{
			Type:     mount.TypeBind,
			Source:   vol.Host,
			Target:   vol.Container,
			ReadOnly: vol.ReadOnly,
		})
	}

	containerCfg := &container.Config{
		Image:        imageTag,
		Env:          env,
		ExposedPorts: exposedPorts,
	}

	hostCfg := &container.HostConfig{
		PortBindings: portBindings,
		Mounts:       mounts,
		Privileged:   false,
		SecurityOpt:  []string{"no-new-privileges:true"},
		CapDrop:      []string{"SYS_ADMIN", "SYS_PTRACE", "SYS_RAWIO", "SYS_MODULE", "NET_ADMIN", "DAC_OVERRIDE", "MKNOD", "AUDIT_WRITE", "SETFCAP"},
	}

	return containerCfg, hostCfg
}
