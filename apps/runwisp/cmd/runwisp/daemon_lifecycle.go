// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	goruntime "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"log/slog"

	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/autostart"
	"github.com/runwisp/runwisp/apps/runwisp/internal/clilog"
	"github.com/runwisp/runwisp/apps/runwisp/internal/crashguard"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runlog"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/runwisp/runwisp/apps/runwisp/internal/station"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/update"
	"github.com/runwisp/runwisp/apps/runwisp/internal/version"
)

// startStationClient creates and runs the station client in a background goroutine.
// Only called in station mode — the scheduler is nil, so no local scheduler teardown.
func startStationClient(
	ctx context.Context,
	cfg *daemonConfig,
	svc *daemonServices,
	srv *server.Server,
	fatalCh chan<- error,
) (context.CancelFunc, *sync.WaitGroup) {
	stationCtx, cancelStation := context.WithCancel(ctx)
	var stationWG sync.WaitGroup

	if !cfg.StationConfig.Enabled {
		return cancelStation, &stationWG
	}

	stationClient, clientErr := station.NewClient(cfg.StationConfig, station.Dependencies{
		TaskManager:       svc.TaskManager,
		RunRepo:           svc.DB,
		PendingUploadRepo: svc.DB,
		Outbox:            svc.DB,
		EventBus:          svc.EventBus,
		LocalTasks:        svc.Tasks,
		LogDir:            flags.LogDir(),
		Availability:      svc.Executor.Availability(),
		ProbeAvailability: svc.Executor.ProbedAvailability,
		Now:               time.Now,
		OnConnected: func() {
			slog.Info("Station connected")
		},
		OnWelcome: func(runnerID string) {
			srv.UpdateDaemonInfo(func(info *model.DaemonInfo) { info.StationURL = cfg.StationConfig.RunnerURL(runnerID) })
		},
		RequestRestart: func() error { return requestSelfRestart(cfg.Config.Daemon.AllowStationDispatch, fatalCh) },
		CanRestart:     func() error { return selfRestartBlocker(cfg.Config.Daemon.AllowStationDispatch) },
		Upgrade: func(ctx context.Context, tag string) (func(), error) {
			return stationUpgrade(ctx, tag, fatalCh)
		},
		CanUpgrade:   func() error { return stationUpgradeBlocker(cfg.Config.Daemon.AllowStationUpgrade) },
		UsageChunks:  svc.UsageChunks,
		SystemStats:  srv.SystemStats,
		InstanceName: srv.InstanceName,
		Timezone:     srv.Timezone,
	})
	if clientErr != nil {
		slog.Error("Failed to create station client", "err", clientErr)
		return cancelStation, &stationWG
	}

	// Outlives stationCtx: runs that end during the shutdown drain still get
	// their updates stored (gracefulShutdown stops it after the drain).
	svc.StopStationBridge = stationClient.StartBridge(stationCtx)
	stationWG.Add(1)
	go func() {
		defer crashguard.Guard()
		defer stationWG.Done()
		// Recovery only reads and writes the local database; the archives it
		// leaves pending upload after the first welcome.
		stationClient.Recover(stationCtx, svc.UnfinishedRuns)
		if runErr := stationClient.Run(stationCtx); runErr != nil {
			slog.Error("Station integration stopped", "err", runErr)
		}
	}()

	return cancelStation, &stationWG
}

// errRestartRequested is the exit cause for a Station agent:restart. It exits
// non-zero on purpose: systemd (Restart=on-failure) and launchd (KeepAlive
// SuccessfulExit=false) only bring back a daemon that did not exit cleanly.
var errRestartRequested = errors.New("restart requested by station; exiting so the service manager starts RunWisp again")

