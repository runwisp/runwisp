// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateVolumeMount_AllowsTmpPath(t *testing.T) {
	require.NoError(t, validateVolumeMount("/tmp/data"))
}

func TestValidateVolumeMount_AllowsCwd(t *testing.T) {
	// The current working directory is on the allowed list at validate time.
	cwd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, validateVolumeMount(cwd))
}

func TestValidateVolumeMount_ResolvesAllowedPrefixSymlinks(t *testing.T) {
	base := t.TempDir()
	realTmp := filepath.Join(base, "real-tmp")
	require.NoError(t, os.MkdirAll(filepath.Join(realTmp, "data"), 0o755))
	link := filepath.Join(base, "tmp")
	require.NoError(t, os.Symlink(realTmp, link))

	old := allowedVolumePrefixes
	allowedVolumePrefixes = []string{link}
	t.Cleanup(func() { allowedVolumePrefixes = old })

	// Like macOS's /tmp -> /private/tmp: the host path resolves under the real
	// directory, while the allowed prefix is the symlink spelled in the config.
	require.NoError(t, validateVolumeMount(filepath.Join(realTmp, "data")))
}

func TestValidateVolumeMount_RootCwdAllowsNothingExtra(t *testing.T) {
	t.Chdir("/")
	require.Error(t, validateVolumeMount("/etc"))
	require.Error(t, validateVolumeMount("/"))
	require.NoError(t, validateVolumeMount("/tmp"))
}

func TestPathWithin(t *testing.T) {
	assert.False(t, pathWithin("/tmpish", "/tmp"))
	assert.True(t, pathWithin("/tmp", "/tmp"))
}

func TestValidateVolumeMount_RejectsArbitraryHostPath(t *testing.T) {
	err := validateVolumeMount("/etc/passwd")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "not allowed")
}

// A spec that can't run is refused before the build: a rejected mount used to
// fail only after a full build, and leaked the built image on every run. A
// bad port used to panic in network.MustParsePort.
func TestStartRejectsInvalidSpecBeforeBuilding(t *testing.T) {
	for name, ctr := range map[string]*model.ContainerExecution{
		"volume":   {Volumes: []model.VolumeMount{{Host: "/etc", Container: "/etc"}}},
		"port":     {Ports: []model.PortMapping{{Host: 8080, Container: 70000}}},
		"protocol": {Ports: []model.PortMapping{{Host: 8080, Container: 80, Protocol: "quic"}}},
	} {
		t.Run(name, func(t *testing.T) {
			built := false
			mock := &mockDockerClient{imageBuildFunc: func(context.Context, io.Reader, client.ImageBuildOptions) (client.ImageBuildResult, error) {
				built = true
				return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
			}}
			ctr.BaseImage = "alpine"
			_, err := newContainerBackend(mock, "").Start(context.Background(), &model.Task{}, nil, ctr)
			require.ErrorContains(t, err, "rejected")
			assert.False(t, built, "an invalid spec must fail before the image is built")
		})
	}
}

// TestNewContainerBackend_DockerHostUnreachable forces the DOCKER_HOST branch
// by pointing at a guaranteed-dead socket. tryDockerClient runs but Ping fails
// so the function surfaces the unreachable error.
func TestNewContainerBackend_DockerHostUnreachable(t *testing.T) {
	t.Setenv("DOCKER_HOST", "unix:///dev/null/does-not-exist-runwisp-test.sock")
	_, err := NewContainerBackend(context.Background(), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "docker daemon unreachable")
}

// TestNewContainerBackend_NoDockerNoPodmanSurfacesHelpMessage exercises the
// fallback path. DOCKER_HOST is forced empty; the default Docker socket call
// will fail in CI (no daemon), and we also redirect Podman candidates by
// preventing /run/user/<uid>/podman/podman.sock and /run/podman/podman.sock
// existence checks from finding them — they don't exist in CI either, so the
// loop simply ends with the "no Docker or Podman" help message.
func TestNewContainerBackend_NoDockerNoPodmanSurfacesHelpMessage(t *testing.T) {
	// Skip if a real Docker daemon is reachable — we'd accidentally connect.
	if _, err := os.Stat("/var/run/docker.sock"); err == nil {
		t.Skip("Docker socket present; cannot assert no-daemon path")
	}
	if _, err := os.Stat(fmt.Sprintf("/run/user/%d/podman/podman.sock", os.Getuid())); err == nil {
		t.Skip("rootless Podman socket present; cannot assert no-daemon path")
	}
	if _, err := os.Stat("/run/podman/podman.sock"); err == nil {
		t.Skip("rootful Podman socket present; cannot assert no-daemon path")
	}

	t.Setenv("DOCKER_HOST", "")
	_, err := NewContainerBackend(context.Background(), "")
	require.Error(t, err)
	// Either tryDockerClient's error (default socket) or the fallback help.
	msg := err.Error()
	assert.Truef(t,
		strings.Contains(msg, "no Docker or Podman daemon found") ||
			strings.Contains(msg, "docker daemon unreachable"),
		"unexpected error message: %s", msg)
}

// --- Mock Docker client ---

type mockDockerClient struct {
	imageBuildFunc      func(ctx context.Context, buildContext io.Reader, options client.ImageBuildOptions) (client.ImageBuildResult, error)
	containerCreateFunc func(ctx context.Context, options client.ContainerCreateOptions) (client.ContainerCreateResult, error)
	containerAttachFunc func(ctx context.Context, ctr string, options client.ContainerAttachOptions) (client.ContainerAttachResult, error)
	containerStartFunc  func(ctx context.Context, ctr string, options client.ContainerStartOptions) (client.ContainerStartResult, error)
	containerWaitFunc   func(ctx context.Context, ctr string, options client.ContainerWaitOptions) client.ContainerWaitResult
	containerStopFunc   func(ctx context.Context, ctr string, options client.ContainerStopOptions) (client.ContainerStopResult, error)
	containerKillFunc   func(ctx context.Context, ctr string, options client.ContainerKillOptions) (client.ContainerKillResult, error)
	containerRemoveFunc func(ctx context.Context, ctr string, options client.ContainerRemoveOptions) (client.ContainerRemoveResult, error)
	imagePruneFunc      func(ctx context.Context, options client.ImagePruneOptions) (client.ImagePruneResult, error)
	imageRemoveFunc     func(ctx context.Context, imageRef string, options client.ImageRemoveOptions) (client.ImageRemoveResult, error)
}

func (m *mockDockerClient) ImageBuild(ctx context.Context, buildContext io.Reader, options client.ImageBuildOptions) (client.ImageBuildResult, error) {
	if m.imageBuildFunc != nil {
		return m.imageBuildFunc(ctx, buildContext, options)
	}
	return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(""))}, nil
}

func (m *mockDockerClient) ContainerCreate(ctx context.Context, options client.ContainerCreateOptions) (client.ContainerCreateResult, error) {
	if m.containerCreateFunc != nil {
		return m.containerCreateFunc(ctx, options)
	}
	return client.ContainerCreateResult{ID: "test-container-id"}, nil
}

func (m *mockDockerClient) ContainerAttach(ctx context.Context, ctr string, options client.ContainerAttachOptions) (client.ContainerAttachResult, error) {
	if m.containerAttachFunc != nil {
		return m.containerAttachFunc(ctx, ctr, options)
	}
	return newHijackedResponse(""), nil
}

