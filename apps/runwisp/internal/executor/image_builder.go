// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"log/slog"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

type ImageBuilder struct {
	docker dockerClient
}

// imageLabel marks an image with its tag, so pruning can tell this daemon's
// builds of one task from everything else on the engine.
const imageLabel = "com.runwisp.image"

// imageTag names a task's image, one per task and daemon (scope), so an
// unchanged script finds every layer cached. Hex, as repository names must be
// lowercase.
func imageTag(scope, taskName string) string {
	sum := sha256.Sum256([]byte(scope + "\x00" + taskName))
	return "runwisp-task-" + hex.EncodeToString(sum[:10])
}

// Build builds ctr's image under tag and returns its ID. Run the ID, not the
// tag: the tag may move to a newer build while this run is starting.
func (b *ImageBuilder) Build(ctx context.Context, ctr *model.ContainerExecution, tag string) (string, error) {
	buildCtx, err := BuildContext(ctr)
	if err != nil {
		return "", fmt.Errorf("build context: %w", err)
	}

	buildResp, err := b.docker.ImageBuild(ctx, buildCtx, client.ImageBuildOptions{
		Tags:        []string{tag},
		Labels:      map[string]string{imageLabel: tag},
		Remove:      true,
		ForceRemove: true,
	})
	if err != nil {
		return "", cmp.Or(buildInterrupted(ctx), fmt.Errorf("docker build: %w", err))
	}

	defer buildResp.Body.Close()
	// Goes into the run's log as it arrives: a failed build shows why there (the
	// apk or apt error the final message leaves out).
	out := &buildLog{emit: runLogFrom(ctx)}
	defer out.flush()
	decoder := json.NewDecoder(buildResp.Body)
	type buildMessage struct {
		Stream string          `json:"stream,omitempty"`
		Error  string          `json:"error,omitempty"`
		Aux    json.RawMessage `json:"aux,omitempty"`
	}
	imageID := tag
	for {
		var msg buildMessage
		if err := decoder.Decode(&msg); err != nil {
			if err == io.EOF {
				break
			}
			// The decoder does not advance past a syntax error, so going on would loop
			// forever on the same bytes.
			return "", cmp.Or(buildInterrupted(ctx), fmt.Errorf("docker build: decode response stream: %w", err))
		}
		out.write(msg.Stream)
		if msg.Error != "" {
			return "", fmt.Errorf("docker build failed: %s", strings.TrimSpace(msg.Error))
		}
		var aux struct{ ID string }
		if json.Unmarshal(msg.Aux, &aux) == nil && aux.ID != "" {
			imageID = aux.ID
		}
	}

	b.prune(ctx, tag)
	return imageID, nil
}

// buildInterrupted explains a build cut short by a stop, where the engine only
// says "context canceled"; nil when ctx is live. The timeout starts after the
// build.
func buildInterrupted(ctx context.Context) error {
	if ctx.Err() == nil {
		return nil
	}
	return errors.New("stopped during the image build")
}

const buildLogPrefix = "[build] "

// maxBuildLogLine bounds the unterminated line buildLog holds (a progress bar
// with no newline).
const maxBuildLogLine = 64 * 1024

// buildLog splits the build stream, whose chunks may end anywhere, into lines.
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

func (l *buildLog) flush() {
	if l.partial != "" {
		l.line(l.partial)
		l.partial = ""
	}
}

// line emits a line as a terminal would show it: a carriage return overwrites
// what came before it. Blank lines are dropped.
func (l *buildLog) line(s string) {
	s = strings.TrimRight(s, "\r")
	if i := strings.LastIndexByte(s, '\r'); i >= 0 {
		s = s[i+1:]
	}
	if strings.TrimSpace(s) != "" {
		l.emit(buildLogPrefix + s)
	}
}

// remove deletes the image tag names. Not forced: an image a container still
// uses stays. A missing image is not an error.
func (b *ImageBuilder) remove(ctx context.Context, tag string) {
	_, err := b.docker.ImageRemove(ctx, tag, client.ImageRemoveOptions{PruneChildren: true})
	if err != nil && !cerrdefs.IsNotFound(err) {
		slog.Warn("Failed to remove a removed task's image", "tag", tag, "err", err)
	}
}

// prune removes the task's superseded builds, which lost their tag to a newer
// one. The label filter keeps it to those. The engine skips an image still in
// use; the next build gets it.
func (b *ImageBuilder) prune(ctx context.Context, tag string) {
	filters := make(client.Filters).Add("dangling", "true").Add("label", imageLabel+"="+tag)
	if _, err := b.docker.ImagePrune(ctx, client.ImagePruneOptions{Filters: filters}); err != nil {
		slog.Warn("Failed to prune superseded images", "tag", tag, "err", err)
	}
}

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