// requestSelfRestart honours a Station agent:restart via exitNonZero: the same
// graceful shutdown a `runwisp stop` runs, but ending in a non-zero exit so the
// service manager brings the daemon back. It is refused when the daemon is not
// service-managed, since exiting would then stop the agent for good rather than
// restart it, and when the operator hasn't opted into station dispatch —
// restarting the daemon process is at least as sensitive as the ad-hoc task
// execution that flag already gates.
func requestSelfRestart(allowStationDispatch bool, fatalCh chan<- error) error {
	if err := selfRestartBlocker(allowStationDispatch); err != nil {
		return err
	}
	slog.Info("restarting agent on station request; service manager will bring it back")
	if err := exitNonZero(fatalCh, errRestartRequested); err != nil {
		return fmt.Errorf("signal self for restart: %w", err)
	}
	return nil
}

// selfRestartBlocker says why requestSelfRestart would refuse, or nil when it
// would restart. The station client advertises it at connect, so the
// dashboard can explain a restart it can't do instead of sending one.
func selfRestartBlocker(allowStationDispatch bool) error {
	if !allowStationDispatch {
		return station.DisabledError{Reason: "station dispatch disabled (set RUNWISP_ALLOW=station-dispatch to enable)"}
	}
	if !autostart.RunningUnderServiceManager() {
		return errors.New("daemon is not managed by a service manager; restart it manually")
	}
	return nil
}

// errUpgradeRestart is the exit cause after a station agent:upgrade replaced
// the binary; non-zero so the service manager starts the new one.
var errUpgradeRestart = errors.New("upgraded by the station; exiting so the service manager starts the new release")

// stationUpgradeBlocker says why a station agent:upgrade would be refused, or
// nil when it would upgrade: the operator must opt in, the binary must be a
// release RunWisp replaces itself (not a package manager's), and a service
// manager must be there to start the new one.
func stationUpgradeBlocker(allowStationUpgrade bool) error {
	if !allowStationUpgrade {
		return station.DisabledError{Reason: "station upgrades disabled (set RUNWISP_ALLOW=station-upgrade to enable)"}
	}
	if !isReleaseBuild(version.Version) {
		return errors.New("this runwisp was built from source")
	}
	exe, err := update.Executable()
	if err != nil {
		return err
	}
	argv, refusal := update.Method(update.InstallSource(), exe, os.Geteuid() == 0)
	switch {
	case refusal != "":
		first, _, _ := strings.Cut(refusal, "\n")
		return errors.New(first)
	case argv != nil:
		return fmt.Errorf("installed through a package manager; upgrade it with %s", strings.Join(argv, " "))
	case !autostart.RunningUnderServiceManager():
		return errors.New("daemon is not managed by a service manager; upgrade it with runwisp upgrade")
	}
	return nil
}

// stationUpgrade replaces the binary with release tag and returns the restart
// onto it, which the station client runs once its result is sent.
func stationUpgrade(ctx context.Context, tag string, fatalCh chan<- error) (func(), error) {
	exe, err := update.Executable()
	if err != nil {
		return nil, err
	}
	if err := update.SelfReplace(ctx, upgradeHTTP, update.ReleasesURL, tag, goruntime.GOOS, goruntime.GOARCH, exe); err != nil {
		return nil, err
	}
	slog.Info("upgraded on station request; restarting onto the new release", "version", tag)
	return func() {
		if err := exitNonZero(fatalCh, errUpgradeRestart); err != nil {
			slog.Error("failed to restart after the upgrade; run runwisp restart", "err", err)
		}
	}, nil
}

const (
	// inputDrainTimeout bounds the input layer (HTTP handlers, station link).
	inputDrainTimeout = 3 * time.Second
	// fallbackTaskTimeout stands in for an unset [daemon] shutdown_timeout to
	// keep developer setups responsive.
	fallbackTaskTimeout = 3 * time.Second
	// drainKillMargin is the safety-net slack added on top of the shutdown
	// deadline, covering the force-kill and the reaping of survivors.
	drainKillMargin = 5 * time.Second
)

// effectiveTaskTimeout is the [daemon] shutdown_timeout gracefulShutdown
// actually applies.
func effectiveTaskTimeout(taskTimeout time.Duration) time.Duration {
	if taskTimeout <= 0 {
		return fallbackTaskTimeout
	}
	return taskTimeout
}

