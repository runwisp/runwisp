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

// startStationClient does nothing when the config leaves the station off, as it
// always is outside station mode.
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
		UsageHistory: stationUsageHistory{svc.UsageHistory, svc.DB.UsageHistory},
		SystemStats:  srv.SystemStats,
		InstanceName: srv.InstanceName,
		Timezone:     srv.Timezone,
	})
	if clientErr != nil {
		slog.Error("Failed to create station client", "err", clientErr)
		return cancelStation, &stationWG
	}

	// Outlives stationCtx: runs that end during the shutdown drain still get their
	// updates stored.
	svc.StopStationBridge = stationClient.StartBridge(stationCtx)
	stationWG.Go(func() {
		defer crashguard.Guard()
		// Recovery only reads and writes the local database; the archives it
		// leaves pending upload after the first welcome.
		stationClient.Recover(stationCtx, svc.UnfinishedRuns)
		if runErr := stationClient.Run(stationCtx); runErr != nil {
			slog.Error("Station integration stopped", "err", runErr)
		}
	})

	return cancelStation, &stationWG
}

// errRestartRequested exits non-zero on purpose: systemd and launchd only bring
// back a daemon that did not exit cleanly.
var errRestartRequested = errors.New("restart requested by station; exiting so the service manager starts RunWisp again")

// requestSelfRestart shuts down gracefully with a non-zero exit, so the service
// manager starts the daemon again. Refused when no service manager would (it
// would stop for good), and without the operator's station-dispatch opt-in, as a
// restart is at least as sensitive as an ad-hoc run.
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

// selfRestartBlocker says why requestSelfRestart would refuse, or nil. The
// station client advertises it at connect, so the dashboard can explain it.
func selfRestartBlocker(allowStationDispatch bool) error {
	if !allowStationDispatch {
		return station.DisabledError{Reason: "station dispatch disabled (set RUNWISP_ALLOW=station-dispatch to enable)"}
	}
	if !autostart.RunningUnderServiceManager() {
		return errors.New("daemon is not managed by a service manager; restart it manually")
	}
	return nil
}

var errUpgradeRestart = errors.New("upgraded by the station; exiting so the service manager starts the new release")

// stationUpgradeBlocker says why a station upgrade would be refused, or nil. The
// operator must opt in, the binary must be one RunWisp replaces itself, and a
// service manager must be there to start the new one.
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
	// fallbackTaskTimeout stands in for an unset [daemon] shutdown_timeout.
	fallbackTaskTimeout = 3 * time.Second
	// drainKillMargin covers the force-kill and reaping after the deadline.
	drainKillMargin = 5 * time.Second
)

func effectiveTaskTimeout(taskTimeout time.Duration) time.Duration {
	if taskTimeout <= 0 {
		return fallbackTaskTimeout
	}
	return taskTimeout
}

// shutdownBudget is the longest gracefulShutdown can take: survivors are killed
// after taskTimeout (or the input drain, if longer), plus the kill margin.
// `runwisp stop` and `restart` size their wait from it.
func shutdownBudget(taskTimeout time.Duration) time.Duration {
	return max(inputDrainTimeout, effectiveTaskTimeout(taskTimeout)) + drainKillMargin
}