func (m *mockDockerClient) ContainerStart(ctx context.Context, ctr string, options client.ContainerStartOptions) (client.ContainerStartResult, error) {
	if m.containerStartFunc != nil {
		return m.containerStartFunc(ctx, ctr, options)
	}
	return client.ContainerStartResult{}, nil
}

func (m *mockDockerClient) ContainerWait(ctx context.Context, ctr string, options client.ContainerWaitOptions) client.ContainerWaitResult {
	if m.containerWaitFunc != nil {
		return m.containerWaitFunc(ctx, ctr, options)
	}
	ch := make(chan container.WaitResponse, 1)
	ch <- container.WaitResponse{StatusCode: 0}
	return client.ContainerWaitResult{Result: ch, Error: make(chan error)}
}

func (m *mockDockerClient) ContainerStop(ctx context.Context, ctr string, options client.ContainerStopOptions) (client.ContainerStopResult, error) {
	if m.containerStopFunc != nil {
		return m.containerStopFunc(ctx, ctr, options)
	}
	return client.ContainerStopResult{}, nil
}

func (m *mockDockerClient) ContainerKill(ctx context.Context, ctr string, options client.ContainerKillOptions) (client.ContainerKillResult, error) {
	if m.containerKillFunc != nil {
		return m.containerKillFunc(ctx, ctr, options)
	}
	return client.ContainerKillResult{}, nil
}

func (m *mockDockerClient) ContainerRemove(ctx context.Context, ctr string, options client.ContainerRemoveOptions) (client.ContainerRemoveResult, error) {
	if m.containerRemoveFunc != nil {
		return m.containerRemoveFunc(ctx, ctr, options)
	}
	return client.ContainerRemoveResult{}, nil
}

func (m *mockDockerClient) ImageRemove(ctx context.Context, imageRef string, options client.ImageRemoveOptions) (client.ImageRemoveResult, error) {
	if m.imageRemoveFunc != nil {
		return m.imageRemoveFunc(ctx, imageRef, options)
	}
	return client.ImageRemoveResult{}, nil
}

func (m *mockDockerClient) ImagePrune(ctx context.Context, options client.ImagePruneOptions) (client.ImagePruneResult, error) {
	if m.imagePruneFunc != nil {
		return m.imagePruneFunc(ctx, options)
	}
	return client.ImagePruneResult{}, nil
}

// --- Tests ---

// mockConn implements net.Conn for testing HijackedResponse.
type mockConn struct {
	io.Reader
}

func (m *mockConn) Write(b []byte) (int, error)      { return len(b), nil }
func (m *mockConn) Close() error                     { return nil }
func (m *mockConn) LocalAddr() net.Addr              { return nil }
func (m *mockConn) RemoteAddr() net.Addr             { return nil }
func (m *mockConn) SetDeadline(time.Time) error      { return nil }
func (m *mockConn) SetReadDeadline(time.Time) error  { return nil }
func (m *mockConn) SetWriteDeadline(time.Time) error { return nil }

// dockerStdoutFrame wraps payload in a Docker multiplexed stdout frame (8-byte header).
func dockerStdoutFrame(payload string) []byte { return dockerFrame(1, payload) }

// dockerFrame wraps payload in a Docker multiplexed frame for stream (1 stdout,
// 2 stderr).
func dockerFrame(stream byte, payload string) []byte {
	var buf bytes.Buffer
	header := [8]byte{}
	header[0] = stream
	binary.BigEndian.PutUint32(header[4:], uint32(len(payload)))
	buf.Write(header[:])
	buf.WriteString(payload)
	return buf.Bytes()
}

func newHijackedResponse(content string) client.ContainerAttachResult {
	var framed []byte
	if content != "" {
		framed = dockerStdoutFrame(content)
	}
	conn := &mockConn{Reader: bytes.NewReader(framed)}
	return client.ContainerAttachResult{HijackedResponse: client.NewHijackedResponse(conn, "")}
}

func TestBuildContext(t *testing.T) {
	ctr := &model.ContainerExecution{
		BaseImage: "alpine:3.18",
		Script:    "echo hello",
	}

	reader, err := BuildContext(ctr)
	require.NoError(t, err)

	data, err := io.ReadAll(reader)
	require.NoError(t, err)

	tr := tar.NewReader(bytes.NewReader(data))
	files := make(map[string]string)
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		content, err := io.ReadAll(tr)
		require.NoError(t, err)
		files[header.Name] = string(content)
	}

	assert.Contains(t, files, "Dockerfile")
	assert.Contains(t, files, "script.sh")
	assert.Contains(t, files["Dockerfile"], "FROM alpine:3.18")
	assert.Equal(t, "echo hello", files["script.sh"])
}

func TestBuildContainerConfig(t *testing.T) {
	b := newContainerBackend(&mockDockerClient{}, "")
	ctr := &model.ContainerExecution{
		Script:    "echo test",
		BaseImage: "ubuntu:22.04",
		Env: []model.KeyValue{
			{Key: "FOO", Value: "bar"},
			{Key: "BAZ", Value: "qux"},
		},
		Ports: []model.PortMapping{
			{Host: 8080, Container: 80, Protocol: "tcp"},
			{Host: 5432, Container: 5432, Protocol: ""},
		},
		Volumes: []model.VolumeMount{
			{Host: "/data", Container: "/mnt/data", ReadOnly: true},
		},
	}

	containerCfg, hostCfg := b.buildContainerConfig("test-image:latest", ctr, nil, nil)

	assert.Equal(t, "test-image:latest", containerCfg.Image)
	// Order is not part of the contract: buildProcessEnv merges layers through
	// a map and emits them key-sorted.
	assert.ElementsMatch(t, []string{"FOO=bar", "BAZ=qux", "RUNWISP_INSTANCE_INDEX=0"}, containerCfg.Env)
	_, has80 := containerCfg.ExposedPorts[network.MustParsePort("80/tcp")]
	assert.True(t, has80)
	_, has5432 := containerCfg.ExposedPorts[network.MustParsePort("5432/tcp")]
	assert.True(t, has5432)
	assert.Equal(t, "8080", hostCfg.PortBindings[network.MustParsePort("80/tcp")][0].HostPort)
	assert.Equal(t, "5432", hostCfg.PortBindings[network.MustParsePort("5432/tcp")][0].HostPort)
	require.Len(t, hostCfg.Mounts, 1)
	assert.Equal(t, "/data", hostCfg.Mounts[0].Source)
	assert.Equal(t, "/mnt/data", hostCfg.Mounts[0].Target)
	assert.True(t, hostCfg.Mounts[0].ReadOnly)
	assert.False(t, hostCfg.AutoRemove)
}

func TestBuildContainerConfigEmpty(t *testing.T) {
	b := newContainerBackend(&mockDockerClient{}, "")
	ctr := &model.ContainerExecution{
		Script:    "echo test",
		BaseImage: "alpine",
	}

	containerCfg, hostCfg := b.buildContainerConfig("img", ctr, nil, nil)

	assert.Equal(t, "img", containerCfg.Image)
	assert.Equal(t, []string{"RUNWISP_INSTANCE_INDEX=0"}, containerCfg.Env)
	assert.Empty(t, containerCfg.ExposedPorts)
	assert.Empty(t, hostCfg.PortBindings)
	assert.Empty(t, hostCfg.Mounts)
}

