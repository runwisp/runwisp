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
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"log/slog"

	"github.com/charmbracelet/x/ansi"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/limits"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/procstat"
	"golang.org/x/sys/unix"
)

const (
	StreamReadBufferSize = 16 * 1024
	MaxLineBufferSize    = 64 * 1024 // 64KB max cells per row before an oversized-line split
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

type ExecuteResult struct {
	// ExitCode is -1 when the process never exited on its own; Signal is the signal
	// that killed it, 0 when none did.
	ExitCode int
	Signal   int
	Error    error
	TimedOut bool
	Stopped  bool
	// KillReason is why a policy stopped the run (log_on_full = "kill", a failing
	// health check) or why the backend ended it (Process.EndReason), else empty.
	KillReason    model.EndReason
	OutputMatched bool // an output line matched a `failures` output pattern
	// Resource totals; nil when unknown or the backend has no process to measure.
	PeakMemoryBytes *int64
	CPUTimeMs       *int64
	// Lines the process printed per stream; nil when it never started.
	StdoutLines *int64
	StderrLines *int64
	// LogPath is empty when the log could not be created. The run manager puts it
	// on the terminal event, where notify reads the output tail from.
	LogPath string
	// SkipReason is why the app skipped the run, if it said.
	SkipReason string
	// startedAt is after a container's build; zero when the process never started.
	startedAt time.Time
}

// EndReason maps the process outcome to a terminal reason. Whether ReasonFailed
// counts as a failure is decided later, per task (Task.IsFailureReason).
func (r *ExecuteResult) EndReason() model.EndReason {
	switch {
	case r.TimedOut:
		return model.ReasonTimeout
	case r.KillReason != "":
		return r.KillReason
	case r.Stopped:
		return model.ReasonStopped
	case r.ExitCode == 0 && !r.OutputMatched:
		return model.ReasonSuccess
	default:
		return model.ReasonFailed
	}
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
	backends["shell"] = &ShellBackend{Limits: lim}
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
	peak, sampled := stopSampling()
	var ru *syscall.Rusage
	if proc.Rusage != nil {
		ru = proc.Rusage()
	}
	result.setUsage(task, ru, peak, sampled)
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
// stop reports the peak.
func (r *RoutingExecutor) track(task *model.Task, run *model.Run, proc *Process, killer *runKiller) (stop func() (int64, bool)) {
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
		return func() (int64, bool) { return 0, false }
	}
	stop = r.sampler.Track(task.Name, run.ID, proc.Pid)
	if unwatched > 0 {
		r.sampler.LimitMemory(run.ID, unwatched, overMemory)
	}
	return stop
}

// explainExit writes system lines for an end its exit code alone doesn't
// explain.
func (r *RoutingExecutor) explainExit(writer *LogWriter, task *model.Task, run *model.Run, proc *Process, result *ExecuteResult, uptime time.Duration) {
	if result.KillReason == model.ReasonOutOfMemory {
		r.systemLine(writer, task, run, outOfMemoryMessage(task))
	}
	if msg := abnormalExitMessage(result.Error); msg != "" {
		r.systemLine(writer, task, run, msg)
	}
	if proc.ExitHint != nil && result.ExitCode != 0 && !result.TimedOut && !result.Stopped && result.KillReason == "" {
		if msg := proc.ExitHint(); msg != "" {
			r.systemLine(writer, task, run, msg)
		}
	}
	if msg := daemonizeHint(task, result, uptime); msg != "" {
		r.systemLine(writer, task, run, msg)
	}
}

func outOfMemoryMessage(task *model.Task) string {
	return fmt.Sprintf("Killed for using more than max_memory (%s).", config.FormatByteSize(task.MaxMemoryValue()))
}

// daemonizeHint explains a service that exited 0 before healthy_after, usually
// a command that forks into the background, which counts as a failed start.
func daemonizeHint(task *model.Task, result *ExecuteResult, uptime time.Duration) string {
	if !task.Kind.IsService() || result.ExitCode != 0 || result.Error != nil || result.TimedOut || result.Stopped || result.KillReason != "" {
		return ""
	}
	if uptime >= model.OrDefault(task.HealthyAfter, config.DefaultHealthyAfter) {
		return ""
	}
	return fmt.Sprintf("Exited 0 after %s, before healthy_after. A service must stay in the foreground: "+
		"if this command daemonizes (a --daemonize or -D flag, or a trailing &), run it in foreground mode.",
		uptime.Round(time.Millisecond))
}

// waitSignal is the signal that killed the process, 0 when none did.
func waitSignal(err error) int {
	exitErr, ok := errors.AsType[*exec.ExitError](err)
	if !ok {
		return 0
	}
	ws, ok := exitErr.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() {
		return 0
	}
	return int(ws.Signal())
}

// abnormalExitMessage describes a wait error the exit code alone doesn't
// explain, else "". It only sees deaths RunWisp did not cause.
func abnormalExitMessage(err error) string {
	if err == nil {
		return ""
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return "Could not wait for the run to finish: " + err.Error()
	}
	if code := exitErr.ExitCode(); code >= 0 {
		return shellSignalMessage(code)
	}
	ws, ok := exitErr.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() {
		return "Process terminated abnormally: " + err.Error()
	}
	return "Process " + signalCause(ws.Signal())
}

// shellSignalMessage explains exit codes 128+n. When the command `sh -c` runs
// dies from a signal, the shell exits 128+n itself, so an OOM kill shows as 137
// and not as SIGKILL.
func shellSignalMessage(code int) string {
	if code <= 128 {
		return ""
	}
	sig := syscall.Signal(code - 128)
	if unix.SignalName(sig) == "" {
		return ""
	}
	return fmt.Sprintf("Exit code %d: a process the run started %s", code, signalCause(sig))
}

func signalCause(sig syscall.Signal) string {
	if sig == syscall.SIGKILL {
		return "was killed by SIGKILL from outside RunWisp. The kernel's out-of-memory killer is the usual cause: check `journalctl -k | grep -i oom` or `dmesg`."
	}
	return fmt.Sprintf("died from signal %s (%s).", unix.SignalName(sig), sig)
}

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
		return nil, result
	}
	if proc.Notice != "" {
		r.systemLine(writer, task, run, proc.Notice)
	}
	return proc, nil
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

// sealEndReason returns the policy kill, else the backend's own reason when no
// timeout or stop explains the end.
func sealEndReason(ctx context.Context, killer *runKiller, proc *Process) model.EndReason {
	reason := killer.seal()
	if reason != "" || ctx.Err() != nil || proc.EndReason == nil {
		return reason
	}
	return proc.EndReason()
}

// classifyExecuteResult turns wait state and cancellation cause into the
// result. A wait error is expected after a timeout, stop or policy kill, so it
// is only kept without one.
func classifyExecuteResult(ctx context.Context, killReason model.EndReason, exitCode int, waitErr error) *ExecuteResult {
	timedOut := errors.Is(ctx.Err(), context.DeadlineExceeded)
	killed := !timedOut && killReason != ""
	stopped := !timedOut && !killed && errors.Is(ctx.Err(), context.Canceled)

	var resultErr error
	if waitErr != nil && !timedOut && !stopped && !killed {
		resultErr = waitErr
	}

	result := &ExecuteResult{
		ExitCode: exitCode,
		Signal:   waitSignal(waitErr),
		Error:    resultErr,
		TimedOut: timedOut,
		Stopped:  stopped,
	}
	if killed {
		result.KillReason = killReason
	}
	return result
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
