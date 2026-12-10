// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"context"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// buildStream is a fake build response body made of the given JSON messages.
func buildStream(msgs ...string) func(context.Context, io.Reader, client.ImageBuildOptions) (client.ImageBuildResult, error) {
	return func(context.Context, io.Reader, client.ImageBuildOptions) (client.ImageBuildResult, error) {
		return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(strings.Join(msgs, "\n")))}, nil
	}
}

// The build's output reaches the run log line by line, so a failed build
// shows the step's own error, not just "exit status 7".
func TestImageBuilder_Build_StreamsOutputToRunLog(t *testing.T) {
	mock := &mockDockerClient{imageBuildFunc: buildStream(
		`{"stream":"STEP 1/2: FROM alpine\n"}`,
		`{"stream":"ERROR: unable to select packages:\n  nope (no such "}`,
		`{"stream":"package)\n"}`,
		`{"stream":"\n"}`,
		`{"stream":"fetching 10%\rfetching 100%\n"}`,
		`{"stream":"no newline at the end"}`,
		`{"error":"building at STEP \"RUN apk add nope\": exit status 1"}`,
	)}
	var lines []string
	ctx := withRunLog(context.Background(), func(s string) { lines = append(lines, s) })

	_, err := (&ImageBuilder{docker: mock}).Build(ctx, &model.ContainerExecution{BaseImage: "alpine"}, "t")

	require.ErrorContains(t, err, "exit status 1")
	assert.Equal(t, []string{
		"[build] STEP 1/2: FROM alpine",
		"[build] ERROR: unable to select packages:",
		"[build]   nope (no such package)",
		"[build] fetching 100%",
		"[build] no newline at the end",
	}, lines)
}

// The executor hands the backend its run log, so build lines land in the
// run's log file ahead of the container's own output.
func TestExecute_ContainerBuildOutputInRunLog(t *testing.T) {
	mock := &mockDockerClient{
		imageBuildFunc: buildStream(`{"stream":"STEP 1/4: FROM alpine\n"}`),
		containerAttachFunc: func(context.Context, string, client.ContainerAttachOptions) (client.ContainerAttachResult, error) {
			return newHijackedResponse("hello\n"), nil
		},
	}
	eb := events.NewEventBus()
	getLogPath := captureLogPath(eb)
	e := newTestExecutor(t, Options{EventBus: eb, Docker: newContainerBackend(mock, "")})
	task := &model.Task{Name: "ctr", ExecutionDef: &model.ContainerExecution{BaseImage: "alpine", Script: "echo hello"}}

	result := e.Execute(context.Background(), task, &model.Run{ID: "run-1"})

	require.NoError(t, result.Error)
	log, err := os.ReadFile(getLogPath())
	require.NoError(t, err)
	assert.Contains(t, string(log), "[build] STEP 1/4: FROM alpine")
	assert.Less(t, strings.Index(string(log), "[build]"), strings.Index(string(log), "hello"))
}

// blockingBuild is a build whose response stream ends only when ctx does, with
// the bare context error the engine client reports.
func blockingBuild(ctx context.Context, _ io.Reader, _ client.ImageBuildOptions) (client.ImageBuildResult, error) {
	pr, pw := io.Pipe()
	go func() {
		<-ctx.Done()
		pw.CloseWithError(ctx.Err())
	}()
	return client.ImageBuildResult{Body: pr}, nil
}

// A build cut short by a stop says so, instead of "docker build: decode
// response stream: context canceled".
func TestImageBuilder_Build_StoppedSaysWhy(t *testing.T) {
	builder := &ImageBuilder{docker: &mockDockerClient{imageBuildFunc: blockingBuild}}

	stopped, stop := context.WithCancel(context.Background())
	time.AfterFunc(10*time.Millisecond, stop)
	_, err := builder.Build(stopped, &model.ContainerExecution{BaseImage: "alpine"}, "t")
	require.EqualError(t, err, "stopped during the image build")
}

// A container task's timeout starts with its container: a build longer than
// the timeout used to time the run out before the container ever started.
func TestExecute_ContainerTimeoutStartsAfterBuild(t *testing.T) {
	const timeout = 50 * time.Millisecond
	exited := make(chan struct{})
	var stopOnce sync.Once
	mock := &mockDockerClient{
		imageBuildFunc: func(context.Context, io.Reader, client.ImageBuildOptions) (client.ImageBuildResult, error) {
			time.Sleep(2 * timeout) // a cold build, longer than the timeout
			return client.ImageBuildResult{Body: io.NopCloser(strings.NewReader(`{"stream":"ok"}`))}, nil
		},
		// The container runs until it is stopped.
		containerWaitFunc: func(context.Context, string, client.ContainerWaitOptions) client.ContainerWaitResult {
			ch := make(chan container.WaitResponse, 1)
			go func() {
				<-exited
				ch <- container.WaitResponse{StatusCode: 143}
			}()
			return client.ContainerWaitResult{Result: ch, Error: make(chan error)}
		},
		containerStopFunc: func(context.Context, string, client.ContainerStopOptions) (client.ContainerStopResult, error) {
			stopOnce.Do(func() { close(exited) })
			return client.ContainerStopResult{}, nil
		},
	}
	e := newTestExecutor(t, Options{Docker: newContainerBackend(mock, "")})
	task := &model.Task{Name: "ctr", Timeout: durPtr(timeout), ExecutionDef: &model.ContainerExecution{BaseImage: "alpine"}}
	ctx, cancel := task.WithTimeout(context.Background()) // as the run manager arms it
	defer cancel()

	result := e.Execute(ctx, task, &model.Run{ID: "run-1"})

	assert.Equal(t, 143, result.ExitCode, "the container started and was stopped by the timeout")
	assert.Equal(t, model.ReasonTimeout, result.EndReason())
}

// A run stopped mid-build ends stopped, with a line saying it never started.
func TestExecute_StopDuringBuild(t *testing.T) {
	eb := events.NewEventBus()
	getLogPath := captureLogPath(eb)
	e := newTestExecutor(t, Options{EventBus: eb, Docker: newContainerBackend(&mockDockerClient{imageBuildFunc: blockingBuild}, "")})
	task := &model.Task{Name: "ctr", ExecutionDef: &model.ContainerExecution{BaseImage: "alpine"}}
	ctx, stop := context.WithCancel(context.Background())
	time.AfterFunc(10*time.Millisecond, stop)

	result := e.Execute(ctx, task, &model.Run{ID: "run-1"})

	assert.True(t, result.Stopped)
	log, err := os.ReadFile(getLogPath())
	require.NoError(t, err)
	assert.Contains(t, string(log), "container execution did not start: stopped during the image build")
}