// TestBuildContainerConfig_CtrEnvNotFilteredAsDaemonEnv is the bug-first
// regression for a mismatch with buildProcessEnv's daemon-env-stripping rule:
// that rule exists to keep the daemon's own RUNWISP_-prefixed secrets (drawn
// from its OS environment) out of a task's process, but ctr.Env is a
// container execution's own declared vars, never the daemon's OS environment.
// Before the fix, buildContainerConfig fed ctr.Env in as buildProcessEnv's
// "parent" whenever a Task with any Env/Secrets/param was present, silently
// dropping any RUNWISP_-prefixed key the container declared for itself — with
// no error, warning, or log, and inconsistently: the same ctr.Env passed
// through unfiltered whenever the Task had nothing to overlay.
func TestBuildContainerConfig_CtrEnvNotFilteredAsDaemonEnv(t *testing.T) {
	b := newContainerBackend(&mockDockerClient{}, "")
	ctr := &model.ContainerExecution{
		Script:    "echo test",
		BaseImage: "alpine",
		Env: []model.KeyValue{
			{Key: "RUNWISP_CONFIG_PATH", Value: "/etc/myapp/config"},
		},
	}
	task := &model.Task{Env: map[string]string{"DEBUG": "1"}}

	containerCfg, _ := b.buildContainerConfig("img", ctr, task, nil)

	assert.ElementsMatch(t, []string{"RUNWISP_CONFIG_PATH=/etc/myapp/config", "DEBUG=1", "RUNWISP_INSTANCE_INDEX=0"}, containerCfg.Env)
}