// shutdownBudget is the longest gracefulShutdown can take for a given
// [daemon] shutdown_timeout: survivors are killed one timeout after shutdown
// begins (or once the shorter input drain ends, if that is later), plus the
// kill margin. `runwisp stop`/`restart` size their wait from it.
func shutdownBudget(taskTimeout time.Duration) time.Duration {
	return max(inputDrainTimeout, effectiveTaskTimeout(taskTimeout)) + drainKillMargin
}

// gracefulShutdown tears down all daemon subsystems. Every run gets the same
// deadline, [daemon] shutdown_timeout from the moment shutdown begins: cron
// runs get their stop signal at once, services stop layer by layer in
// reverse-dependency order meanwhile, and whatever is still running at the
// deadline is SIGKILLed (at once with KillOnShutdown). The input layer (HTTP server, station connection)
// drains alongside under its own short deadline. Both runHeadless and
// runWithTUI funnel through here.
func gracefulShutdown(cancelStation context.CancelFunc, stationWG *sync.WaitGroup, svc *daemonServices, srv *server.Server) {
	taskTimeout := effectiveTaskTimeout(time.Duration(svc.TaskShutdownTimeout.Load()))
	if svc.KillOnShutdown {
		// A deadline of now: no service gets its graceful stop, and finishDrain
		// SIGKILLs every survivor straight away.
		taskTimeout = 0
	}
	deadline := time.Now().Add(taskTimeout)

	cancelStation()
	// Abort any depends_on launcher still waiting on a dependency so it can't
	// start a service mid-teardown.
	if svc.ServiceLaunchCancel != nil {
		svc.ServiceLaunchCancel()
	}
	// RetentionCleaner.Stop only cancels its loop's context — non-blocking,
	// so it's safe to call outside the deadline-bounded waits below.
	svc.RetentionCleaner.Stop()
	if svc.SoftDeletePurger != nil {
		svc.SoftDeletePurger.Stop()
	}
	if svc.MemoryReclaimer != nil {
		svc.MemoryReclaimer.Stop()
	}
	// nil receiver when the pprof endpoint was never enabled — Close handles it.
	svc.DebugServer.Close()

	// Stopping runs overlaps the input drain: once BeginShutdown has run, a
	// request still in flight can't start one (a trigger, an operator's service
	// start, or a reload's new service is refused), and the scheduler's mutators
	// are no-ops on a stopped cron. The final teardown (finishDrain) waits for
	// the input drain, though: a reload in flight can still swap the notifier
	// Notify.Stop would be stopping, and a handler can still hand the task
	// manager a write its persistence shutdown would drop.
	beginDrain(svc, taskTimeout)
	stopCtx, cancelStop := context.WithDeadline(context.Background(), deadline)
	defer cancelStop()
	servicesStopped := make(chan struct{})
	go func() {
		defer close(servicesStopped)
		stopServiceLayers(stopCtx, svc)
	}()

	inputCtx, cancelInput := context.WithTimeout(context.Background(), inputDrainTimeout)
	defer cancelInput()
	waitInput(inputCtx, stationWG, srv)
	<-servicesStopped

	finishDrain(svc, deadline)
	// After the drain, so the runs it ended have their updates stored.
	if svc.StopStationBridge != nil {
		svc.StopStationBridge()
	}
	// After the drain, so a handler run being stopped can still report its exit.
	if svc.Apps != nil {
		svc.Apps.Close()
	}
}

// waitInput waits for the request-accepting layer to quiesce: HTTP server
// drains in-flight handlers; station client returns from Run after stationCtx is
// cancelled. Once both return, downstream subsystems are no longer being
// called into and can be torn down without racing.
func waitInput(ctx context.Context, stationWG *sync.WaitGroup, srv *server.Server) {
	slog.Info("draining HTTP requests and closing station connection")
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		stationWG.Wait()
	}()

	if srv != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := srv.Shutdown(ctx); err != nil {
				slog.Warn("HTTP server shutdown error", "err", err)
			}
		}()
	}

	awaitOrLog(ctx, &wg, "input layer")
}

