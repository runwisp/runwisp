// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package executor runs one attempt of a task: a shell command, container,
// compose service, HTTP call, app function or agent. It captures the output and
// reports how the run ended. What a crashed daemon left running is found and
// stopped or taken over, never forgotten.
package executor

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"log/slog"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/limits"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/procstat"
)

// Executor runs a task. The run manager installs its callbacks through the
// setters.
type Executor interface {
	Execute(ctx context.Context, task *model.Task, run *model.Run) *ExecuteResult
	SetRunWatcher(watcher RunWatcher)
	SetRunUpdateCallback(callback func(*model.Run))
	SetOnProcessStarted(callback func(runID string, proc *Process))
	SetAgentHooks(hooks AgentHooks)
	// ForgetTask drops what is kept for a task between runs (a container task's
	// image) once the task is gone for good. Best-effort, in the background.
	ForgetTask(task *model.Task)
}

// RoutingExecutor runs tasks on the Backend for their execution type and owns
// their logs and events.
type RoutingExecutor struct {
	logDir           string
	onUpdate         func(*model.Run)
	onProcessStarted func(runID string, proc *Process)
	agentHooks       AgentHooks
	askWait          time.Duration
	watcher          RunWatcher
	eventBus         *events.Bus
	backends         map[string]Backend
	availability     Availability
	minFreeDisk      atomic.Int64 // swapped by SetMinFreeDisk on a config reload
	clock            func() time.Time
	sampler          *procstat.Sampler
	limits           *limits.Manager
	daemonEnv        map[string]string
	// writers holds each executing run's *LogWriter by run ID.
	writers sync.Map
	// chats holds the *chatLog of each run whose agent is working, by run ID.
	chats      sync.Map
	agentSlots agentSlots
}

type Options struct {
	LogDir                 string
	EventBus               *events.Bus
	StationDispatchEnabled bool
	HasLocalTasks          bool
	// Fingerprint identifies this daemon on containers and images it owns.
	Fingerprint string
	Docker      Backend
	Compose     Backend
	// SDK serves sdk units; nil outside the daemon.
	SDK         Backend
	MinFreeDisk int64 // minimum free disk space in bytes; 0 = disabled
	// MaxAgents is [daemon] max_agents; 0 means the default.
	MaxAgents int
	// Clock stamps the captured output; nil means time.Now. The demo seeder injects
	// a backdated one.
	Clock func() time.Time
	// Sampler measures shell runs while they are alive. nil disables live usage and
	// sampled peaks, and max_memory without cgroups.
	Sampler *procstat.Sampler
	// Limits enforces max_memory and max_cpus; nil means limits.New.
	Limits *limits.Manager
	// DaemonEnv is ShellBackend.DaemonEnv, for agents too.
	DaemonEnv map[string]string
}

// New creates a routing executor. Availability authorizes only what Station may
// dispatch; local TOML tasks resolve their backends directly.
//
// It is a whitelist: without StationDispatchEnabled
// (RUNWISP_ALLOW=station-dispatch) only triggering an existing TOML task is
// allowed, the one type that runs no peer-supplied code and makes no
// peer-directed network call. Any new type must require the opt-in too.
func New(opts Options) *RoutingExecutor {
	lim := cmp.Or(opts.Limits, limits.New(opts.Fingerprint))
	backends := make(map[string]Backend)
	avail := Availability{}

	backends["http"] = &HTTPBackend{}
	backends["shell"] = &ShellBackend{Limits: lim, DaemonEnv: opts.DaemonEnv}
	backends["container"] = cmp.Or(opts.Docker, NewLazyContainerBackend(opts.Fingerprint))
	backends["compose"] = cmp.Or(opts.Compose, Backend(NewComposeBackend(opts.Fingerprint)))
	if opts.SDK != nil {
		backends["sdk"] = opts.SDK
	}

	avail.Config = ConfigStatus(opts.HasLocalTasks)

	if !opts.StationDispatchEnabled {
		const reason = "station dispatch disabled (set RUNWISP_ALLOW=station-dispatch to enable)"
		disabled := BackendStatus{Available: false, Reason: reason, Policy: true}
		avail.HTTP, avail.Shell, avail.Container, avail.Compose = disabled, disabled, disabled, disabled
	} else {
		// What policy allows; ProbedAvailability checks the engine itself.
		avail.HTTP = BackendStatus{Available: true}
		avail.Shell = BackendStatus{Available: true}
		avail.Container = BackendStatus{Available: true}
		avail.Compose = BackendStatus{Available: true}
	}

	clock := opts.Clock
	if clock == nil {
		clock = time.Now
	}
	eventBus := opts.EventBus
	if eventBus == nil {
		eventBus = events.NewEventBus() // the demo seeder runs with no subscribers
	}

	r := &RoutingExecutor{
		logDir:       opts.LogDir,
		eventBus:     eventBus,
		backends:     backends,
		availability: avail,
		clock:        clock,
		sampler:      opts.Sampler,
		limits:       lim,
		daemonEnv:    opts.DaemonEnv,
	}
	r.minFreeDisk.Store(opts.MinFreeDisk)
	r.askWait = agentAskWait
	r.agentHooks = AgentHooks{Session: func(string, string) {}, Waiting: func(string, string) {}, ShuttingDown: func() bool { return false }}
	r.agentSlots.limit = cmp.Or(opts.MaxAgents, config.DefaultMaxAgents)
	return r
}