func TestStartRejectsNonContainerExecution(t *testing.T) {
	b := newContainerBackend(&mockDockerClient{}, "")
	_, err := b.Start(context.Background(), &model.Task{}, nil, &model.ShellExecution{Script: "echo hi"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "non-container execution")
}

func TestStartBuildFailure(t *testing.T) {
	mock := &mockDockerClient{
		imageBuildFunc: func(ctx context.Context, buildContext io.Reader, options client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{}, fmt.Errorf("build error")
		},
	}
	b := newContainerBackend(mock, "")

	_, err := b.Start(context.Background(), &model.Task{}, nil, &model.ContainerExecution{
		Script:    "echo test",
		BaseImage: "alpine",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "docker build")
}

func TestStartBuildOutputError(t *testing.T) {
	errorMsg := `{"error": "COPY failed: file not found"}`
	mock := &mockDockerClient{
		imageBuildFunc: func(ctx context.Context, buildContext io.Reader, options client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{
				Body: io.NopCloser(strings.NewReader(errorMsg)),
			}, nil
		},
	}
	b := newContainerBackend(mock, "")

	_, err := b.Start(context.Background(), &model.Task{}, nil, &model.ContainerExecution{
		Script:    "echo test",
		BaseImage: "alpine",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "docker build failed")
	assert.Contains(t, err.Error(), "COPY failed")
}

func TestStartContainerCreateFailure(t *testing.T) {
	mock := &mockDockerClient{
		imageBuildFunc: func(ctx context.Context, buildContext io.Reader, options client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{
				Body: io.NopCloser(strings.NewReader(`{"stream":"ok"}`)),
			}, nil
		},
		containerCreateFunc: func(ctx context.Context, options client.ContainerCreateOptions) (client.ContainerCreateResult, error) {
			return client.ContainerCreateResult{}, fmt.Errorf("create failed")
		},
	}
	b := newContainerBackend(mock, "")

	_, err := b.Start(context.Background(), &model.Task{}, nil, &model.ContainerExecution{
		Script:    "echo test",
		BaseImage: "alpine",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "container create")
}

func TestStartContainerAttachFailure(t *testing.T) {
	containerRemoved := false
	mock := &mockDockerClient{
		imageBuildFunc: func(ctx context.Context, buildContext io.Reader, options client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{
				Body: io.NopCloser(strings.NewReader(`{"stream":"ok"}`)),
			}, nil
		},
		containerAttachFunc: func(ctx context.Context, ctr string, options client.ContainerAttachOptions) (client.ContainerAttachResult, error) {
			return client.ContainerAttachResult{}, fmt.Errorf("attach failed")
		},
		containerRemoveFunc: func(ctx context.Context, ctr string, options client.ContainerRemoveOptions) (client.ContainerRemoveResult, error) {
			containerRemoved = true
			return client.ContainerRemoveResult{}, nil
		},
	}
	b := newContainerBackend(mock, "")

	_, err := b.Start(context.Background(), &model.Task{}, nil, &model.ContainerExecution{
		Script:    "echo test",
		BaseImage: "alpine",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "container attach")
	assert.True(t, containerRemoved, "container should be cleaned up after attach failure")
}

// Podman reports a host port clash only as an opaque attach failure; the
// error names the port instead.
func TestStartAttachFailureNamesHostPortInUse(t *testing.T) {
	ln, err := net.Listen("tcp", ":0")
	require.NoError(t, err)
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	mock := &mockDockerClient{
		containerAttachFunc: func(context.Context, string, client.ContainerAttachOptions) (client.ContainerAttachResult, error) {
			return client.ContainerAttachResult{}, fmt.Errorf("unable to upgrade to tcp, received 500")
		},
	}

	_, err = newContainerBackend(mock, "").Start(context.Background(), &model.Task{}, nil, &model.ContainerExecution{
		BaseImage: "alpine",
		Ports:     []model.PortMapping{{Host: port, Container: 80}},
	})

	require.ErrorContains(t, err, fmt.Sprintf("host port %d is already in use", port))
}

func TestStartContainerStartFailure(t *testing.T) {
	containerRemoved := false
	mock := &mockDockerClient{
		imageBuildFunc: func(ctx context.Context, buildContext io.Reader, options client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{
				Body: io.NopCloser(strings.NewReader(`{"stream":"ok"}`)),
			}, nil
		},
		containerAttachFunc: func(ctx context.Context, ctr string, options client.ContainerAttachOptions) (client.ContainerAttachResult, error) {
			return newHijackedResponse(""), nil
		},
		containerStartFunc: func(ctx context.Context, ctr string, options client.ContainerStartOptions) (client.ContainerStartResult, error) {
			return client.ContainerStartResult{}, fmt.Errorf("start failed")
		},
		containerRemoveFunc: func(ctx context.Context, ctr string, options client.ContainerRemoveOptions) (client.ContainerRemoveResult, error) {
			containerRemoved = true
			return client.ContainerRemoveResult{}, nil
		},
	}
	b := newContainerBackend(mock, "")

	_, err := b.Start(context.Background(), &model.Task{}, nil, &model.ContainerExecution{
		Script:    "echo test",
		BaseImage: "alpine",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "container start")
	assert.True(t, containerRemoved)
}

func TestStartSuccess(t *testing.T) {
	buildBody := `{"stream":"Step 1/1 : FROM alpine"}` + "\n"
	mock := &mockDockerClient{
		imageBuildFunc: func(ctx context.Context, buildContext io.Reader, options client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{
				Body: io.NopCloser(strings.NewReader(buildBody)),
			}, nil
		},
		containerAttachFunc: func(ctx context.Context, ctr string, options client.ContainerAttachOptions) (client.ContainerAttachResult, error) {
			return newHijackedResponse("hello world\n"), nil
		},
		containerWaitFunc: func(ctx context.Context, ctr string, options client.ContainerWaitOptions) client.ContainerWaitResult {
			ch := make(chan container.WaitResponse, 1)
			ch <- container.WaitResponse{StatusCode: 0}
			return client.ContainerWaitResult{Result: ch, Error: make(chan error)}
		},
	}
	b := newContainerBackend(mock, "")

	proc, err := b.Start(context.Background(), &model.Task{}, nil, &model.ContainerExecution{
		Script:    "echo hello",
		BaseImage: "alpine",
	})
	require.NoError(t, err)
	require.NotNil(t, proc)

	var output bytes.Buffer
	require.NoError(t, proc.Output(&output, io.Discard))
	assert.Contains(t, output.String(), "hello world")

	exitCode, err := proc.Wait()
	require.NoError(t, err)
	assert.Equal(t, 0, exitCode)

	proc.Cleanup()
}

// Regression (Bug C): a container task must honor stop_signal + graceful_stop on
// stop/timeout instead of always force-removing. Cancelling the run ctx must send
// the configured stop_signal via ContainerStop with the graceful_stop window
// (rounded up to whole seconds) and must NOT SIGKILL on this graceful path.
func TestStartGracefulStopUsesSignalAndTimeout(t *testing.T) {
	stopped := make(chan client.ContainerStopOptions, 1)
	killed := make(chan struct{}, 1)
	waitCh := make(chan container.WaitResponse, 1)

	mock := &mockDockerClient{
		imageBuildFunc: func(ctx context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(`{"stream":"ok"}`))}, nil
		},
		containerAttachFunc: func(ctx context.Context, _ string, _ client.ContainerAttachOptions) (client.ContainerAttachResult, error) {
			return newHijackedResponse(""), nil
		},
		containerWaitFunc: func(ctx context.Context, _ string, _ client.ContainerWaitOptions) client.ContainerWaitResult {
			// The container keeps running until it is signalled — mirror Docker's
			// native stop by only delivering the exit once ContainerStop fires.
			return client.ContainerWaitResult{Result: waitCh, Error: make(chan error)}
		},
		containerStopFunc: func(ctx context.Context, _ string, options client.ContainerStopOptions) (client.ContainerStopResult, error) {
			stopped <- options
			waitCh <- container.WaitResponse{StatusCode: 137}
			return client.ContainerStopResult{}, nil
		},
		containerKillFunc: func(ctx context.Context, _ string, _ client.ContainerKillOptions) (client.ContainerKillResult, error) {
			killed <- struct{}{}
			return client.ContainerKillResult{}, nil
		},
	}
	b := newContainerBackend(mock, "")

	ctx, cancel := context.WithCancel(context.Background())
	task := &model.Task{StopSignal: "SIGTERM", GracefulStop: durPtr(3 * time.Second)}
	proc, err := b.Start(ctx, task, nil, &model.ContainerExecution{Script: "sleep 100", BaseImage: "alpine"})
	require.NoError(t, err)

	cancel() // a stop/timeout cancels the run ctx

	select {
	case opts := <-stopped:
		assert.Equal(t, "SIGTERM", opts.Signal, "the configured stop_signal must be sent")
		require.NotNil(t, opts.Timeout)
		assert.Equal(t, 3, *opts.Timeout, "graceful_stop must map to Docker's whole-second stop timeout")
	case <-time.After(2 * time.Second):
		t.Fatal("ctx cancellation did not trigger a graceful ContainerStop")
	}

	code, waitErr := proc.Wait()
	require.NoError(t, waitErr)
	assert.Equal(t, 137, code)
	proc.Cleanup()

	select {
	case <-killed:
		t.Fatal("the graceful stop path must not SIGKILL the container")
	default:
	}
}

// TestStartWatcherDoesNotGracefulStopAfterCleanSuccess guards against the same
// race class fixed in internal/runtime/persistence.go this session: the stop
// watcher's select blocks on <-ctx.Done() and <-done (closed by a successful
// Wait). Execute closes done (inside Wait) strictly before it cancels ctx (a
// deferred cancelFunc that fires only after Cleanup has already removed the
// container) — but if the watcher goroutine hasn't been scheduled since done
// closed, ctx may already be cancelled too by the time it finally runs, and
// both cases are simultaneously ready: select ties uniformly at random. A
// purely successful run could then still call gracefulStopContainer
// (ContainerStop) against a container Cleanup already removed, logging a
// false "failed to stop gracefully" warning for a run that actually
// succeeded. GOMAXPROCS(1) forces the race window open: the test goroutine
// runs Wait+Cleanup+cancel with no blocking call in between, so the watcher
// goroutine spawned by Start cannot run until we explicitly yield afterward —
// by which point both channels are already closed, exactly reproducing the
// tie. Repeated because a single trial can pass by luck.
func TestStartWatcherDoesNotGracefulStopAfterCleanSuccess(t *testing.T) {
	prevProcs := runtime.GOMAXPROCS(1)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })

	for i := 0; i < 200; i++ {
		var stopCalled atomic.Bool
		mock := &mockDockerClient{
			containerStopFunc: func(ctx context.Context, _ string, _ client.ContainerStopOptions) (client.ContainerStopResult, error) {
				stopCalled.Store(true)
				return client.ContainerStopResult{}, nil
			},
		}
		b := newContainerBackend(mock, "")
		ctx, cancel := context.WithCancel(context.Background())

		task := &model.Task{StopSignal: "SIGTERM", GracefulStop: durPtr(time.Second)}
		proc, err := b.Start(ctx, task, nil, &model.ContainerExecution{Script: "echo hi", BaseImage: "alpine"})
		require.NoError(t, err)

		// No blocking call between Wait and cancel: under GOMAXPROCS(1) the
		// watcher goroutine spawned inside Start cannot preempt this sequence.
		_, waitErr := proc.Wait() // closes done
		require.NoError(t, waitErr)
		proc.Cleanup()
		cancel() // mirrors Execute's deferred cancelFunc firing right after Cleanup

		// Let the watcher goroutine finally run, now that both channels are
		// already closed.
		runtime.Gosched()
		time.Sleep(5 * time.Millisecond)

		if stopCalled.Load() {
			t.Fatalf("iteration %d: watcher called gracefulStopContainer (ContainerStop) after the run had already exited cleanly via done", i)
		}
	}
}

// TestImageBuilder_Build_MalformedStreamFailsPromptly pins the H4 fix: when the
// build response body is not valid JSON, json.Decoder returns a non-EOF error
// without advancing past the offending bytes. The old loop did `continue`,
// busy-looping forever on the same bytes. Build must instead bail out with an
// error — and do so promptly. The timeout catches a regression of the busy-loop.
func TestImageBuilder_Build_MalformedStreamFailsPromptly(t *testing.T) {
	bodyClosed := false
	mock := &mockDockerClient{
		imageBuildFunc: func(ctx context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{
				Body: &trackingCloser{
					Reader:  strings.NewReader("this is not valid docker build json {{{"),
					onClose: func() { bodyClosed = true },
				},
			}, nil
		},
	}
	builder := &ImageBuilder{docker: mock}

	type result struct {
		tag string
		err error
	}
	done := make(chan result, 1)
	go func() {
		tag, err := builder.Build(context.Background(), &model.ContainerExecution{
			Script:    "echo test",
			BaseImage: "alpine",
		}, "t")
		done <- result{tag, err}
	}()

	select {
	case r := <-done:
		require.Error(t, r.err, "a malformed build stream must surface as an error, not spin forever")
		assert.Contains(t, r.err.Error(), "decode response stream")
		assert.Empty(t, r.tag, "no image tag must be returned on a decode failure")
		assert.True(t, bodyClosed, "the build response body must be closed on the decode-error path")
	case <-time.After(5 * time.Second):
		t.Fatal("Build did not return on a malformed stream — the busy-loop regressed")
	}
}

// A task's image keeps one tag across runs, so an unchanged rerun reuses the
// cached layers, and each build prunes only the dangling images its own label
// marks: earlier builds of the same task. The tag must be a valid repository
// name (lowercase).
func TestStartBuildsUnderTaskTagAndPrunesItsOwnImages(t *testing.T) {
	var built []client.ImageBuildOptions
	var pruned []client.Filters
	var created []string
	mock := &mockDockerClient{
		imageBuildFunc: func(_ context.Context, _ io.Reader, opts client.ImageBuildOptions) (client.ImageBuildResult, error) {
			built = append(built, opts)
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(`{"stream":"ok"}` + "\n" + `{"aux":{"ID":"sha256:abc"}}`))}, nil
		},
		imagePruneFunc: func(_ context.Context, opts client.ImagePruneOptions) (client.ImagePruneResult, error) {
			pruned = append(pruned, opts.Filters)
			return client.ImagePruneResult{}, nil
		},
		containerCreateFunc: func(_ context.Context, opts client.ContainerCreateOptions) (client.ContainerCreateResult, error) {
			created = append(created, opts.Config.Image)
			return client.ContainerCreateResult{ID: "c"}, nil
		},
	}
	b := newContainerBackend(mock, "fp")
	for _, name := range []string{"backup", "backup", "other"} {
		proc, err := b.Start(context.Background(), &model.Task{Name: name}, nil, &model.ContainerExecution{BaseImage: "alpine"})
		require.NoError(t, err)
		proc.Cleanup()
	}

	require.Len(t, built, 3)
	tag := built[0].Tags[0]
	assert.Regexp(t, `^runwisp-task-[0-9a-f]{20}$`, tag)
	assert.Equal(t, []string{tag}, built[1].Tags, "a task builds under the same tag every run")
	assert.NotEqual(t, tag, built[2].Tags[0], "another task gets its own tag")
	assert.Equal(t, map[string]string{imageLabel: tag}, built[0].Labels)
	assert.NotEqual(t, tag, imageTag("other-daemon", "backup"), "another daemon's task gets its own tag")
	assert.Equal(t, make(client.Filters).Add("dangling", "true").Add("label", imageLabel+"="+tag), pruned[0])
	assert.Equal(t, "sha256:abc", created[0], "the container runs the image built, not whatever the tag names by then")
}