// beginDrain stops new work and signals cron runs: the scheduler stops, the
// task manager refuses every new run, and each active non-service run gets its
// stop signal now rather than after the services, so its graceful_stop runs
// alongside theirs inside the one shutdown deadline.
func beginDrain(svc *daemonServices, taskTimeout time.Duration) {
	if inflight := inflightRunCount(svc); inflight > 0 {
		slog.Info("stopping scheduler and waiting for in-flight runs",
			"in_flight", inflight, "timeout", taskTimeout)
	} else {
		slog.Info("stopping scheduler", "timeout", taskTimeout)
	}

	// No new cron firings from here on. Stop returns once the cron loop has
	// halted and any tick already firing has handed off its run.
	if svc.Scheduler != nil {
		svc.Scheduler.Stop()
	}
	// Nor any other new run: a held jittered fire, a retry or a queued run
	// would otherwise start while services stop.
	svc.TaskManager.BeginShutdown()
	svc.TaskManager.CancelTaskRuns()
}

// finishDrain stops notifications and the task manager once the service pass
// is over. The task manager cancels anything left and SIGKILLs survivors at
// deadline, recording them as ReasonDaemonStopped.
func finishDrain(svc *daemonServices, deadline time.Time) {
	// The task manager enforces the deadline itself (SIGKILL on survivors, then
	// it waits for them to be reaped). The outer wait only has to outlast that;
	// a timer of the same length would fire first and let the daemon exit
	// before the kill landed.
	ctx, cancel := context.WithDeadline(context.Background(), deadline.Add(drainKillMargin))
	defer cancel()
	// At least a moment, never 0: ShutdownWithDeadline(0) waits forever, and
	// the input drain can outlast a short shutdown_timeout.
	remaining := max(time.Until(deadline), time.Millisecond)
	// Before the task manager drains its writes: what the machine history still
	// holds goes in that queue.
	if svc.UsageHistory != nil {
		svc.UsageHistory.End()
	}

	var wg sync.WaitGroup
	wg.Go(func() { svc.Notify.Stop(ctx) })
	wg.Go(func() { svc.TaskManager.ShutdownWithDeadline(remaining) })
	awaitOrLog(ctx, &wg, "drain layer")
}

// waitDrain runs the worker drain on its own (no input layer), as
// gracefulShutdown does: signal, stop services, then kill at taskTimeout.
func waitDrain(svc *daemonServices, taskTimeout time.Duration) {
	deadline := time.Now().Add(taskTimeout)
	beginDrain(svc, taskTimeout)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	stopServiceLayers(ctx, svc)
	cancel()
	finishDrain(svc, deadline)
}

// inflightRunCount sums active runs across all tasks. Cheap enough at shutdown
// (one short read-locked count per task) to narrate what the drain is waiting
// on without adding a dedicated counter to the TaskManager interface.
func inflightRunCount(svc *daemonServices) int {
	total := 0
	for name := range svc.Tasks.Snapshot() {
		total += svc.TaskManager.GetActiveRunCount(name)
	}
	return total
}

// stopServiceLayers stops services layer by layer (see serviceStopLayers):
// every service in a layer gets its stop signal at once, and the next layer
// starts once all of them are idle. The whole pass shares ctx's deadline;
// whatever hasn't stopped by then is killed by finishDrain.
func stopServiceLayers(ctx context.Context, svc *daemonServices) {
	for _, layer := range serviceStopLayers(svc.Tasks.Snapshot()) {
		if ctx.Err() != nil {
			return
		}
		var wg sync.WaitGroup
		for _, task := range layer {
			if err := svc.TaskManager.StopService(task.Name); err != nil {
				slog.Warn("failed to stop service during shutdown", "task", task.Name, "err", err)
				continue
			}
			wg.Go(func() { _ = runtime.WaitIdle(ctx, svc.TaskManager, task.Name) })
		}
		wg.Wait()
	}
}

func awaitOrLog(ctx context.Context, wg *sync.WaitGroup, label string) {
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()

	select {
	case <-done:
	case <-ctx.Done():
		slog.Warn("graceful shutdown deadline exceeded", "phase", label)
	}
}