// gracefulShutdown gives every run one shared deadline, taskTimeout from now.
// Cron runs get their stop signal at once, services stop layer by layer in
// reverse-dependency order, and survivors are SIGKILLed at the deadline. The
// input layer drains alongside under its own short deadline.
func gracefulShutdown(cancelStation context.CancelFunc, stationWG *sync.WaitGroup, svc *daemonServices, srv *server.Server) {
	taskTimeout := effectiveTaskTimeout(time.Duration(svc.TaskShutdownTimeout.Load()))
	if svc.KillOnShutdown {
		// A deadline of now makes finishDrain SIGKILL every survivor straight away.
		taskTimeout = 0
	}
	deadline := time.Now().Add(taskTimeout)

	cancelStation()
	// Abort any depends_on launcher so it can't start a service mid-teardown.
	if svc.ServiceLaunchCancel != nil {
		svc.ServiceLaunchCancel()
	}
	// Stop only cancels a context and doesn't block.
	svc.RetentionCleaner.Stop()
	if svc.SoftDeletePurger != nil {
		svc.SoftDeletePurger.Stop()
	}
	if svc.MemoryReclaimer != nil {
		svc.MemoryReclaimer.Stop()
	}
	svc.DebugServer.Close()

	// Stopping runs may overlap the input drain, because after BeginShutdown no
	// request can start a run. finishDrain must wait for it, though: a reload in
	// flight can still swap the notifier, and a handler can still write through the
	// task manager.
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

// waitInput waits until the HTTP server and the station client have quiesced, so
// the subsystems they call into can be torn down without racing.
func waitInput(ctx context.Context, stationWG *sync.WaitGroup, srv *server.Server) {
	slog.Info("draining HTTP requests and closing station connection")
	var wg sync.WaitGroup
	wg.Go(stationWG.Wait)
	if srv != nil {
		wg.Go(func() {
			if err := srv.Shutdown(ctx); err != nil {
				slog.Warn("HTTP server shutdown error", "err", err)
			}
		})
	}

	awaitOrLog(ctx, &wg, "input layer")
}

// beginDrain stops new work and signals every non-service run now, not after the
// services, so its graceful_stop shares the one shutdown deadline.
func beginDrain(svc *daemonServices, taskTimeout time.Duration) {
	if inflight := inflightRunCount(svc); inflight > 0 {
		slog.Info("stopping scheduler and waiting for in-flight runs",
			"in_flight", inflight, "timeout", taskTimeout)
	} else {
		slog.Info("stopping scheduler", "timeout", taskTimeout)
	}

	// Stop returns once any tick already firing has handed off its run.
	if svc.Scheduler != nil {
		svc.Scheduler.Stop()
	}
	// A held jittered fire, a retry or a queued run would otherwise start while
	// services stop.
	svc.TaskManager.BeginShutdown()
	svc.TaskManager.CancelTaskRuns()
}

// finishDrain stops notifications, then the task manager, which SIGKILLs
// survivors at deadline and records them as ReasonDaemonStopped.
func finishDrain(svc *daemonServices, deadline time.Time) {
	// The task manager enforces the deadline itself. This outer wait has to outlast
	// it, or the daemon could exit before the kill landed.
	ctx, cancel := context.WithDeadline(context.Background(), deadline.Add(drainKillMargin))
	defer cancel()
	// Never 0: ShutdownWithDeadline(0) waits forever, and the input drain can outlast
	// a short shutdown_timeout.
	remaining := max(time.Until(deadline), time.Millisecond)
	// Must come before the task manager drains its writes, as this adds to them.
	if svc.UsageHistory != nil {
		svc.UsageHistory.End()
	}

	var wg sync.WaitGroup
	wg.Go(func() { svc.Notify.Stop(ctx) })
	wg.Go(func() { svc.TaskManager.ShutdownWithDeadline(remaining) })
	awaitOrLog(ctx, &wg, "drain layer")
}

func inflightRunCount(svc *daemonServices) int {
	total := 0
	for name := range svc.Tasks.Snapshot() {
		total += svc.TaskManager.GetActiveRunCount(name)
	}
	return total
}

// stopServiceLayers signals a whole layer at once and starts the next one when
// all of it is idle. Whatever hasn't stopped by ctx's deadline is left to
// finishDrain.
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

// daemonRuntime is the state the headless and TUI shutdown paths share.
type daemonRuntime struct {
	sigCh   <-chan os.Signal
	svc     *daemonServices
	srv     *server.Server
	fatalCh chan error
	// panicked reports a panic a crashguard.Guard recovered; nil means none. Injected
	// so tests don't share the latch.
	panicked      func() error
	reload        func() (model.ReloadResult, error)
	debugWriter   *tui.DebugLogWriter
	logBuffer     *server.DaemonLogBuffer
	cancelStation context.CancelFunc
	stationWG     *sync.WaitGroup
	// output mirrors job output to the daemon's stdout/stderr when
	// [daemon] log_output is on.
	output *runlog.OutputMirror
	// restart is set by requestRestart: the shutdown ends in a restart in place.
	restart atomic.Bool
}

// subscribeRunLogs logs one line per run transition, plus the jobs' output when
// log_output is on. The returned func stops both.
func (rt *daemonRuntime) subscribeRunLogs() func() {
	stopLifecycle := runlog.Subscribe(rt.svc.EventBus)
	stopOutput := rt.output.Subscribe(rt.svc.EventBus)
	return func() {
		stopOutput()
		stopLifecycle()
	}
}

// runHeadless blocks until SIGINT, SIGTERM or restartSignal, then shuts down.
// sigCh is armed by runDaemon before any goroutine could self-signal, so an early
// SIGTERM can't kill the process unhandled.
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
		// A self-triggered teardown also arrives as SIGTERM; log its real cause.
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

// exitCause is why the daemon is shutting itself down, nil for an operator's
// signal. Non-nil exits 1, or systemd's Restart=on-failure would never see the
// failure. Consumes fatalCh.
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

// readFatal returns a pending fatal server error without blocking, or nil when an
// external signal caused the shutdown.
func readFatal(ch <-chan error) error {
	select {
	case err := <-ch:
		return err
	default:
		return nil
	}
}

// handleReloadSignal reloads on SIGHUP. A failed reload is logged and the daemon
// keeps running on its current config.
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

// runWithTUI runs the TUI and shuts the daemon down once it exits.
func runWithTUI(rt *daemonRuntime, info uikit.StartupInfo, f Flags) error {
	client := apiclient.NewUnix(daemonSocketPath(f))
	if rt.srv != nil {
		waitServerReady(rt, serverReadyTimeout)
		if err := pollHealth(client, 3*time.Second); err != nil {
			slog.Warn("Health check did not pass before TUI start", "err", err)
		}
	}

	// The quit dialog runs the shutdown behind its spinner; a force quit skips that,
	// so it runs here. Once makes the second call wait for the first.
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
		Settings:         loadTUISettings(),
		SaveSettings:     saveTUISettings,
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

// serveReloadSignals answers SIGHUP with a reload while the TUI owns the
// terminal. restartSignal quits the TUI through SIGTERM, and runWithTUI then
// restarts in place. SIGINT and SIGTERM are left to the TUI.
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