// TestStartCleanupUsesDetachedContextOnCtxCancel pins the M7 fix: when a start
// fails *because* the run ctx was cancelled (a timeout or manager stop), the
// cleanup must still run — ContainerRemove must receive a context that is NOT
// cancelled (context.WithoutCancel), or Docker rejects the call immediately and
// the container leaks. We cancel the run ctx, fail ContainerStart, and assert
// the cleanup call fired on a live context.
func TestStartCleanupUsesDetachedContextOnCtxCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())

	var (
		containerRemoveCalled bool
		containerRemoveCtxErr error
	)
	mock := &mockDockerClient{
		imageBuildFunc: func(_ context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(`{"stream":"ok"}`))}, nil
		},
		containerAttachFunc: func(_ context.Context, _ string, _ client.ContainerAttachOptions) (client.ContainerAttachResult, error) {
			return newHijackedResponse(""), nil
		},
		containerStartFunc: func(_ context.Context, _ string, _ client.ContainerStartOptions) (client.ContainerStartResult, error) {
			// The run ctx was cancelled (timeout / manager stop); the start fails.
			cancel()
			return client.ContainerStartResult{}, fmt.Errorf("start failed: %w", context.Canceled)
		},
		containerRemoveFunc: func(rmCtx context.Context, _ string, _ client.ContainerRemoveOptions) (client.ContainerRemoveResult, error) {
			containerRemoveCalled = true
			containerRemoveCtxErr = rmCtx.Err()
			return client.ContainerRemoveResult{}, nil
		},
	}
	b := newContainerBackend(mock, "")

	_, err := b.Start(ctx, &model.Task{}, nil, &model.ContainerExecution{
		Script:    "echo test",
		BaseImage: "alpine",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "container start")

	require.True(t, containerRemoveCalled, "the orphaned container must still be removed")
	assert.NoError(t, containerRemoveCtxErr,
		"ContainerRemove must run on a detached (non-cancelled) context, else the container leaks")
}

func TestStartWaitError(t *testing.T) {
	buildBody := `{"stream":"ok"}` + "\n"
	mock := &mockDockerClient{
		imageBuildFunc: func(ctx context.Context, buildContext io.Reader, options client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{
				Body: io.NopCloser(strings.NewReader(buildBody)),
			}, nil
		},
		containerAttachFunc: func(ctx context.Context, ctr string, options client.ContainerAttachOptions) (client.ContainerAttachResult, error) {
			return newHijackedResponse(""), nil
		},
		containerWaitFunc: func(ctx context.Context, ctr string, options client.ContainerWaitOptions) client.ContainerWaitResult {
			errCh := make(chan error, 1)
			errCh <- fmt.Errorf("container crashed")
			return client.ContainerWaitResult{Result: make(chan container.WaitResponse), Error: errCh}
		},
	}
	b := newContainerBackend(mock, "")

	proc, err := b.Start(context.Background(), &model.Task{}, nil, &model.ContainerExecution{
		Script:    "exit 1",
		BaseImage: "alpine",
	})
	require.NoError(t, err)

	exitCode, err := proc.Wait()
	require.Error(t, err)
	assert.Equal(t, -1, exitCode)
	proc.Cleanup()
}

func TestStartNonZeroExitCode(t *testing.T) {
	buildBody := `{"stream":"ok"}` + "\n"
	mock := &mockDockerClient{
		imageBuildFunc: func(ctx context.Context, buildContext io.Reader, options client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{
				Body: io.NopCloser(strings.NewReader(buildBody)),
			}, nil
		},
		containerAttachFunc: func(ctx context.Context, ctr string, options client.ContainerAttachOptions) (client.ContainerAttachResult, error) {
			return newHijackedResponse(""), nil
		},
		containerWaitFunc: func(ctx context.Context, ctr string, options client.ContainerWaitOptions) client.ContainerWaitResult {
			ch := make(chan container.WaitResponse, 1)
			ch <- container.WaitResponse{StatusCode: 42}
			return client.ContainerWaitResult{Result: ch, Error: make(chan error)}
		},
	}
	b := newContainerBackend(mock, "")

	proc, err := b.Start(context.Background(), &model.Task{}, nil, &model.ContainerExecution{
		Script:    "exit 42",
		BaseImage: "alpine",
	})
	require.NoError(t, err)

	exitCode, err := proc.Wait()
	require.NoError(t, err)
	assert.Equal(t, 42, exitCode)
	proc.Cleanup()
}