// daemonRuntime carries the long-lived daemon state that the headless and TUI
// shutdown paths both need: the pre-armed signal channel, the services bundle,
// the HTTP server, log routing handles, and the station cancel/wait pair.
// Bundling them keeps runHeadless / runWithTUI signatures narrow while leaving
// each field individually named.
type daemonRuntime struct {
	sigCh   <-chan os.Signal
	svc     *daemonServices
	srv     *server.Server
	fatalCh chan error
	// panicked reports a panic a crashguard.Guard recovered (crashguard.Panicked
	// in production); nil means none. Injected so tests don't share the latch.
	panicked      func() error
	reload        func() (model.ReloadResult, error)
	debugWriter   *tui.DebugLogWriter
	logBuffer     *server.DaemonLogBuffer
	cancelStation context.CancelFunc
	stationWG     *sync.WaitGroup
	// output mirrors job output to the daemon's stdout/stderr when
	// [daemon] log_output is on.
	output *runlog.OutputMirror
	// restart is set by requestRestart: the shutdown under way ends in a
	// restart in place.
	restart atomic.Bool
}

// subscribeRunLogs starts narrating runs on the daemon's own log streams: one
// line per lifecycle transition, plus the jobs' output when log_output is on.
// It returns the func that stops both.
func (rt *daemonRuntime) subscribeRunLogs() func() {
	stopLifecycle := runlog.Subscribe(rt.svc.EventBus)
	stopOutput := rt.output.Subscribe(rt.svc.EventBus)
	return func() {
		stopOutput()
		stopLifecycle()
	}
}

// runHeadless blocks until SIGINT/SIGTERM or restartSignal, then gracefully
// shuts down. The
// banner (or its non-TTY summary) already conveys "ready, listening" and, when
// no TUI is attached, a dim "Press Ctrl+C to stop." line — no slog cue here.
// sigCh is owned by runDaemon, which installs signal.Notify before any
// goroutine could self-signal — closing the race where a SIGTERM arriving
// during early init would terminate the process unhandled.
func runHeadless(rt *daemonRuntime) error {
	for sig := range rt.sigCh {
		if sig == syscall.SIGHUP {
			handleReloadSignal(rt)
			continue
		}
		if sig == restartSignal && !rt.requestRestart() {
			continue
		}

		start := time.Now()
		// A self-triggered teardown (exitNonZero, crashguard) arrives as
		// SIGTERM too; when that's the cause, log it as such instead of
		// implying a phantom external signal.
		cause := rt.exitCause()
		if cause != nil {
			slog.Error("shutting down, will exit non-zero", "cause", cause)
		} else if sig != restartSignal {
			slog.Info("received signal, shutting down", "signal", sig.String())
		}
		gracefulShutdown(rt.cancelStation, rt.stationWG, rt.svc, rt.srv)
		slog.Info("shutdown complete", "elapsed", time.Since(start).Round(time.Millisecond))
		if cause == nil {
			cause = rt.panicCause() // a guarded goroutine may panic mid-shutdown
		}
		return cause
	}
	return nil
}

// exitCause is why the daemon is shutting down itself, nil for an operator's
// SIGINT/SIGTERM. runDaemon returns it, so a non-nil cause exits 1: a fatal
// daemon failure must look like one to a service manager, or systemd's
// Restart=on-failure and OnFailure= never see it. Consumes fatalCh.
func (rt *daemonRuntime) exitCause() error {
	if err := readFatal(rt.fatalCh); err != nil {
		return err
	}
	return rt.panicCause()
}

func (rt *daemonRuntime) panicCause() error {
	if rt.panicked == nil {
		return nil
	}
	return rt.panicked()
}

// readFatal non-blockingly reads a fatal server error if one is pending. Nil
// means the shutdown was triggered by a genuine external signal, not a
// self-signalled server failure.
func readFatal(ch <-chan error) error {
	if ch == nil {
		return nil
	}
	select {
	case err := <-ch:
		return err
	default:
		return nil
	}
}

