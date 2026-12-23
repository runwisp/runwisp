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

// allowedVolumePrefixes are the host paths that may be bind-mounted, next to
// the working directory.
var allowedVolumePrefixes = []string{
	"/tmp",
}

// containerCleanupTimeout bounds the Docker calls made outside a run's own
// context. ForceKill runs under the task manager's lock, so a hung engine would
// otherwise freeze every task operation. A var so tests can shrink it.
var containerCleanupTimeout = 10 * time.Second

// validateVolumeMount rejects host paths outside the allowed prefixes. Symlinks
// are resolved on both sides: one can't be used to get out, and a symlinked
// /tmp (macOS) still works.
func validateVolumeMount(hostPath string) error {
	clean := filepath.Clean(hostPath)

	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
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

// pathWithin reports whether path is prefix or below it. The root never
// matches: a daemon started by an init system has / as its working directory,
// which must not make every host path mountable.
func pathWithin(path, prefix string) bool {
	if prefix == string(filepath.Separator) {
		return false
	}
	return path == prefix || strings.HasPrefix(path, prefix+string(filepath.Separator))
}

// validateContainerExecution checks what it can without the engine. An
// out-of-range port would panic in network.MustParsePort.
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

// ContainerBackend runs tasks through the Docker SDK. scope is the daemon's
// fingerprint, which keeps its image tags apart on a shared engine.
type ContainerBackend struct {
	docker  dockerClient
	builder *ImageBuilder
	scope   string
}

// NewContainerBackend connects to DOCKER_HOST when it is set, else to the
// default Docker socket or a well-known Podman one.
func NewContainerBackend(ctx context.Context, scope string) (*ContainerBackend, error) {
	if os.Getenv("DOCKER_HOST") != "" {
		return tryDockerClient(ctx, scope)
	}

	if cli, err := tryDockerClient(ctx, scope); err == nil {
		return cli, nil
	}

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

func newContainerBackend(docker dockerClient, scope string) *ContainerBackend {
	return &ContainerBackend{docker: docker, builder: &ImageBuilder{docker: docker}, scope: scope}
}

func (b *ContainerBackend) Start(ctx context.Context, task *model.Task, run *model.Run, def model.ExecutionDef) (*Process, error) {
	ctr, ok := def.(*model.ContainerExecution)
	if !ok {
		return nil, fmt.Errorf("ContainerBackend received non-container execution: %s", def.ExecType())
	}

	// Checked before the build, so a spec that can't run fails at once.
	if err := validateContainerExecution(ctr); err != nil {
		return nil, err
	}

	// The image is kept after the run as the layer cache for the next one.
	imageID, err := b.builder.Build(ctx, ctr, imageTag(b.scope, task.Name))
	if err != nil {
		return nil, err
	}

	containerID, attachResp, err := b.createAndStartContainer(ctx, imageID, ctr, task, run)
	if err != nil {
		return nil, err
	}

	// The timeout starts now, not at the build, so ctx has no deadline for it (see
	// model.Task.WithTimeout). timedOut tells EndReason that runCtx expired, which
	// ctx never sees.
	runCtx, cancelTimeout := withTimeout(ctx, task.TimeoutValue())
	var timedOut atomic.Bool

	// Read once: the closures outlive Start, and tests change the var.
	cleanupTimeout := containerCleanupTimeout

	// closeAttach ends the output copy the executor is blocked on. A wedged engine
	// never EOFs that stream, so without it the run would never reach Wait.
	closeAttach := sync.OnceFunc(func() { attachResp.Close() })

	// waitCtx is detached from ctx, so a stop runs the signal ladder below.
	// cancelWait is for an engine that never reports the exit: the run still ends.
	waitCtx, cancelWait := context.WithCancel(context.WithoutCancel(ctx))
	waitFn := b.waitFunc(waitCtx, containerID)

	done := make(chan struct{})
	closeDone := sync.OnceFunc(func() { close(done) })

	// forceKill kills the container, then ends the local stream and wait even if
	// the engine never confirms. The shutdown path and the watcher below may both
	// call it, so every step is idempotent. It runs under the task manager's lock,
	// so it must not block beyond the bounded ContainerKill.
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
		// Execute cancels ctx after done is closed, and select picks at random when
		// both are ready. Never stop a container that Cleanup may have removed.
		select {
		case <-done:
			return
		default:
		}
		if ctx.Err() == nil {
			timedOut.Store(true)
		}
		// Docker's own graceful ladder first. If the container still hasn't exited (a
		// wedged engine), force it so the run can't hang.
		b.gracefulStopContainer(containerID, task, cleanupTimeout)
		if waitClosed(done, cleanupTimeout) {
			return
		}
		forceKill()
	}()

	return &Process{
		// Without a TTY, the attach stream carries both streams as tagged frames, in
		// the order the engine read them.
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

func (b *ContainerBackend) Forget(ctx context.Context, task *model.Task) {
	b.builder.remove(ctx, imageTag(b.scope, task.Name))
}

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

// gracefulStopContainer sends stop_signal and has Docker kill the container
// after graceful_stop, or at once when that isn't positive.
func (b *ContainerBackend) gracefulStopContainer(containerID string, task *model.Task, cleanupTimeout time.Duration) {
	opts := client.ContainerStopOptions{}
	if sig, ok := model.NormalizeSignalName(task.StopSignal); ok {
		opts.Signal = sig
	}
	secs := gracefulStopSeconds(task.GracefulStopValue())
	opts.Timeout = &secs
	// This blocks for graceful_stop by design. cleanupTimeout comes on top, for an
	// engine that never honours its own timeout, and must not shorten the window.
	stopCtx, cancel := context.WithTimeout(context.Background(), time.Duration(secs)*time.Second+cleanupTimeout)
	defer cancel()
	if _, err := b.docker.ContainerStop(stopCtx, containerID, opts); err != nil {
		slog.Warn("Failed to stop container gracefully", "id", containerID, "err", err)
	}
}

// gracefulStopSeconds rounds up to Docker's whole seconds, so a sub-second
// window doesn't become an immediate kill.
func gracefulStopSeconds(d time.Duration) int {
	if d <= 0 {
		return 0
	}
	return int((d + time.Second - 1) / time.Second)
}

// createAndStartContainer returns the container ID and live attach response. On
// failure it removes the container it created.
func (b *ContainerBackend) createAndStartContainer(ctx context.Context, image string, ctr *model.ContainerExecution, task *model.Task, run *model.Run) (string, client.ContainerAttachResult, error) {
	containerConfig, hostConfig := b.buildContainerConfig(image, ctr, task, run)

	// Detached from ctx: a start that fails because ctx was cancelled would
	// otherwise skip the removal and leak the container.
	cleanupCtx := context.WithoutCancel(ctx)

	created, err := b.docker.ContainerCreate(ctx, client.ContainerCreateOptions{
		Config:     containerConfig,
		HostConfig: hostConfig,
	})
	if err != nil {
		return "", client.ContainerAttachResult{}, fmt.Errorf("container create: %w", err)
	}

	containerID := created.ID

	// Attach before starting, so no output is missed.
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

// hostPortInUse returns the first of ports already bound on this host. Podman
// reports a clash only as a failed attach ("unable to upgrade to tcp, received
// 500"), so a failed attach checks for one itself.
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
	// Later layers win, as in the shell backend. Only env params apply, since the
	// image's entrypoint isn't ours. ctrEnv is a layer, not the parent, because
	// buildProcessEnv strips RUNWISP_* keys from the parent.
	var taskEnv, taskSecrets, paramEnv map[string]string
	if task != nil {
		taskEnv, taskSecrets = task.Env, task.Secrets
		paramEnv = model.ParamEnvLayer(task.Parameters, runParams(run))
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