func TestAddTarFile(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)

	err := addTarFile(tw, "hello.txt", []byte("world"))
	require.NoError(t, err)
	require.NoError(t, tw.Close())

	tr := tar.NewReader(&buf)
	header, err := tr.Next()
	require.NoError(t, err)
	assert.Equal(t, "hello.txt", header.Name)
	assert.Equal(t, int64(5), header.Size)
	assert.Equal(t, int64(0755), header.Mode)

	content, err := io.ReadAll(tr)
	require.NoError(t, err)
	assert.Equal(t, "world", string(content))
}

func TestBuildContextWithDockerfileBlocks(t *testing.T) {
	ctr := &model.ContainerExecution{
		BaseImage: "ubuntu:22.04",
		Script:    "#!/bin/sh\necho done",
		Blocks: []model.DockerfileBlock{
			{Label: "Install curl", Dockerfile: "RUN apt-get install -y curl", Enabled: true},
			{Label: "Disabled block", Dockerfile: "RUN apt-get install -y vim", Enabled: false},
		},
	}

	reader, err := BuildContext(ctr)
	require.NoError(t, err)

	data, err := io.ReadAll(reader)
	require.NoError(t, err)

	tr := tar.NewReader(bytes.NewReader(data))
	files := make(map[string]string)
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		content, err := io.ReadAll(tr)
		require.NoError(t, err)
		files[header.Name] = string(content)
	}

	// Enabled block should be in Dockerfile
	assert.Contains(t, files["Dockerfile"], "Install curl")
	assert.Contains(t, files["Dockerfile"], "RUN apt-get install -y curl")
	// Disabled block should not appear
	assert.NotContains(t, files["Dockerfile"], "vim")
	assert.Equal(t, "#!/bin/sh\necho done", files["script.sh"])
}

func TestBuildContainerConfigPortDefaultProtocol(t *testing.T) {
	b := newContainerBackend(&mockDockerClient{}, "")
	ctr := &model.ContainerExecution{
		Script:    "echo test",
		BaseImage: "alpine",
		Ports: []model.PortMapping{
			{Host: 3000, Container: 3000, Protocol: "UDP"},
		},
	}

	containerCfg, hostCfg := b.buildContainerConfig("img", ctr, nil, nil)
	_, has3000 := containerCfg.ExposedPorts[network.MustParsePort("3000/udp")]
	assert.True(t, has3000)
	_, hasBinding := hostCfg.PortBindings[network.MustParsePort("3000/udp")]
	assert.True(t, hasBinding)
}

// TestCleanupBoundedWhenDockerHangs pins the fix for the shutdown-hang bug:
// Process.Cleanup used to call ContainerRemove on
// context.Background(), so a hung (not merely unreachable) Docker/Podman
// engine could block the daemon shutdown coordinator's ForceKill goroutine
// forever. Cleanup must now bound those calls with containerCleanupTimeout,
// so a client that only returns once its context is cancelled still unblocks
// Cleanup promptly. The timeout is shrunk for the test so it doesn't wait out
// the real production duration.
func TestCleanupBoundedWhenDockerHangs(t *testing.T) {
	original := containerCleanupTimeout
	containerCleanupTimeout = 50 * time.Millisecond
	t.Cleanup(func() { containerCleanupTimeout = original })

	removeSawCancellation := make(chan struct{}, 1)
	mock := &mockDockerClient{
		imageBuildFunc: func(ctx context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(`{"stream":"ok"}`))}, nil
		},
		containerAttachFunc: func(ctx context.Context, _ string, _ client.ContainerAttachOptions) (client.ContainerAttachResult, error) {
			return newHijackedResponse(""), nil
		},
		containerRemoveFunc: func(ctx context.Context, _ string, _ client.ContainerRemoveOptions) (client.ContainerRemoveResult, error) {
			// A hung engine: only returns once the caller's context gives up.
			<-ctx.Done()
			removeSawCancellation <- struct{}{}
			return client.ContainerRemoveResult{}, ctx.Err()
		},
	}
	b := newContainerBackend(mock, "")

	proc, err := b.Start(context.Background(), &model.Task{}, nil, &model.ContainerExecution{
		Script:    "echo test",
		BaseImage: "alpine",
	})
	require.NoError(t, err)

	done := make(chan struct{})
	go func() {
		proc.Cleanup()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Cleanup blocked forever against a hung Docker client — the bounded context did not fire")
	}

	select {
	case <-removeSawCancellation:
	default:
		t.Fatal("ContainerRemove never observed its context being cancelled")
	}
}

// TestForceKillBoundedWhenDockerHangs pins the fix for the shutdown-freeze
// bug: ForceKill's ContainerKill call used context.Background(), and
// forceKillSurvivors (internal/runtime/manager.go) calls ForceKill
// synchronously while holding the task manager's lock. A Docker/Podman engine
// that merely hangs (not fails fast like "unreachable") would therefore block
// that lock forever — freezing every other task operation, not just this
// run's shutdown. ForceKill must bound the call with containerCleanupTimeout
// the same way Cleanup already does.
func TestForceKillBoundedWhenDockerHangs(t *testing.T) {
	original := containerCleanupTimeout
	containerCleanupTimeout = 50 * time.Millisecond
	t.Cleanup(func() { containerCleanupTimeout = original })

	killSawCancellation := make(chan struct{}, 1)
	mock := &mockDockerClient{
		imageBuildFunc: func(ctx context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(`{"stream":"ok"}`))}, nil
		},
		containerAttachFunc: func(ctx context.Context, _ string, _ client.ContainerAttachOptions) (client.ContainerAttachResult, error) {
			return newHijackedResponse(""), nil
		},
		containerKillFunc: func(ctx context.Context, _ string, _ client.ContainerKillOptions) (client.ContainerKillResult, error) {
			// A hung engine: only returns once the caller's context gives up.
			<-ctx.Done()
			killSawCancellation <- struct{}{}
			return client.ContainerKillResult{}, ctx.Err()
		},
	}
	b := newContainerBackend(mock, "")

	proc, err := b.Start(context.Background(), &model.Task{}, nil, &model.ContainerExecution{
		Script:    "echo test",
		BaseImage: "alpine",
	})
	require.NoError(t, err)

	done := make(chan struct{})
	go func() {
		proc.ForceKill()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ForceKill blocked forever against a hung Docker client — the bounded context did not fire")
	}

	select {
	case <-killSawCancellation:
	default:
		t.Fatal("ContainerKill never observed its context being cancelled")
	}
}

// TestGracefulStopContainerHonoursGracePeriod proves the ContainerStop bound
// added alongside the ForceKill fix never cuts short the operator-configured
// graceful_stop window: the call must still be in flight (not yet cancelled)
// once graceful_stop has elapsed, and only the safety margin on top of it may
// time the call out.
func TestGracefulStopContainerHonoursGracePeriod(t *testing.T) {
	original := containerCleanupTimeout
	containerCleanupTimeout = 50 * time.Millisecond
	t.Cleanup(func() { containerCleanupTimeout = original })

	const graceful = 200 * time.Millisecond
	stillWaitingAtGrace := make(chan bool, 1)
	mock := &mockDockerClient{
		containerStopFunc: func(ctx context.Context, _ string, _ client.ContainerStopOptions) (client.ContainerStopResult, error) {
			timer := time.NewTimer(graceful)
			defer timer.Stop()
			select {
			case <-timer.C:
				stillWaitingAtGrace <- true
			case <-ctx.Done():
				stillWaitingAtGrace <- false
			}
			return client.ContainerStopResult{}, nil
		},
	}
	b := newContainerBackend(mock, "")

	done := make(chan struct{})
	go func() {
		b.gracefulStopContainer("ctr", &model.Task{GracefulStop: durPtr(graceful)}, containerCleanupTimeout)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("gracefulStopContainer never returned")
	}

	require.True(t, <-stillWaitingAtGrace,
		"the bounding context must not fire before the configured graceful_stop window elapses")
}