// SetMaxAgents applies at once to waiting agents; working ones go on.
func (r *RoutingExecutor) SetMaxAgents(n int) { r.agentSlots.setLimit(n) }

// SetMinFreeDisk applies to runs started from now on.
func (r *RoutingExecutor) SetMinFreeDisk(n int64) {
	r.minFreeDisk.Store(n)
}

func (r *RoutingExecutor) Availability() Availability {
	return r.availability
}

// forgetter is a backend that keeps something for a task between its runs.
type forgetter interface {
	Forget(ctx context.Context, task *model.Task)
}

// forgetTimeout bounds one ForgetTask, connecting to the engine included.
const forgetTimeout = 30 * time.Second

func (r *RoutingExecutor) ForgetTask(task *model.Task) {
	def := task.ResolvedExecutionDef()
	if def == nil {
		return
	}
	f, ok := r.backends[def.ExecType()].(forgetter)
	if !ok {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), forgetTimeout)
		defer cancel()
		f.Forget(ctx, task)
	}()
}

type prober interface {
	Probe(ctx context.Context) error
}

// ProbedAvailability is Availability minus the container and compose types
// whose engine can't be reached. The probes run in parallel.
func (r *RoutingExecutor) ProbedAvailability(ctx context.Context) Availability {
	avail := r.availability
	var wg sync.WaitGroup
	for execType, status := range map[string]*BackendStatus{"container": &avail.Container, "compose": &avail.Compose} {
		p, ok := r.backends[execType].(prober)
		if !status.Available || !ok {
			continue
		}
		wg.Go(func() {
			if err := p.Probe(ctx); err != nil {
				*status = BackendStatus{Reason: err.Error()}
			}
		})
	}
	wg.Wait()
	return avail
}

func (r *RoutingExecutor) SetRunUpdateCallback(callback func(*model.Run)) {
	r.onUpdate = callback
}

// SetOnProcessStarted registers a hook for each started process. The manager
// needs its ForceKill for shutdown, and records its Pid so a daemon booting
// after a crash can kill the group left behind.
func (r *RoutingExecutor) SetOnProcessStarted(callback func(runID string, proc *Process)) {
	r.onProcessStarted = callback
}

// AgentHooks tell the manager what to record on an agent's run, which only the
// manager may write to.
type AgentHooks struct {
	// Session fires when the agent starts, with an empty session, and again once
	// the CLI has named its session.
	Session func(runID, session string)
	// Waiting fires when the agent stops to ask a person, and with "" when it goes
	// on.
	Waiting func(runID, asked string)
	// ShuttingDown tells a run the daemon ends from one a person stopped.
	ShuttingDown func() bool
}

func (r *RoutingExecutor) SetAgentHooks(hooks AgentHooks) {
	r.agentHooks = hooks
}

func (r *RoutingExecutor) SetRunWatcher(watcher RunWatcher) {
	r.watcher = watcher
}

