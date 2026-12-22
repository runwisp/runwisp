// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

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
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/procstat"
	"golang.org/x/sys/unix"
)

const (
	StreamReadBufferSize = 16 * 1024
	MaxLineBufferSize    = 64 * 1024 // 64KB max cells per row before an oversized-line split
)

// Executor runs a task. The run manager also installs its callbacks through
// the setters: SetRunWatcher when it is built, the others when its
// persistence hook is bound.
type Executor interface {
	Execute(ctx context.Context, task *model.Task, run *model.Run) *ExecuteResult
	SetRunWatcher(watcher RunWatcher)
	SetRunUpdateCallback(callback func(*model.Run))
	SetOnProcessStarted(callback func(runID string, proc *Process))
	SetAgentHooks(hooks AgentHooks)
	// ForgetTask drops what the executor keeps for a task between its runs (a
	// container task's cached image) once the task is gone for good. It is
	// best-effort and returns at once; the work happens in the background.
	ForgetTask(task *model.Task)
}

type ExecuteResult struct {
	// ExitCode is -1 when the process never exited on its own; Signal is the
	// number of the signal that killed it, 0 when none did.
	ExitCode int
	Signal   int
	Error    error
	TimedOut bool
	Stopped  bool
	// KillReason is why a policy stopped the run (log_on_full = "kill" →
	// log_overflow, a failing health check → unhealthy), or the reason the
	// backend ended it for (Process.EndReason); empty when neither did.
	KillReason    model.EndReason
	OutputMatched bool // an output line matched a `failures` output pattern
	// PeakMemoryBytes and CPUTimeMs are the run's resource totals; nil when
	// the backend has no measurable process or the value is unknown.
	PeakMemoryBytes *int64
	CPUTimeMs       *int64
	// StdoutLines and StderrLines are the lines the run printed per stream;
	// nil when its process never started.
	StdoutLines *int64
	StderrLines *int64
	// LogPath is the run's log file; empty when it could not be created. The
	// run manager puts it on the terminal event, where notify reads the
	// output tail from.
	LogPath string
	// SkipReason is why the app skipped the run (Process.SkipReason); empty
	// unless the run ended skipped and the app said why.
	SkipReason string
	// startedAt is when the process started, after a container's build; zero
	// when it never did.
	startedAt time.Time
}

// EndReason maps the raw process outcome to a terminal reason. Exit 0 is the sole
// success code, unless the output matched a `failures` output pattern; anything
// else that exited is ReasonFailed. Whether a ReasonFailed run counts as a
// *failure* is a separate, per-task decision (Task.IsFailureReason, driven by
// the `failures` config) applied later — not here.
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

// RoutingExecutor dispatches task execution to the appropriate Backend
// based on the task's execution type, while managing log files and events.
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
	// writers holds each executing run's log writer by run ID, so
	// RunOutputLines can read how much a live run has printed.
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
	// Fingerprint identifies this daemon instance; it scopes managed-container
	// reclaim in the compose backend.
	Fingerprint string
	// Docker and Compose override the real backends (tests); nil uses them.
	Docker  Backend
	Compose Backend
	// SDK serves sdk units (apps on the local socket); nil outside the daemon.
	SDK         Backend
	MinFreeDisk int64 // minimum free disk space in bytes; 0 = disabled
	// MaxAgents is [daemon] max_agents; 0 means the default.
	MaxAgents int
	// Clock is the wall-clock source for captured-output timestamps (system
	// lines and the per-line timestamp index). nil defaults to time.Now;
	// the demo seeder injects a backdated clock so historical runs carry
	// their original date.
	Clock func() time.Time
	// Sampler measures the CPU and memory of shell runs while they are alive.
	// nil disables live usage and sampled peaks (rusage CPU time still lands).
	Sampler *procstat.Sampler
}

