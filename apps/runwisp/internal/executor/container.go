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
	"sync/atomic"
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
// own context: ContainerRemove from Process.Cleanup, ContainerKill
// from ForceKill, and ContainerStop from the graceful-stop watcher. ForceKill
// runs under the task manager's lock (see forceKillSurvivors), so a hung
// Docker/Podman engine would otherwise freeze every task operation, not just
// shutdown. A var so tests can shrink it.
var containerCleanupTimeout = 10 * time.Second

// validateVolumeMount rejects host paths that are not under an allowed prefix.
// Symlinks are resolved on both sides to prevent bypass via indirection while
// still allowing a symlinked /tmp (macOS) or working directory.
func validateVolumeMount(hostPath string) error {
	clean := filepath.Clean(hostPath)

	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		// If the path doesn't exist yet, use the cleaned path.
		resolved = clean
	}

	cwd, _ := os.Getwd()
	allowed := append(append([]string(nil), allowedVolumePrefixes...), cwd)
	for _, prefix := range allowed {
		if prefix == "" {
			continue
		}
		cleanPrefix := filepath.Clean(prefix)
		if pathWithin(resolved, cleanPrefix) {
			return nil
		}
		if realPrefix, err := filepath.EvalSymlinks(cleanPrefix); err == nil &&
			pathWithin(resolved, realPrefix) {
			return nil
		}
	}
	return fmt.Errorf("mounting %q is not allowed; only paths under /tmp or the working directory are permitted", hostPath)
}

// pathWithin reports whether path is prefix itself or below it. The filesystem
// root never matches: a daemon started by an init system runs with / as its
// working directory, and that must not make every host path mountable.
func pathWithin(path, prefix string) bool {
	if prefix == string(filepath.Separator) {
		return false
	}
	return path == prefix || strings.HasPrefix(path, prefix+string(filepath.Separator))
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
	ImagePrune(ctx context.Context, options client.ImagePruneOptions) (client.ImagePruneResult, error)
	ImageRemove(ctx context.Context, imageRef string, options client.ImageRemoveOptions) (client.ImageRemoveResult, error)
}

// ContainerBackend executes tasks inside Docker containers using the Docker SDK.
// scope is the daemon's fingerprint, which keeps its image tags apart from
// another daemon's on a shared engine.
type ContainerBackend struct {
	docker  dockerClient
	builder *ImageBuilder
	scope   string
}

// NewContainerBackend tries the environment-configured host first (DOCKER_HOST),
// then falls back to well-known socket paths including the Podman Docker-compatible socket.
func NewContainerBackend(ctx context.Context, scope string) (*ContainerBackend, error) {
	// If DOCKER_HOST is set, try only that.
	if os.Getenv("DOCKER_HOST") != "" {
		return tryDockerClient(ctx, scope)
	}

	// Try the default Docker socket first.
	if cli, err := tryDockerClient(ctx, scope); err == nil {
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
		cli, err := client.New(client.WithHost(host))
		if err != nil {
			lastErr = fmt.Errorf("create client for %s: %w", sock, err)
			continue
		}
		if _, err := cli.Ping(ctx, client.PingOptions{}); err != nil {
			cli.Close()
			lastErr = fmt.Errorf("daemon at %s unreachable: %w", sock, err)
			continue
		}
		return newContainerBackend(cli, scope), nil
	}

	if lastErr != nil {
		return nil, lastErr
	}
	return nil, fmt.Errorf("no Docker or Podman daemon found; install Docker or enable the Podman socket (systemctl --user enable --now podman.socket)")
}

// tryDockerClient attempts to connect using the default Docker client options.
func tryDockerClient(ctx context.Context, scope string) (*ContainerBackend, error) {
	cli, err := client.New(client.FromEnv)
	if err != nil {
		return nil, fmt.Errorf("create docker client: %w", err)
	}

	if _, err := cli.Ping(ctx, client.PingOptions{}); err != nil {
		cli.Close()
		return nil, fmt.Errorf("docker daemon unreachable: %w", err)
	}

	return newContainerBackend(cli, scope), nil
}

// newContainerBackend wraps a connected Docker client; the image builder shares it.
func newContainerBackend(docker dockerClient, scope string) *ContainerBackend {
	return &ContainerBackend{docker: docker, builder: &ImageBuilder{docker: docker}, scope: scope}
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

	// The built image is kept after the run, under the task's tag, as the
	// layer cache for its next run; Build prunes the ones it supersedes.
	imageID, err := b.builder.Build(ctx, ctr, imageTag(b.scope, task.Name))
	if err != nil {
		return nil, err
	}

	containerID, attachResp, err := b.createAndStartContainer(ctx, imageID, ctr, task, run)
	if err != nil {
		return nil, err
	}

	// The task's timeout starts now that the container runs: the build before
	// it is bounded only by a stop (model.Task.WithTimeout leaves a container
	// run's ctx without a deadline for this). runCtx is what the watcher below
	// stops the container on; timedOut records that the deadline did it, for
	// Process.EndReason, since the run's own ctx never sees this one expire.
	runCtx, cancelTimeout := withTimeoutFromNow(ctx, task)
	var timedOut atomic.Bool

	// Capture the cleanup budget once: the closures below outlive Start and must
	// not re-read the package var, which tests mutate.
	cleanupTimeout := containerCleanupTimeout

	// closeAttach severs our end of the hijacked attach connection, which ends
	// the StdCopy in Process.Output the executor's output capture is blocked
	// on. A wedged engine never EOFs that stream, so without it the run would
	// hang before reaching Process.Wait.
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
		case <-runCtx.Done():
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
		if ctx.Err() == nil {
			timedOut.Store(true)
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
		// Without a TTY, Docker frames each chunk of the attach stream with an
		// 8-byte header naming its stream, in the order the engine read them.
		Output: func(stdout, stderr io.Writer) error {
			_, err := stdcopy.StdCopy(stdout, stderr, attachResp.Reader)
			return err
		},
		Wait: func() (int, error) {
			code, waitErr := waitFn()
			closeDone()
			return code, waitErr
		},
		EndReason: func() model.EndReason {
			if timedOut.Load() {
				return model.ReasonTimeout
			}
			return ""
		},
		ForceKill: forceKill,
		Cleanup: func() {
			closeDone()
			cancelTimeout()
			cancelWait()
			closeAttach()
			cleanupCtx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
			defer cancel()
			b.removeContainer(cleanupCtx, containerID)
		},
	}, nil
}

// Forget removes the image a removed task kept as its layer cache.
func (b *ContainerBackend) Forget(ctx context.Context, task *model.Task) {
	b.builder.remove(ctx, imageTag(b.scope, task.Name))
}

// withTimeoutFromNow bounds ctx by the task's timeout counted from now, or
// only makes it cancellable when the task has none.
func withTimeoutFromNow(ctx context.Context, task *model.Task) (context.Context, context.CancelFunc) {
	if timeout := task.TimeoutValue(); timeout > 0 {
		return context.WithTimeout(ctx, timeout)
	}
	return context.WithCancel(ctx)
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
// container. On any failure it removes the container it created. It returns
// the container ID and the live attach response on success.
func (b *ContainerBackend) createAndStartContainer(ctx context.Context, image string, ctr *model.ContainerExecution, task *model.Task, run *model.Run) (string, client.ContainerAttachResult, error) {
	containerConfig, hostConfig := b.buildContainerConfig(image, ctr, task, run)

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

func (b *ContainerBackend) buildContainerConfig(image string, ctr *model.ContainerExecution, task *model.Task, run *model.Run) (*container.Config, *container.HostConfig) {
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
		Image:        image,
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