// handleReloadSignal services a SIGHUP by reconciling runwisp.toml against the
// live task set. A reload failure (bad config or a restart-only change) is
// logged and the daemon keeps running on its current set — SIGHUP never tears
// the process down. A nil reload func makes this a logged no-op.
func handleReloadSignal(rt *daemonRuntime) {
	if rt.reload == nil {
		slog.Warn("received SIGHUP but reload is not available in this mode")
		return
	}
	slog.Info("received SIGHUP, reloading configuration")
	result, err := rt.reload()
	if err != nil {
		slog.Error("reload rejected", "err", err)
		return
	}
	slog.Info("reload applied",
		"added", len(result.Added), "changed", len(result.Changed), "removed", len(result.Removed),
		"settings", result.Settings)
}

// runWithTUI starts the interactive TUI and shuts the daemon down once it
// exits. The daemon lives exactly as long as this process; always-on is what
// `runwisp service install` or Docker is for.
func runWithTUI(rt *daemonRuntime, info uikit.StartupInfo, f Flags) error {
	client := apiclient.NewUnix(daemonSocketPath(f))
	if rt.srv != nil {
		// Wait for the listeners to bind first so a slow boot doesn't trip a
		// spurious health-check warning (same race emitReadiness guards).
		waitServerReady(rt, serverReadyTimeout)
		if err := pollHealth(client, 3*time.Second); err != nil {
			slog.Warn("Health check did not pass before TUI start", "err", err)
		}
	}

	if rt.debugWriter != nil {
		// Route slog into the TUI debug panel and the ring buffer (so remote
		// TUI clients see the same lines): plain text, no timestamps, and the
		// lipgloss color profile is left untouched (the TUI owns the screen).
		// The panel is named "Debug" and described as "Internal events and
		// diagnostics" — operators who open it want full verbosity, including
		// the HTTP access lines that the headless stream demotes to DEBUG.
		// So pin the slog level to DEBUG here regardless of --log-level; the
		// flag still governs the headless / JSON output, which is the
		// public-facing surface.
		configureLogs(clilog.Options{
			Level:   slog.LevelDebug,
			Format:  clilog.FormatText,
			Output:  io.MultiWriter(rt.debugWriter, rt.logBuffer),
			TUIMode: true,
		})
	}

	// The quit dialog's spinner runs the shutdown; a force quit (ctrl+c, a
	// killed TUI) skips it, so it runs here after the TUI is gone. Once makes
	// the second call wait for the first instead of shutting down twice.
	var once sync.Once
	shutdown := func() error {
		once.Do(func() { gracefulShutdown(rt.cancelStation, rt.stationWG, rt.svc, rt.srv) })
		return nil
	}

	var launchTicketFunc func() (string, error)
	if rt.srv != nil {
		launchTicketFunc = func() (string, error) {
			return client.CreateLaunchTicket(context.Background())
		}
	}

	stopSignals := serveReloadSignals(rt)
	tuiErr := tui.StartTUI(tui.TUIConfig{
		Info:             info,
		Client:           client,
		ShutdownFunc:     shutdown,
		LaunchTicketFunc: launchTicketFunc,
		Daemon:           tui.DaemonOwned,
	}, rt.debugWriter)
	stopSignals()
	clilog.SetOutput(io.MultiWriter(os.Stderr, rt.logBuffer))
	if tuiErr != nil {
		slog.Warn("TUI exited with error", "err", tuiErr)
	}
	_ = shutdown()
	tui.PrintShutdownComplete()

	return rt.exitCause()
}

// serveReloadSignals answers SIGHUP with a config reload while the TUI owns
// the terminal, the way runHeadless does without one. restartSignal quits the
// TUI through SIGTERM, which it handles, and runWithTUI's shutdown then ends in
// a restart in place. SIGINT/SIGTERM are left to the TUI. The returned func
// stops serving.
func serveReloadSignals(rt *daemonRuntime) func() {
	done := make(chan struct{})
	go func() {
		defer crashguard.Guard()
		for {
			select {
			case <-done:
				return
			case sig := <-rt.sigCh:
				switch {
				case sig == syscall.SIGHUP:
					handleReloadSignal(rt)
				case sig == restartSignal && rt.requestRestart():
					_ = signalSelfTerm()
				}
			}
		}
	}()
	return func() { close(done) }
}