// New creates a routing executor with available backends.
//
// Availability is the authorization surface for the Station control plane: the
// dispatch path rejects any type whose BackendStatus is unavailable. It does
// not gate local runwisp.toml tasks, which resolve backends directly and always
// have full access.
//
// StationDispatchEnabled is the operator opt-in (RUNWISP_ALLOW=station-dispatch).
// The policy is a whitelist: only config-backed
// dispatch (triggering an existing TOML task) is permitted without it, since
// that's the sole type that doesn't run peer-supplied code or make a
// peer-directed network call. HTTP, shell, container, compose — and any future
// dispatchable type — require the opt-in.
func New(opts Options) *RoutingExecutor {
	backends := make(map[string]Backend)
	avail := Availability{}

	// Backends are registered unconditionally so local TOML tasks can use them;
	// Availability separately governs what the Station peer may dispatch.
	backends["http"] = &HTTPBackend{}
	backends["shell"] = &ShellBackend{}
	backends["container"] = cmp.Or(opts.Docker, Backend(NewLazyContainerBackend(opts.Fingerprint)))
	backends["compose"] = cmp.Or(opts.Compose, Backend(NewComposeBackend(opts.Fingerprint)))
	if opts.SDK != nil {
		backends["sdk"] = opts.SDK
	}

	// Always dispatchable: config-backed dispatch when local tasks exist.
	avail.Config = ConfigStatus(opts.HasLocalTasks)

	// HTTP and the code-executing types require the dispatch opt-in.
	if !opts.StationDispatchEnabled {
		const reason = "station dispatch disabled (set RUNWISP_ALLOW=station-dispatch to enable)"
		disabled := BackendStatus{Available: false, Reason: reason, Policy: true}
		avail.HTTP, avail.Shell, avail.Container, avail.Compose = disabled, disabled, disabled, disabled
	} else {
		// Container and compose are allowed by policy here; whether Docker is
		// actually there is checked by ProbedAvailability, not at boot.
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
	}
	r.minFreeDisk.Store(opts.MinFreeDisk)
	r.askWait = agentAskWait
	r.agentHooks = AgentHooks{Session: func(string, string) {}, Waiting: func(string, string) {}}
	r.agentSlots.limit = cmp.Or(opts.MaxAgents, config.DefaultMaxAgents)
	return r
}

// SetMaxAgents changes [daemon] max_agents. Agents already working go on; a
// higher limit lets waiting ones start at once.
func (r *RoutingExecutor) SetMaxAgents(n int) { r.agentSlots.setLimit(n) }

// SetMinFreeDisk changes [storage] min_free_space for runs started from now on;
// a run already writing keeps the threshold it started with.
func (r *RoutingExecutor) SetMinFreeDisk(n int64) {
	r.minFreeDisk.Store(n)
}

func (r *RoutingExecutor) Availability() Availability {
	return r.availability
}

// forgetter is a backend that keeps something for a task between its runs,
// which Forget removes.
type forgetter interface {
	Forget(ctx context.Context, task *model.Task)
}

// forgetTimeout bounds one ForgetTask: connecting to the engine, then the
// removal itself.
const forgetTimeout = 30 * time.Second

// ForgetTask hands a removed task to its backend, if the backend keeps
// anything for it.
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

// prober is a backend that can check its engine is reachable before a run.
type prober interface {
	Probe(ctx context.Context) error
}

// ProbedAvailability is Availability with the container and compose engines
// checked: a type the policy allows is reported unavailable, with the reason,
// when its engine can't be reached. The probes run in parallel under ctx.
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

// SetRunUpdateCallback registers a hook to persist run updates.
func (r *RoutingExecutor) SetRunUpdateCallback(callback func(*model.Run)) {
	r.onUpdate = callback
}

// SetOnProcessStarted registers a hook fired immediately after a backend
// successfully starts a process. The hook receives the run ID and the
// started process: its ForceKill closure (when present) lets the manager wire
// a daemon-shutdown SIGKILL path, and its Pid is recorded on the run so a
// daemon booting after a crash can kill the group left behind.
func (r *RoutingExecutor) SetOnProcessStarted(callback func(runID string, proc *Process)) {
	r.onProcessStarted = callback
}

