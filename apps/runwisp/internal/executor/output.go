// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"sync/atomic"

	"log/slog"

	"github.com/charmbracelet/x/ansi"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

const (
	StreamReadBufferSize = 16 * 1024
	MaxLineBufferSize    = 64 * 1024 // 64KB max cells per row before an oversized-line split
)

// outputMatcher checks lines against a task's `failures` output patterns. It is
// shared by the stdout and stderr goroutines.
type outputMatcher struct {
	res     []*regexp.Regexp
	matched atomic.Pointer[regexp.Regexp] // first pattern that matched
}

// match reports the pattern text matched, only for the first match: one decides
// the outcome. Terminal escape codes are ignored.
func (m *outputMatcher) match(text string) (*regexp.Regexp, bool) {
	if len(m.res) == 0 || m.matched.Load() != nil {
		return nil, false
	}
	text = ansi.Strip(text)
	for _, re := range m.res {
		if re.MatchString(text) && m.matched.CompareAndSwap(nil, re) {
			return re, true
		}
	}
	return nil, false
}

func (m *outputMatcher) pattern() string {
	if re := m.matched.Load(); re != nil {
		return re.String()
	}
	return ""
}

type runLogKey struct{}

// withRunLog lets a backend write to the run's log before its process exists
// (an image build). It rides on ctx because only the container backend needs
// it.
func withRunLog(ctx context.Context, log func(string)) context.Context {
	return context.WithValue(ctx, runLogKey{}, log)
}

// runLogFrom returns withRunLog's log, or a no-op when there is none (a health
// check probe).
func runLogFrom(ctx context.Context) func(string) {
	if log, ok := ctx.Value(runLogKey{}).(func(string)); ok {
		return log
	}
	return func(string) {}
}

// streamProcessOutput copies the output into the run's log until it ends.
// Panics are recovered so a misbehaving backend cannot abort Execute.
func (r *RoutingExecutor) streamProcessOutput(proc *Process, writer *LogWriter, task *model.Task, run *model.Run, matcher *outputMatcher) {
	var wg sync.WaitGroup
	r.streamOne(&wg, proc.Stdout, writer, task, run, matcher, logutil.StreamStdout)
	r.streamOne(&wg, proc.Stderr, writer, task, run, matcher, logutil.StreamStderr)
	if proc.Output != nil {
		wg.Go(func() {
			defer func() {
				if rec := recover(); rec != nil {
					slog.Error("Recovered from panic in output copy", "task", task.Name, "err", rec)
				}
			}()
			r.copyOutput(proc.Output, writer, task, run, matcher)
		})
	}
	if proc.Notices != nil {
		for msg := range proc.Notices {
			r.systemLine(writer, task, run, msg)
		}
	}
	wg.Wait()
}

func (r *RoutingExecutor) streamOne(wg *sync.WaitGroup, reader io.ReadCloser, writer *LogWriter, task *model.Task, run *model.Run, matcher *outputMatcher, stream string) {
	if reader == nil {
		return
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("Recovered from panic in stream", "stream", stream, "task", task.Name, "err", rec)
			}
		}()
		r.streamToFile(reader, writer, task, run, matcher, stream)
	}()
}

func (r *RoutingExecutor) prepareLogWriter(task *model.Task, run *model.Run, killer *runKiller) (*LogWriter, string, error) {
	logPath := logutil.ResolveRunLogPath(r.logDir, task.Name, run.ID, run.CreatedAt)
	if err := os.MkdirAll(filepath.Dir(logPath), 0755); err != nil {
		return nil, "", fmt.Errorf("create task log dir: %w", err)
	}

	writer, err := NewLogWriter(LogWriterOpts{
		LogPath:     logPath,
		MaxSize:     task.LogMaxSize,
		Overflow:    task.LogOnFull,
		Kill:        func() { killer.kill(model.ReasonLogOverflow) },
		MinFreeDisk: r.minFreeDisk.Load(),
		LogDir:      r.logDir,
		Now:         r.clock,
		OnDiskPressure: func(free, minFree int64, killed bool) {
			r.eventBus.Publish(events.EventLogDiskPressure, events.LogDiskPressureEvent{
				TaskName:     task.Name,
				RunID:        run.ID,
				FreeBytes:    free,
				MinFreeBytes: minFree,
				KilledTask:   killed,
			})
		},
	})
	if err != nil {
		return nil, "", err
	}
	return writer, logPath, nil
}

// commitGroup writes one commit group (K lines for a multi-line redraw) and
// publishes each line. Frame history hangs on the group's first written line.
// publish also gets lines the log dropped (lineNum < 0), to inspect them.
func commitGroup(
	writer *LogWriter,
	stream string,
	lines []committedLine,
	frames [][]string,
	redact *secretRedactor,
	publish func(text string, lineNum int64, continued bool, frameCount int),
) {
	// The one place secrets are masked, before the text reaches the disk, the frame
	// history or the event bus, and so SSE, REST and Station.
	texts := make([]string, len(lines))
	for i, line := range lines {
		texts[i] = redact.text(line.text)
	}

	ns, anchor := writeCommittedLines(writer, stream, texts)

	frameCount := 0
	if len(frames) > 0 && anchor >= 0 {
		if err := writer.WriteFrameHistory(anchor, redact.frames(frames)); err != nil {
			slog.Warn("Failed to write frame history", "stream", stream, "err", err)
		} else {
			frameCount = len(frames)
		}
	}

	for i, line := range lines {
		fc := 0
		if ns[i] == anchor {
			fc = frameCount
		}
		publish(texts[i], ns[i], line.continued, fc)
	}
}

