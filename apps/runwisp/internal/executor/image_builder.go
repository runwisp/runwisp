// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"log/slog"

	"github.com/moby/moby/client"
	"github.com/oklog/ulid/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// ImageBuilder handles Docker image creation from execution definitions.
type ImageBuilder struct {
	docker dockerClient
}

func (b *ImageBuilder) Build(ctx context.Context, ctr *model.ContainerExecution) (string, error) {
	buildCtx, err := BuildContext(ctr)
	if err != nil {
		return "", fmt.Errorf("build context: %w", err)
	}

	// Image repository names must be lowercase (Docker and Podman both reject
	// uppercase), and a ULID's Crockford base32 is uppercase.
	imageTag := "runwisp-task-" + strings.ToLower(ulid.Make().String())

	buildResp, err := b.docker.ImageBuild(ctx, buildCtx, client.ImageBuildOptions{
		Tags:        []string{imageTag},
		Remove:      true,
		ForceRemove: true,
	})
	if err != nil {
		return "", cmp.Or(buildInterrupted(ctx), fmt.Errorf("docker build: %w", err))
	}

	defer buildResp.Body.Close()
	// The build's own output goes into the run's log as it arrives, so a slow
	// build shows progress and a failed one shows why (the apk/apt error the
	// final error message leaves out).
	out := &buildLog{emit: runLogFrom(ctx)}
	defer out.flush()
	decoder := json.NewDecoder(buildResp.Body)
	type buildMessage struct {
		Stream string `json:"stream,omitempty"`
		Error  string `json:"error,omitempty"`
	}
	for {
		var msg buildMessage
		if err := decoder.Decode(&msg); err != nil {
			if err == io.EOF {
				break
			}
			// A non-EOF decode error means the stream is malformed; the decoder
			// does not advance past a syntax error, so continuing would busy-loop
			// forever on the same bytes. Bail out and surface the failure.
			return "", cmp.Or(buildInterrupted(ctx), fmt.Errorf("docker build: decode response stream: %w", err))
		}
		out.write(msg.Stream)
		if msg.Error != "" {
			return "", fmt.Errorf("docker build failed: %s", strings.TrimSpace(msg.Error))
		}
	}

	return imageTag, nil
}

// buildInterrupted explains a build cut short by ctx, where the engine's own
// error says only "context canceled" or "context deadline exceeded"; nil when
// ctx is still live.
func buildInterrupted(ctx context.Context) error {
	switch ctx.Err() {
	case nil:
		return nil
	case context.DeadlineExceeded:
		// ponytail: the timeout clock starts with the run, so it counts the
		// build; starting it at container start needs the run manager to arm
		// it after Backend.Start instead of before.
		return errors.New("timed out during the image build (the task's timeout counts the build)")
	default:
		return errors.New("stopped during the image build")
	}
}

// buildLogPrefix marks a run log line as image build output.
const buildLogPrefix = "[build] "

// maxBuildLogLine bounds the unterminated line buildLog holds, so a build
// step drawing a progress bar with no newline can't grow it without limit.
const maxBuildLogLine = 64 * 1024

// buildLog splits the build stream, whose chunks need not end on a line
// boundary, into one run log line per output line.
type buildLog struct {
	emit    func(string)
	partial string
}

func (l *buildLog) write(chunk string) {
	s := l.partial + chunk
	for {
		i := strings.IndexByte(s, '\n')
		if i < 0 {
			break
		}
		l.line(s[:i])
		s = s[i+1:]
	}
	l.partial = s
	if len(l.partial) > maxBuildLogLine {
		l.flush()
	}
}

// flush emits the unterminated rest, if any.
func (l *buildLog) flush() {
	if l.partial != "" {
		l.line(l.partial)
		l.partial = ""
	}
}

// line emits one line as a terminal would show it: a carriage return
// overwrites what came before it (a progress bar), and a blank line is dropped.
func (l *buildLog) line(s string) {
	s = strings.TrimRight(s, "\r")
	if i := strings.LastIndexByte(s, '\r'); i >= 0 {
		s = s[i+1:]
	}
	if strings.TrimSpace(s) != "" {
		l.emit(buildLogPrefix + s)
	}
}

// Remove deletes a previously built image.
func (b *ImageBuilder) Remove(ctx context.Context, imageTag string) {
	if _, err := b.docker.ImageRemove(ctx, imageTag, client.ImageRemoveOptions{Force: true}); err != nil {
		slog.Warn("Failed to remove image", "tag", imageTag, "err", err)
	}
}

// BuildContext creates a tar archive containing the Dockerfile and script
// for the given container execution.
func BuildContext(ctr *model.ContainerExecution) (io.Reader, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)

	dockerfile := ctr.BuildDockerfile()
	if err := addTarFile(tw, "Dockerfile", []byte(dockerfile)); err != nil {
		return nil, err
	}

	if err := addTarFile(tw, "script.sh", []byte(ctr.ScriptFile())); err != nil {
		return nil, err
	}

	if err := tw.Close(); err != nil {
		return nil, fmt.Errorf("close tar: %w", err)
	}

	return &buf, nil
}

func addTarFile(tw *tar.Writer, name string, data []byte) error {
	header := &tar.Header{
		Name: name,
		Size: int64(len(data)),
		Mode: 0755,
	}
	if err := tw.WriteHeader(header); err != nil {
		return fmt.Errorf("write tar header %s: %w", name, err)
	}
	if _, err := tw.Write(data); err != nil {
		return fmt.Errorf("write tar data %s: %w", name, err)
	}
	return nil
}