// AgentHooks tell the manager what to record on a run whose agent works, which
// only it may write to.
type AgentHooks struct {
	// Session fires when the agent starts, with an empty session, and again once
	// the CLI has said what its session is called.
	Session func(runID, session string)
	// Waiting fires when the agent stops to ask a person about asked, and with ""
	// when it goes on.
	Waiting func(runID, asked string)
}

func (r *RoutingExecutor) SetAgentHooks(hooks AgentHooks) {
	r.agentHooks = hooks
}

// SetRunWatcher registers the RunWatcher started alongside every run's
// process.
func (r *RoutingExecutor) SetRunWatcher(watcher RunWatcher) {
	r.watcher = watcher
}

// Execute runs the task: its command, its agent, or the one and then the other.
func (r *RoutingExecutor) Execute(ctx context.Context, task *model.Task, run *model.Run) (result *ExecuteResult) {
	diskErr := r.checkDisk()

	killer := newRunKiller(ctx)
	defer killer.cancel()
	writer, logPath, err := r.prepareLogWriter(task, run, killer)
	if err != nil {
		// No log to put the reason in; the daemon log is all there is.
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
		// The agent was taken off the task before a restarted daemon got to it.
		r.systemLine(writer, task, run, "This task no longer runs an agent, so the reply was not sent.")
		return &ExecuteResult{ExitCode: -1, KillReason: model.ReasonSkipped}
	}
	if task.Agent == nil {
		return r.runCommand(killer.ctx, killer, task, run, writer)
	}
	// The wait for an agent slot between the two parts doesn't count towards the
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
		// The command's process is gone, and its ID may soon be someone else's.
		r.onProcessStarted(run.ID, &Process{ForceKill: func() {}})
	}
	return r.runAgent(killer, task, run, writer, cmd, timeout)
}

// runCommand runs the task's command to its end, streaming its output. ctx is
// killer's, or one derived from it with a timeout of its own.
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
	stopSampling := r.track(task, run, proc)

	matcher := &outputMatcher{res: task.Failures.OutputRegexps()}
	r.streamProcessOutput(proc, writer, task, run, matcher)

	exitCode, waitErr := proc.Wait()
	if proc.Cleanup != nil {
		proc.Cleanup()
	}
	// Seal before stopping the watcher: from here the process has exited on
	// its own terms, and no late kill may relabel how it ended.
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
	result.PeakMemoryBytes, result.CPUTimeMs = runUsage(ru, peak, sampled)
	return result
}

// RunOutputLines is how many lines each executing run has printed so far,
// stdout and stderr together, keyed by run ID.
func (r *RoutingExecutor) RunOutputLines() map[string]int64 {
	out := make(map[string]int64)
	r.writers.Range(func(id, w any) bool {
		stdout, stderr := w.(*LogWriter).OutputLines()
		out[id.(string)] = stdout + stderr
		return true
	})
	return out
}

// track starts sampling the run's process group when the backend exposes one.
// The returned stop reports the sampled peak and is a no-op otherwise.
func (r *RoutingExecutor) track(task *model.Task, run *model.Run, proc *Process) (stop func() (int64, bool)) {
	if r.sampler == nil || proc.Pid <= 0 {
		return func() (int64, bool) { return 0, false }
	}
	return r.sampler.Track(task.Name, run.ID, proc.Pid)
}