// blockingConn is a net.Conn whose Read blocks until Close is called — it models
// an attach stream from a wedged engine that never EOFs on its own.
type blockingConn struct {
	r *io.PipeReader
}

func (c *blockingConn) Read(b []byte) (int, error)       { return c.r.Read(b) }
func (c *blockingConn) Write(b []byte) (int, error)      { return len(b), nil }
func (c *blockingConn) Close() error                     { return c.r.Close() }
func (c *blockingConn) LocalAddr() net.Addr              { return nil }
func (c *blockingConn) RemoteAddr() net.Addr             { return nil }
func (c *blockingConn) SetDeadline(time.Time) error      { return nil }
func (c *blockingConn) SetReadDeadline(time.Time) error  { return nil }
func (c *blockingConn) SetWriteDeadline(time.Time) error { return nil }

func newBlockingHijackedResponse() client.ContainerAttachResult {
	pr, _ := io.Pipe() // write end never used: the read side blocks until Close
	return client.ContainerAttachResult{HijackedResponse: client.NewHijackedResponse(&blockingConn{r: pr}, "")}
}

// TestStartWedgedEngineDoesNotHangRun pins the remaining half of the hung-engine
// fix: bounding ForceKill/Cleanup/ContainerStop is not enough on its own,
// because a wedged engine — one that accepts the socket but never reports the
// container's exit and never EOFs the attach stream — pins the run goroutine in
// two places the earlier bounds don't reach: the stream copy (which runs before
// Process.Wait) and ContainerWait itself, whose context was deliberately
// un-cancelable. A stop/timeout must still drive the run to a terminal state
// within a bounded window: the stop watcher escalates to a SIGKILL and, when
// even that goes unanswered, severs the local attach + wait so the run can
// finalize instead of hanging — and, with it, freezing daemon shutdown.
func TestStartWedgedEngineDoesNotHangRun(t *testing.T) {
	original := containerCleanupTimeout
	containerCleanupTimeout = 50 * time.Millisecond
	t.Cleanup(func() { containerCleanupTimeout = original })

	mock := &mockDockerClient{
		imageBuildFunc: func(ctx context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(`{"stream":"ok"}`))}, nil
		},
		containerAttachFunc: func(ctx context.Context, _ string, _ client.ContainerAttachOptions) (client.ContainerAttachResult, error) {
			return newBlockingHijackedResponse(), nil
		},
		// The exit is never reported until the wait's own context is cancelled —
		// the give-up escape hatch the fix adds.
		containerWaitFunc: func(ctx context.Context, _ string, _ client.ContainerWaitOptions) client.ContainerWaitResult {
			errCh := make(chan error, 1)
			go func() {
				<-ctx.Done()
				errCh <- ctx.Err()
			}()
			return client.ContainerWaitResult{Result: make(chan container.WaitResponse), Error: errCh}
		},
		// Stop and kill both hang until their own bounded context gives up: the
		// engine never actually acts on them.
		containerStopFunc: func(ctx context.Context, _ string, _ client.ContainerStopOptions) (client.ContainerStopResult, error) {
			<-ctx.Done()
			return client.ContainerStopResult{}, ctx.Err()
		},
		containerKillFunc: func(ctx context.Context, _ string, _ client.ContainerKillOptions) (client.ContainerKillResult, error) {
			<-ctx.Done()
			return client.ContainerKillResult{}, ctx.Err()
		},
	}
	b := newContainerBackend(mock, "")

	ctx, cancel := context.WithCancel(context.Background())
	proc, err := b.Start(ctx, &model.Task{}, nil, &model.ContainerExecution{Script: "sleep 100", BaseImage: "alpine"})
	require.NoError(t, err)

	// Mirror the executor's real ordering: drain both streams to EOF (where the
	// run goroutine blocks first), then Wait, then Cleanup.
	finished := make(chan struct{})
	go func() {
		_ = proc.Output(io.Discard, io.Discard)
		proc.Wait()
		proc.Cleanup()
		close(finished)
	}()

	cancel() // a stop/timeout cancels the run ctx

	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("a wedged engine froze the run: stream+wait never finalized after the run ctx was cancelled")
	}
}

func TestRemoveContainerLogsError(t *testing.T) {
	called := false
	mock := &mockDockerClient{
		containerRemoveFunc: func(ctx context.Context, ctr string, options client.ContainerRemoveOptions) (client.ContainerRemoveResult, error) {
			called = true
			return client.ContainerRemoveResult{}, fmt.Errorf("remove failed")
		},
	}
	b := newContainerBackend(mock, "")

	// Should not panic, should log warning
	b.removeContainer(context.Background(), "test-id")
	assert.True(t, called)
}

// A removed task's cached image goes with it, parent layers included, but
// never by force: an image a container still uses stays.
func TestExecutorForgetTaskRemovesContainerImage(t *testing.T) {
	removed := make(chan client.ImageRemoveOptions, 1)
	var removedTag string
	mock := &mockDockerClient{imageRemoveFunc: func(_ context.Context, tag string, opts client.ImageRemoveOptions) (client.ImageRemoveResult, error) {
		removedTag = tag
		removed <- opts
		return client.ImageRemoveResult{}, nil
	}}
	e := newTestExecutor(t, Options{Docker: newContainerBackend(mock, "fp")})

	e.ForgetTask(&model.Task{Name: "shell-task", Run: "true"}) // nothing kept, nothing removed
	e.ForgetTask(&model.Task{Name: "ctr", ExecutionDef: &model.ContainerExecution{BaseImage: "alpine"}})

	select {
	case opts := <-removed:
		assert.Equal(t, imageTag("fp", "ctr"), removedTag)
		assert.Equal(t, client.ImageRemoveOptions{PruneChildren: true}, opts)
	case <-time.After(2 * time.Second):
		t.Fatal("the removed container task's image was never removed")
	}
}

func TestPruneLogsError(t *testing.T) {
	called := false
	mock := &mockDockerClient{
		imagePruneFunc: func(context.Context, client.ImagePruneOptions) (client.ImagePruneResult, error) {
			called = true
			return client.ImagePruneResult{}, fmt.Errorf("prune failed")
		},
	}
	builder := &ImageBuilder{docker: mock}

	// Should not panic, should log warning
	builder.prune(context.Background(), "test-tag")
	assert.True(t, called)
}

