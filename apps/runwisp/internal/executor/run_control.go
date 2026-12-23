// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// RunWatcher observes one live run, such as for a service's health checks. It
// gets its own goroutine; ctx ends when the process has exited or the run was
// stopped. The executor waits for it to return before closing the run's log.
type RunWatcher func(ctx context.Context, task *model.Task, run *model.Run, ctl RunControl)

type RunControl interface {
	// Probe runs probe's command next to the run, bounded by its own timeout,
	// without a run row, log file or events.
	Probe(ctx context.Context, probe *model.Task) ProbeResult
	Annotate(msg string)
	// Kill stops the run and records reason as its end reason. The first reason
	// wins; a run that is already ending keeps its own.
	Kill(reason model.EndReason)
}

// ProbeResult is how a probe ended and the tail of its output, with secrets
// masked.
type ProbeResult struct {
	ExecuteResult
	Output string
	// MatchedPattern is the `failures` output pattern a line matched, if any.
	MatchedPattern string
}

// probeOutputTail caps the probe output kept for an error message, so a chatty
// probe can't bloat the run's log.
const probeOutputTail = 512

// runKiller stops a run for a policy (log_on_full = "kill", a health check) and
// remembers the first reason. It refuses once ctx is done or the process has
// exited (seal), so a policy can never relabel a run that ended another way.
type runKiller struct {
	ctx    context.Context
	cancel context.CancelFunc

	mu     sync.Mutex
	reason model.EndReason
	sealed bool
}

func newRunKiller(parent context.Context) *runKiller {
	ctx, cancel := context.WithCancel(parent)
	return &runKiller{ctx: ctx, cancel: cancel}
}

func (k *runKiller) kill(reason model.EndReason) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.sealed || k.reason != "" || k.ctx.Err() != nil {
		return
	}
	k.reason = reason
	k.cancel()
}

func (k *runKiller) seal() model.EndReason {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.sealed = true
	return k.reason
}

func (k *runKiller) reopen() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.sealed = false
}

type runControl struct {
	r      *RoutingExecutor
	task   *model.Task
	run    *model.Run
	writer *LogWriter
	killer *runKiller
	redact *secretRedactor
}

func (c *runControl) Probe(ctx context.Context, probe *model.Task) ProbeResult {
	return c.r.probe(ctx, probe, c.run)
}

func (c *runControl) Annotate(msg string) {
	c.r.systemLine(c.writer, c.task, c.run, c.redact.text(msg))
}

func (c *runControl) Kill(reason model.EndReason) { c.killer.kill(reason) }

// startWatcher starts the RunWatcher, if any. stop cancels it and waits for it;
// call it once the process has exited and before the log closes.
func (r *RoutingExecutor) startWatcher(task *model.Task, run *model.Run, writer *LogWriter, killer *runKiller) (stop func()) {
	if r.watcher == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(killer.ctx)
	ctl := &runControl{r: r, task: task, run: run, writer: writer, killer: killer, redact: newSecretRedactor(task.Secrets)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("Recovered from panic in run watcher", "task", task.Name, "run", run.ID, "err", rec)
			}
		}()
		r.watcher(ctx, task, run, ctl)
	}()
	return func() {
		cancel()
		<-done
	}
}

// probe runs a probe through its backend, keeping only a capped output tail. It
// needs its own run ID: a compose exec stop signals every process marked with
// the ID, so with the watched run's a probe's timeout would take the service
// down.
func (r *RoutingExecutor) probe(ctx context.Context, probe *model.Task, watched *model.Run) ProbeResult {
	run := *watched
	run.ID = watched.ID + "-probe"
	execDef := probe.ResolvedExecutionDef()
	if execDef == nil {
		return probeError(errors.New("missing execution definition"))
	}
	backend, ok := r.backends[execDef.ExecType()]
	if !ok {
		return probeError(fmt.Errorf("unsupported execution type: %s", execDef.ExecType()))
	}

	ctx, cancel := probe.WithTimeout(ctx)
	defer cancel()
	proc, err := backend.Start(ctx, probe, &run, execDef)
	if err != nil {
		return probeError(fmt.Errorf("failed to start %s execution: %w", execDef.ExecType(), err))
	}

	redactor := newSecretRedactor(probe.Secrets)
	matcher := &outputMatcher{res: probe.Failures.OutputRegexps()}
	tail := &tailBuffer{max: probeOutputTail}
	var wg sync.WaitGroup
	for _, stream := range []io.Reader{proc.Stdout, proc.Stderr} {
		if stream == nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			scanProbeLines(io.TeeReader(stream, tail), func(line string) {
				matcher.match(redactor.text(line))
			})
		}()
	}
	wg.Wait()
	exitCode, waitErr := proc.Wait()
	if proc.Cleanup != nil {
		proc.Cleanup()
	}

	res := ProbeResult{
		ExecuteResult:  *classifyExecuteResult(ctx, "", exitCode, waitErr),
		Output:         tail.redacted(redactor),
		MatchedPattern: matcher.pattern(),
	}
	res.OutputMatched = res.MatchedPattern != ""
	return res
}

// probeLineMax bounds one line. A longer one is matched in pieces, so a probe
// that never prints a newline can't grow memory.
const probeLineMax = 64 * 1024

func scanProbeLines(r io.Reader, fn func(string)) {
	lines := bufio.NewReaderSize(r, probeLineMax)
	for {
		line, _, err := lines.ReadLine()
		if err != nil {
			return
		}
		fn(string(line))
	}
}

func probeError(err error) ProbeResult {
	return ProbeResult{ExecuteResult: ExecuteResult{ExitCode: -1, Error: err}}
}

// tailBuffer keeps the last max bytes written to it. Safe for concurrent
// writers. The cut may split a character, so String drops any invalid remnant.
type tailBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.max; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.ToValidUTF8(string(t.buf), "")
}

// redacted is the tail with s's secrets masked, and without the end of one that
// the cut left at its start.
func (t *tailBuffer) redacted(s *secretRedactor) string {
	t.mu.Lock()
	tail := string(t.buf)
	t.mu.Unlock()
	if s != nil && len(tail) == t.max {
		rest := 0
		for _, v := range s.values {
			for i := 1; i < len(v) && len(v)-i > rest; i++ {
				if strings.HasPrefix(tail, v[i:]) {
					rest = len(v) - i
				}
			}
		}
		tail = tail[rest:]
	}
	return s.text(strings.ToValidUTF8(tail, ""))
}