func (r *RoutingExecutor) Execute(ctx context.Context, task *model.Task, run *model.Run) (result *ExecuteResult) {
	diskErr := r.checkDisk()

	killer := newRunKiller(ctx)
	defer killer.cancel()
	writer, logPath, err := r.prepareLogWriter(task, run, killer)
	if err != nil {
		if diskErr != nil {
			err = diskErr
		}
		slog.Error("Run failed before it started", "task", task.Name, "run", run.ID, "err", err)
		return &ExecuteResult{ExitCode: -1, Error: err}
	}
	r.writers.Store(run.ID, writer)
	defer func() {
		result.LogPath = logPath
		r.writers.Delete(run.ID)
		if err := writer.Close(); err != nil {
			slog.Warn("Failed to close run log writer", "task", task.Name, "run", run.ID, "err", err)
		}
	}()

	r.notifyRunUpdated(run, logPath)

	if diskErr != nil {
		r.systemLine(writer, task, run, diskErr.Error())
		return &ExecuteResult{ExitCode: -1, Error: diskErr}
	}

	if task.Agent == nil && run.IsReply() {
		// The agent was taken off the task before a restarted daemon got here.
		r.systemLine(writer, task, run, "This task no longer runs an agent, so the reply was not sent.")
		return &ExecuteResult{ExitCode: -1, KillReason: model.ReasonSkipped}
	}
	if task.Agent == nil {
		return r.runCommand(killer.ctx, killer, task, run, writer)
	}
	// Waiting for an agent slot between the two parts doesn't count towards the
	// timeout, so each part is bounded on its own (see Task.WithTimeout).
	timeout := task.TimeoutValue()
	defer func() {
		stdout, stderr := writer.OutputLines()
		result.StdoutLines, result.StderrLines = new(stdout), new(stderr)
	}()
	if !task.HasCommand() || run.IsReply() {
		return r.runAgent(killer, task, run, writer, nil, timeout)
	}
	cmd := &commandOutcome{started: r.clock()}
	commandTimeout := timeout
	if _, ok := task.ResolvedExecutionDef().(*model.ContainerExecution); ok {
		commandTimeout = 0 // its backend times it from when it runs, after the build
	}
	ctx, cancel := withTimeout(killer.ctx, commandTimeout)
	defer cancel()
	cmd.result = r.runCommand(ctx, killer, task, run, writer)
	cmd.ended = r.clock()
	if !cmd.result.startedAt.IsZero() {
		cmd.started = cmd.result.startedAt
	}
	if !agentFollows(task, run, cmd.result) {
		return cmd.result
	}
	if timeout > 0 {
		timeout = max(timeout-cmd.ended.Sub(cmd.started), time.Nanosecond)
	}
	killer.reopen()
	if r.onProcessStarted != nil {
		// The command is gone and its process ID may be reused, so drop its ForceKill.
		r.onProcessStarted(run.ID, &Process{ForceKill: func() {}})
	}
	return r.runAgent(killer, task, run, writer, cmd, timeout)
}

// runCommand runs the task's command to its end. ctx is killer's or derived
// from it.
func (r *RoutingExecutor) runCommand(ctx context.Context, killer *runKiller, task *model.Task, run *model.Run, writer *LogWriter) *ExecuteResult {
	backend, execDef, errResult := r.resolveBackend(task, run, writer)
	if errResult != nil {
		return errResult
	}

	proc, errResult := r.startBackend(ctx, backend, task, run, execDef, writer)
	if errResult != nil {
		return errResult
	}
	startedAt := r.clock()
	if r.onProcessStarted != nil {
		r.onProcessStarted(run.ID, proc)
	}
	stopWatcher := r.startWatcher(task, run, writer, killer)
	stopSampling := r.track(task, run, proc, killer)

	matcher := &outputMatcher{res: task.Failures.OutputRegexps()}
	r.streamProcessOutput(proc, writer, task, run, matcher)

	exitCode, waitErr := proc.Wait()
	if proc.Cleanup != nil {
		proc.Cleanup()
	}
	// Seal before stopping the watcher: the process has exited on its own terms,
	// and no late kill may relabel how it ended.
	killReason := sealEndReason(ctx, killer, proc)
	stopWatcher()

	result := classifyExecuteResult(ctx, killReason, exitCode, waitErr)
	result.startedAt = startedAt
	if result.KillReason == model.ReasonSkipped && proc.SkipReason != nil {
		result.SkipReason = proc.SkipReason()
	}
	r.explainExit(writer, task, run, proc, result, r.clock().Sub(startedAt))
	result.OutputMatched = matcher.pattern() != ""
	stdout, stderr := writer.OutputLines()
	result.StdoutLines, result.StderrLines = new(stdout), new(stderr)
	var ru *syscall.Rusage
	if proc.Rusage != nil {
		ru = proc.Rusage()
	}
	result.setUsage(task, ru, stopSampling)
	return result
}

// RunOutputLines is how many lines each executing run has printed so far, keyed
// by run ID.
func (r *RoutingExecutor) RunOutputLines() map[string]int64 {
	out := make(map[string]int64)
	r.writers.Range(func(id, w any) bool {
		stdout, stderr := w.(*LogWriter).OutputLines()
		out[id.(string)] = stdout + stderr
		return true
	})
	return out
}