func TestStartBuildOutputMultipleMessages(t *testing.T) {
	// Build output with multiple JSON messages, none being errors
	messages := []string{
		`{"stream":"Step 1/3 : FROM alpine"}`,
		`{"stream":"Step 2/3 : COPY script.sh /script.sh"}`,
		`{"stream":"Step 3/3 : ENTRYPOINT [\"/bin/sh\"]"}`,
	}
	buildBody := strings.Join(messages, "\n")

	mock := &mockDockerClient{
		imageBuildFunc: func(ctx context.Context, buildContext io.Reader, options client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{
				Body: io.NopCloser(strings.NewReader(buildBody)),
			}, nil
		},
		containerAttachFunc: func(ctx context.Context, ctr string, options client.ContainerAttachOptions) (client.ContainerAttachResult, error) {
			return newHijackedResponse(""), nil
		},
	}
	b := newContainerBackend(mock, "")

	proc, err := b.Start(context.Background(), &model.Task{}, nil, &model.ContainerExecution{
		Script:    "echo ok",
		BaseImage: "alpine",
	})
	require.NoError(t, err)
	require.NotNil(t, proc)
	proc.Cleanup()
}

func TestStartPassesBuildOptions(t *testing.T) {
	var capturedTags []string
	mock := &mockDockerClient{
		imageBuildFunc: func(ctx context.Context, buildContext io.Reader, options client.ImageBuildOptions) (client.ImageBuildResult, error) {
			capturedTags = options.Tags
			assert.True(t, options.Remove)
			assert.True(t, options.ForceRemove)
			return client.ImageBuildResult{
				Body: io.NopCloser(strings.NewReader(`{"stream":"ok"}`)),
			}, nil
		},
		containerAttachFunc: func(ctx context.Context, ctr string, options client.ContainerAttachOptions) (client.ContainerAttachResult, error) {
			return newHijackedResponse(""), nil
		},
	}
	b := newContainerBackend(mock, "")

	proc, err := b.Start(context.Background(), &model.Task{}, nil, &model.ContainerExecution{
		Script:    "echo test",
		BaseImage: "alpine",
	})
	require.NoError(t, err)
	require.Len(t, capturedTags, 1)
	assert.True(t, strings.HasPrefix(capturedTags[0], "runwisp-task-"))
	proc.Cleanup()
}

// Verify that HijackedResponse is correctly used in attach - use real struct
func TestContainerAttachOptions(t *testing.T) {
	var capturedOpts client.ContainerAttachOptions
	mock := &mockDockerClient{
		imageBuildFunc: func(ctx context.Context, buildContext io.Reader, options client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{
				Body: io.NopCloser(strings.NewReader(`{"stream":"ok"}`)),
			}, nil
		},
		containerAttachFunc: func(ctx context.Context, ctr string, options client.ContainerAttachOptions) (client.ContainerAttachResult, error) {
			capturedOpts = options
			return newHijackedResponse(""), nil
		},
	}
	b := newContainerBackend(mock, "")

	proc, err := b.Start(context.Background(), &model.Task{}, nil, &model.ContainerExecution{
		Script:    "echo hello",
		BaseImage: "alpine",
	})
	require.NoError(t, err)

	assert.True(t, capturedOpts.Stream)
	assert.True(t, capturedOpts.Stdout)
	assert.True(t, capturedOpts.Stderr)
	proc.Cleanup()
}

// Verify build context tar content is valid for the Docker daemon
func TestBuildContextTarValidity(t *testing.T) {
	ctr := &model.ContainerExecution{
		BaseImage:  "alpine:3.18",
		Script:     "#!/bin/bash\nset -e\necho 'test script'",
		Dockerfile: "FROM alpine:3.18\nCOPY script.sh /\nENTRYPOINT [\"/bin/sh\", \"/script.sh\"]",
	}

	reader, err := BuildContext(ctr)
	require.NoError(t, err)

	var buf bytes.Buffer
	_, err = io.Copy(&buf, reader)
	require.NoError(t, err)

	tr := tar.NewReader(&buf)
	var fileCount int
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		require.True(t, header.Size >= 0)
		fileCount++

		content := make([]byte, header.Size)
		_, err = io.ReadFull(tr, content)
		require.NoError(t, err)

		if header.Name == "Dockerfile" {
			assert.Equal(t, ctr.Dockerfile, string(content))
		}
	}
	assert.Equal(t, 2, fileCount)
}

func TestStartCleanupBuildError(t *testing.T) {
	// Verify that build body is properly closed even on JSON error in stream
	bodyClosed := false
	errBody := &trackingCloser{
		Reader: strings.NewReader(`{"error":"syntax error in Dockerfile"}`),
		onClose: func() {
			bodyClosed = true
		},
	}

	mock := &mockDockerClient{
		imageBuildFunc: func(ctx context.Context, buildContext io.Reader, options client.ImageBuildOptions) (client.ImageBuildResult, error) {
			return client.ImageBuildResult{Body: errBody}, nil
		},
	}
	b := newContainerBackend(mock, "")

	_, err := b.Start(context.Background(), &model.Task{}, nil, &model.ContainerExecution{
		Script:    "echo test",
		BaseImage: "alpine",
	})
	require.Error(t, err)
	assert.True(t, bodyClosed, "build response body should be closed on error")
}

type trackingCloser struct {
	io.Reader
	onClose func()
}

func (tc *trackingCloser) Close() error {
	if tc.onClose != nil {
		tc.onClose()
	}
	return nil
}

// Ensure ReadLogMeta is json-compatible by testing the build output JSON parsing
func TestBuildOutputJSONParsing(t *testing.T) {
	messages := []struct {
		input    string
		hasError bool
	}{
		{`{"stream":"Step 1/1"}`, false},
		{`{"error":"failed to build"}`, true},
		{`not json at all`, false},
		{`{"aux":{"ID":"sha256:abc123"}}`, false},
	}

	for _, msg := range messages {
		type buildMessage struct {
			Error string `json:"error,omitempty"`
		}
		var bm buildMessage
		if err := json.Unmarshal([]byte(msg.input), &bm); err == nil {
			if msg.hasError {
				assert.NotEmpty(t, bm.Error)
			} else {
				assert.Empty(t, bm.Error)
			}
		}
	}
}

// Lines keep the order of the attach stream's frames: split into a stdout and
// a stderr reader, a loop alternating the two came out grouped by stream.
func TestExecute_ContainerOutputKeepsStreamOrder(t *testing.T) {
	var frames, want []byte
	for i := range 50 {
		out, errLine := fmt.Sprintf("out%d\n", i), fmt.Sprintf("err%d\n", i)
		frames = append(frames, dockerFrame(1, out)...)
		frames = append(frames, dockerFrame(2, errLine)...)
		want = append(want, out+errLine...)
	}
	mock := &mockDockerClient{
		imageBuildFunc: buildStream(),
		containerAttachFunc: func(context.Context, string, client.ContainerAttachOptions) (client.ContainerAttachResult, error) {
			conn := &mockConn{Reader: bytes.NewReader(frames)}
			return client.ContainerAttachResult{HijackedResponse: client.NewHijackedResponse(conn, "")}, nil
		},
	}
	eb := events.NewEventBus()
	var got []byte
	var mu sync.Mutex
	eb.Subscribe(events.EventLogLine, func(e events.Event) {
		if line, ok := e.Data.(events.LogLineEvent); ok && line.Stream != logutil.StreamSystem {
			mu.Lock()
			got = append(got, line.Text+"\n"...)
			mu.Unlock()
		}
	})
	e := newTestExecutor(t, Options{EventBus: eb, Docker: newContainerBackend(mock, "")})
	task := &model.Task{Name: "ctr", ExecutionDef: &model.ContainerExecution{BaseImage: "alpine"}}

	result := e.Execute(context.Background(), task, &model.Run{ID: "run-1"})

	require.NoError(t, result.Error)
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, string(want), string(got))
}