// explainExit writes the system lines that say why a run ended the way it
// did, where its exit code alone doesn't.
func (r *RoutingExecutor) explainExit(writer *LogWriter, task *model.Task, run *model.Run, proc *Process, result *ExecuteResult, uptime time.Duration) {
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

// daemonizeHint explains a service that exited 0 before healthy_after. The
// usual cause is a command that forks into the background and exits, which
// RunWisp counts as a failed start.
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

// waitSignal is the number of the signal that killed the process a wait error
// reports, 0 when it exited on its own or there was no such error.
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

// abnormalExitMessage describes a wait error that the exit code alone does not
// explain: death by signal (exit -1), a shell reporting a child's death by
// signal as 128+n, or a backend failing to wait at all (a lost Docker
// connection). Any other non-zero exit is already shown as the exit code, so
// it returns "". It only sees deaths RunWisp did not cause: a timeout, stop or
// policy kill never surfaces its wait error.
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

// shellSignalMessage explains an exit code above 128 that names a signal. A
// run is usually `sh -c`, and when the command it runs dies from a signal the
// shell exits 128+n instead of dying itself: an OOM-killed `python3 job.py`
// shows up as exit 137, not as a SIGKILL. Exit codes that name no signal
// (255, or anything up to 128) return "".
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

// signalCause is the rest of a sentence saying how a process died from sig.
func signalCause(sig syscall.Signal) string {
	if sig == syscall.SIGKILL {
		return "was killed by SIGKILL from outside RunWisp. The kernel's out-of-memory killer is the usual cause: check `journalctl -k | grep -i oom` or `dmesg`."
	}
	return fmt.Sprintf("died from signal %s (%s).", unix.SignalName(sig), sig)
}

// outputMatcher checks output lines against a task's `failures` output
// patterns. One is shared by a run's (or probe's) stdout and stderr goroutines.
type outputMatcher struct {
	res     []*regexp.Regexp
	matched atomic.Pointer[regexp.Regexp] // first pattern that matched
}

// match reports the pattern text matched, but only for the first match: one
// is enough to decide the outcome, so later lines are not checked. Patterns see
// the text without terminal escape codes (what the operator reads); the log
// keeps the original.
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

// pattern is the source of the pattern that matched, or "" when none did.
func (m *outputMatcher) pattern() string {
	if re := m.matched.Load(); re != nil {
		return re.String()
	}
	return ""
}

// notifyRunUpdated reports a run state change to the onUpdate callback (when
// wired) and the event bus. logPath is the freshly resolved on-disk log file; the executor carries it on the event envelope (not the
// Run row, which is never persisted with a log path) so station and notify
// subscribers can locate the captured output.
func (r *RoutingExecutor) notifyRunUpdated(run *model.Run, logPath string) {
	if r.onUpdate != nil {
		r.onUpdate(run)
	}
	// Copy before publishing: the execute goroutine keeps mutating this
	// *Run (recordRunOutcome → run.End()) while SSE/station subscribers
	// marshal the event on their own goroutines. Sharing the pointer is a
	// data race, matching every other publish site.
	r.eventBus.Publish(events.EventRunUpdated, events.RunEvent{
		Run:     run.Copy(),
		LogPath: logPath,
	})
}

// resolveBackend picks the execution backend matching the task's resolved
// definition and returns an *ExecuteResult only when resolution fails. The
// error path writes a synthetic system log line so operators see the failure
// inline with the rest of the run.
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
		// A run stopped or timed out before its process spawned is stopped or
		// timed out, not failed: failed is retry-eligible, and a stop must
		// never race its own re-run.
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

// withRunLog carries the run's system-line writer to the backend's Start, so
// a backend can report progress (an image build) before its process exists.
// It rides on ctx rather than the Backend signature because only the container
// backend uses it, and only before Start returns.
func withRunLog(ctx context.Context, log func(string)) context.Context {
	return context.WithValue(ctx, runLogKey{}, log)
}

// runLogFrom returns the run log withRunLog attached to ctx, or a no-op when
// there is none (a health check probe, a test).
func runLogFrom(ctx context.Context) func(string) {
	if log, ok := ctx.Value(runLogKey{}).(func(string)); ok {
		return log
	}
	return func(string) {}
}

// streamProcessOutput tees both standard streams into the run's log writer
// and blocks until each goroutine finishes. Panics inside the streamer are
// logged so one misbehaving backend cannot abort Execute mid-flight.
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

// sealEndReason seals the run's killer and returns the policy kill it
// recorded, else the backend's own reason (Process.EndReason) when no
// timeout or stop explains how the run ended.
func sealEndReason(ctx context.Context, killer *runKiller, proc *Process) model.EndReason {
	reason := killer.seal()
	if reason != "" || ctx.Err() != nil || proc.EndReason == nil {
		return reason
	}
	return proc.EndReason()
}

// classifyExecuteResult translates wait state + cancellation cause into the
// terminal ExecuteResult. killReason is the policy kill recorded by the run's
// runKiller, if any. Wait errors are only surfaced when no context-driven
// cancellation explains them, since the OS error is expected after a
// timeout / stop / policy kill.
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

// commitGroup persists one finalized commit group (one line for a forward
// commit, K lines for a multi-line redraw) and publishes a LogLineEvent per
// line. Frame history is keyed to the group's first committed line — the
// clickable anchor — and only that line's published event carries FrameCount.
// publish also sees a line the log dropped (lineNum < 0): the caller still has
// to inspect it, but there is no log line to announce.
func commitGroup(
	writer *LogWriter,
	stream string,
	lines []committedLine,
	frames [][]string,
	redact *secretRedactor,
	publish func(text string, lineNum int64, continued bool, frameCount int),
) {
	// Scrub secret values once, before the text reaches either sink (disk file
	// and the frame sidecar below, the event bus in publish). Redacting here
	// covers SSE, the REST log endpoints, and the station push in one place.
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

// writeCommittedLines writes each text to the log file, returning per-line
// file offsets (-1 for a line that failed to write) and the anchor offset:
// the first successfully written line's offset, used to key frame history.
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

// copyOutput renders a Process.Output into the run's log: one renderer per
// stream, fed from a single goroutine so lines land in the order they came.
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
// EOF. A genuine I/O error (disk full, fd closed out from under us, permission
// revoked mid-run, ...) is not the same as the process's output ending
// normally: it goes to the daemon log and inline into the run's own log, so the
// operator can tell the capture was cut short.
func (r *RoutingExecutor) captureStopped(writer *LogWriter, task *model.Task, run *model.Run, stream string, err error) {
	slog.Warn("Process output stream ended with a non-EOF error", "stream", stream, "task", task.Name, "err", err)
	r.systemLine(writer, task, run, fmt.Sprintf("Output capture stopped: %v", err))
}

// streamRenderer returns the renderer that turns one stream's raw bytes into
// the run's log lines and live events. The caller closes it at end of stream.
func (r *RoutingExecutor) streamRenderer(writer *LogWriter, task *model.Task, run *model.Run, matcher *outputMatcher, stream string) *TerminalRenderer {
	executionID := model.OrDefault(run.ExecutionID, "")
	nowMs := func() int64 { return r.clock().UnixMilli() }

	// publishCommitted sees each line's redacted text, so output patterns match
	// exactly what the operator sees in the log. That includes a line the log
	// dropped (lineNum < 0, log_max_size or disk pressure): an error past the cap
	// must still fail the run, it just has no log line to announce.
	publishCommitted := func(text string, lineNum int64, continued bool, frameCount int) {
		// Note the match inline, so the operator sees why an exit-0 run turned red.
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

// systemLine writes a daemon-authored SYSTEM line into the run's log and
// publishes it like captured output, so the live view shows it too, not only
// the stored log.
func (r *RoutingExecutor) systemLine(writer *LogWriter, task *model.Task, run *model.Run, msg string) {
	lineNum, err := writer.WriteLineEvent(msg, logutil.StreamSystem)
	if err != nil || lineNum < 0 {
		return
	}
	r.publishLine(task, run, logutil.StreamSystem, msg, lineNum, false, 0)
}

// publishLine announces one line already written to the run's log on the
// event bus (SSE, station push).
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