// track samples the run's process group, if it has one, and kills it over max_memory.
// stop reports what it used.
func (r *RoutingExecutor) track(task *model.Task, run *model.Run, proc *Process, killer *runKiller) (stop func(cpu time.Duration) procstat.RunTotals) {
	overMemory := func(pids []int) {
		// Without graceful_stop: the run would go on growing.
		killer.kill(model.ReasonOutOfMemory)
		proc.ForceKill()
		// ForceKill misses a child with a process group of its own.
		for _, pid := range pids {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
	unwatched := proc.Limits.WatchMemory(overMemory)
	if r.sampler == nil || proc.Pid <= 0 {
		return func(time.Duration) procstat.RunTotals { return procstat.RunTotals{} }
	}
	stop = r.sampler.Track(task.Name, run.ID, proc.Pid)
	if unwatched > 0 {
		r.sampler.LimitMemory(run.ID, unwatched, overMemory)
	}
	return stop
}

// notifyRunUpdated reports a run's state change to onUpdate and the event bus.
// logPath goes on the event because the run row never holds it.
func (r *RoutingExecutor) notifyRunUpdated(run *model.Run, logPath string) {
	if r.onUpdate != nil {
		r.onUpdate(run)
	}
	// A copy: this goroutine keeps mutating the run while subscribers marshal the
	// event on theirs.
	r.eventBus.Publish(events.EventRunUpdated, events.RunEvent{
		Run:     run.Copy(),
		LogPath: logPath,
	})
}

// resolveBackend picks the backend for the task's definition. A failure is also
// written to the run's log.
func (r *RoutingExecutor) resolveBackend(task *model.Task, run *model.Run, writer *LogWriter) (Backend, model.ExecutionDef, *ExecuteResult) {
	execDef := task.ResolvedExecutionDef()
	if execDef == nil {
		return nil, nil, &ExecuteResult{ExitCode: -1, Error: errors.New("missing execution definition")}
	}
	backend, ok := r.backends[execDef.ExecType()]
	if !ok {
		errMsg := fmt.Sprintf("unsupported execution type: %s", execDef.ExecType())
		r.systemLine(writer, task, run, errMsg)
		return nil, nil, &ExecuteResult{ExitCode: -1, Error: errors.New(errMsg)}
	}
	return backend, execDef, nil
}

func (r *RoutingExecutor) startBackend(ctx context.Context, backend Backend, task *model.Task, run *model.Run, execDef model.ExecutionDef, writer *LogWriter) (*Process, *ExecuteResult) {
	runLog := func(msg string) { r.systemLine(writer, task, run, msg) }
	proc, err := backend.Start(withRunLog(ctx, runLog), task, run, execDef)
	if err != nil {
		// A run stopped before its process spawned is stopped, not failed: failed can
		// be retried, and a stop must never race its own re-run.
		if ctx.Err() != nil {
			r.systemLine(writer, task, run, fmt.Sprintf("%s execution did not start: %v", execDef.ExecType(), err))
			return nil, classifyExecuteResult(ctx, "", -1, err)
		}
		errMsg := fmt.Sprintf("failed to start %s execution: %v", execDef.ExecType(), err)
		r.systemLine(writer, task, run, errMsg)
		result := &ExecuteResult{ExitCode: -1, Error: errors.New(errMsg)}
		if _, down := errors.AsType[*containerDownError](err); down {
			result.KillReason = model.ReasonContainerDown
		}
		// A service stays failed, so that restart = "on_failure" keeps trying.
		if errors.Is(err, ErrNoApp) && !task.Kind.IsService() {
			result.KillReason, result.SkipReason = model.ReasonSkipped, ErrNoApp.Error()
		}
		return nil, result
	}
	if proc.Notice != "" {
		r.systemLine(writer, task, run, proc.Notice)
	}
	return proc, nil
}

func (r *RoutingExecutor) checkDisk() error {
	if err := os.MkdirAll(r.logDir, 0755); err != nil {
		return fmt.Errorf("failed to create log directory: %w", err)
	}
	if minFree := r.minFreeDisk.Load(); minFree > 0 {
		if free := freeDiskSpace(r.logDir); free >= 0 && free < minFree {
			return fmt.Errorf(
				"insufficient disk space: %s free, minimum %s required",
				config.FormatByteSize(free), config.FormatByteSize(minFree))
		}
	}
	return nil
}