// writeCommittedLines returns each line's number, -1 when it wasn't written,
// and the first written one as the anchor for frame history.
func writeCommittedLines(writer *LogWriter, stream string, texts []string) ([]int64, int64) {
	ns := make([]int64, len(texts))
	anchor := int64(-1)
	for i, text := range texts {
		n, err := writer.WriteLineEvent(text, stream)
		if err != nil {
			slog.Warn("Failed to write log line to file", "stream", stream, "err", err)
			ns[i] = -1
			continue
		}
		ns[i] = n
		if anchor < 0 {
			anchor = n
		}
	}
	return ns, anchor
}

func (r *RoutingExecutor) streamToFile(reader io.Reader, writer *LogWriter, task *model.Task, run *model.Run, matcher *outputMatcher, stream string) {
	renderer := r.streamRenderer(writer, task, run, matcher, stream)
	buf := make([]byte, StreamReadBufferSize)
	for {
		n, err := reader.Read(buf)
		if n > 0 {
			renderer.Write(buf[:n])
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				r.captureStopped(writer, task, run, stream, err)
			}
			break
		}
	}

	renderer.Close()
}

// copyOutput renders a Process.Output into the run's log, from one goroutine so
// lines land in the order they came.
func (r *RoutingExecutor) copyOutput(output func(stdout, stderr io.Writer) error, writer *LogWriter, task *model.Task, run *model.Run, matcher *outputMatcher) {
	stdout := r.streamRenderer(writer, task, run, matcher, logutil.StreamStdout)
	stderr := r.streamRenderer(writer, task, run, matcher, logutil.StreamStderr)
	if err := output(stdout, stderr); err != nil {
		r.captureStopped(writer, task, run, "output", err)
	}
	stdout.Close()
	stderr.Close()
}

// captureStopped reports an output stream that ended with an error rather than
// EOF, also in the run's own log, so the operator sees the capture was cut
// short.
func (r *RoutingExecutor) captureStopped(writer *LogWriter, task *model.Task, run *model.Run, stream string, err error) {
	slog.Warn("Process output stream ended with a non-EOF error", "stream", stream, "task", task.Name, "err", err)
	r.systemLine(writer, task, run, fmt.Sprintf("Output capture stopped: %v", err))
}

// streamRenderer turns one stream's raw bytes into log lines and live events.
// The caller closes it at the end.
func (r *RoutingExecutor) streamRenderer(writer *LogWriter, task *model.Task, run *model.Run, matcher *outputMatcher, stream string) *TerminalRenderer {
	executionID := model.OrDefault(run.ExecutionID, "")
	nowMs := func() int64 { return r.clock().UnixMilli() }

	// Patterns match the redacted text the operator sees. That includes lines the
	// log dropped (lineNum < 0): an error past the cap must still fail the run.
	publishCommitted := func(text string, lineNum int64, continued bool, frameCount int) {
		// Say so inline, so the operator sees why an exit-0 run turned red.
		if re, ok := matcher.match(text); ok {
			writer.WriteLineEvent(fmt.Sprintf("Output matched failures pattern %q; run will be marked failed", re.String()), logutil.StreamSystem)
		}
		if lineNum < 0 {
			return
		}
		r.publishLine(task, run, stream, text, lineNum, continued, frameCount)
	}

	publishRegion := func(epoch int, rows []string) {
		r.eventBus.Publish(events.EventLogRegion, events.LogRegionEvent{
			TaskName:    task.Name,
			RunID:       run.ID,
			ExecutionID: executionID,
			Timestamp:   nowMs(),
			Stream:      stream,
			Epoch:       epoch,
			Rows:        rows,
		})
	}

	redact := newSecretRedactor(task.Secrets)

	return NewTerminalRenderer(
		func(lines []committedLine, frames [][]string) {
			commitGroup(writer, stream, lines, frames, redact, publishCommitted)
		},
		func(epoch int, rows []string) {
			publishRegion(epoch, redact.rows(rows))
		},
		nowMs,
	)
}

// systemLine writes a SYSTEM line into the run's log and publishes it to the
// live view.
func (r *RoutingExecutor) systemLine(writer *LogWriter, task *model.Task, run *model.Run, msg string) {
	lineNum, err := writer.WriteLineEvent(msg, logutil.StreamSystem)
	if err != nil || lineNum < 0 {
		return
	}
	r.publishLine(task, run, logutil.StreamSystem, msg, lineNum, false, 0)
}

func (r *RoutingExecutor) publishLine(task *model.Task, run *model.Run, stream, text string, lineNum int64, continued bool, frameCount int) {
	r.eventBus.Publish(events.EventLogLine, events.LogLineEvent{
		TaskName:    task.Name,
		RunID:       run.ID,
		ExecutionID: model.OrDefault(run.ExecutionID, ""),
		LineNum:     lineNum,
		Timestamp:   r.clock().UnixMilli(),
		Stream:      stream,
		Text:        text,
		Continued:   continued,
		FrameCount:  frameCount,
	})
}
