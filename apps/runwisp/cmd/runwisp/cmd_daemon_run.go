// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	stdruntime "runtime"
	"syscall"
	"time"

	"log/slog"

	"github.com/runwisp/runwisp/apps/runwisp/internal/basepath"
	"github.com/runwisp/runwisp/apps/runwisp/internal/clilog"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/crashguard"
	"github.com/runwisp/runwisp/apps/runwisp/internal/cronprobe"
	"github.com/runwisp/runwisp/apps/runwisp/internal/datadir"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/heartbeat"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runlog"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/update"
	"github.com/runwisp/runwisp/apps/runwisp/internal/version"
	"golang.org/x/term"
)

type daemonMode int

const (
	modeStandalone daemonMode = iota
	modeStation
)

// noTUI is the bind target for `runwisp station --no-tui`. Only the station RunE
// reads it, and passes it to runDaemon as headless.
var noTUI bool

// prepareDaemonFlags applies what one flag implies for another and rejects a bad base path.
func prepareDaemonFlags(f Flags) (Flags, error) {
	basePath, err := basepath.Normalize(f.BasePath)
	if err != nil {
		return f, fmt.Errorf("RUNWISP_BASE_PATH: %w", err)
	}
	f.BasePath = basePath
	if f.NoHTTP {
		// Port 0 tells /api/daemon, the banner and the TUI there is no Web UI.
		f.Port = 0
	}
	return f, nil
}

// claimDaemon takes the data dir, then checks the port. Both come before any state
// is touched or service started.
func claimDaemon(f Flags) (*datadir.DaemonLock, error) {
	if err := ensureDataDir(f); err != nil {
		return nil, err
	}
	// An OS-level flock: a PID file check would let two racing daemons both start,
	// and the kernel releases the flock the instant the process dies, even on SIGKILL.
	lock, err := datadir.AcquireDaemonLock(f.DataDir)
	if err != nil {
		return nil, err
	}
	if f.Port != 0 {
		if err := checkPortFree(f.Host, f.Port); err != nil {
			lock.Release()
			return nil, err
		}
	}
	return lock, nil
}

func runDaemon(mode daemonMode, f Flags, headless bool) (err error) {
	f, err = prepareDaemonFlags(f)
	if err != nil {
		return err
	}
	headless, tuiAutoDisabled := resolveHeadless(headless)

	// Arm the signals before any goroutine could self-signal (superviseServerStart
	// does when srv.Start fails). Registered first so the stop func runs last.
	sigCh, stopSignals := installSignalHandler()
	defer stopSignals()

	logBuffer := server.NewDaemonLogBuffer(1000)
	debugWriter := configureBootLogRouting(logBuffer, f, headless)
	if tuiAutoDisabled {
		slog.Info("no interactive terminal detected — running headless (pass --no-tui to silence this)")
	}
	// If boot fails before the TUI attaches, slog points at a debug buffer nobody
	// will read. Reroute it to stderr so the operator sees why the daemon died.
	if !headless {
		defer rerouteLogsToStderrOnError(&err)
	}

	lock, err := claimDaemon(f)
	if err != nil {
		return err
	}
	defer lock.Release()

	// Open the database first: config values (fingerprint) live there.
	db, err := storage.New(f.DBPath())
	if err != nil {
		return err
	}

	src := configSource(f, mode)
	cfg, err := loadBootConfig(context.Background(), db, mode, src, f.BasePath)
	if err != nil {
		_ = db.Close()
		return err
	}

	if mode == modeStandalone && os.Getenv("RUNWISP_STATION_TOKEN") != "" {
		slog.Warn("RUNWISP_STATION_TOKEN is set but ignored in standalone mode — use 'runwisp station' to start in station mode")
	}

	tlsCfg, err := resolveTLS(f, cfg.Config.Daemon)
	if err := cmp.Or(err, checkMetricsAddr(cfg.Config.Daemon)); err != nil {
		_ = db.Close()
		return err
	}

	logSecurityWarnings(cfg, f, tlsCfg)

	// Pin the on-disk identity of runwisp.toml and env_files so /api/daemon can
	// report config_stale.
	configSnap := config.NewSnapshot(src.Path(), cfg.Config, time.Now())

	svc, err := initDaemonServices(context.Background(), cfg, db, mode, f)
	if err != nil {
		return err
	}
	defer svc.DB.Close()

	daemonInfo := buildDaemonInfo(cfg, svc, configSnap.LoadedAt(), f.Port)

	// Constructed before the server because its Status hook backs /api/daemon; the
	// goroutine starts below.
	updateChecker := update.NewChecker(version.Version, stdruntime.GOOS, stdruntime.GOARCH, cfg.Config.Daemon.CheckUpdates)
	updateCtx, cancelUpdate := context.WithCancel(context.Background())
	defer cancelUpdate()
	go updateChecker.Run(updateCtx)

	// Dead man's switch ping ([daemon] heartbeat_url); idles while unset.
	pinger := heartbeat.New(cfg.Config.Daemon.HeartbeatURL, version.Version, slog.Default())
	go pinger.Run(updateCtx)

	// Job output on the daemon's own stdout/stderr (`docker logs`). Subscribed
	// only when headless, below: a TUI owns the terminal.
	output := runlog.NewOutputMirror(os.Stdout, os.Stderr, f.LogFormat == clilog.FormatJSON, cfg.Config.Daemon.LogOutput)

	settings := &settingsApplier{
		svc:         svc,
		fingerprint: cfg.Fingerprint,
		updates:     updateChecker,
		heartbeat:   pinger,
		output:      output,
		noAuth:      cfg.NoAuth,
	}
	reconciler, reloadFn := newReconciler(cfg, svc, src, configSnap, settings)
	if mode == modeStandalone {
		// Cron holds only matter to a local scheduler.
		defer reconciler.WatchCronHolds(cronprobe.Probe)()
	}
	doc, fromApp := src.(*config.DocumentSource)
	if fromApp && reloadFn != nil {
		reloadFn = serveAppConfig(svc.Apps, doc, reloadFn)
	}

	srv, err := server.New(server.Options{
		DB:                  svc.DB,
		NotificationDB:      svc.DB,
		NotificationHub:     svc.Notify.Hub,
		TaskManager:         svc.TaskManager,
		Tasks:               svc.Tasks,
		Scheduler:           svc.Scheduler,
		Host:                f.Host,
		Port:                f.Port,
		BasePath:            f.BasePath,
		NoHTTP:              f.NoHTTP,
		DataDir:             absPathOrFallback(f.DataDir),
		ConfigPath:          absPathOrFallback(f.CfgFile),
		AppConfig:           fromApp,
		SocketPath:          daemonSocketPath(f),
		LogDir:              f.LogDir(),
		EventBus:            svc.EventBus,
		Password:            cfg.Password,
		PasswordEphemeral:   cfg.PasswordEphemeral,
		ViewerPassword:      cfg.ViewerPassword,
		SessionKey:          cfg.SessionKey,
		NoAuth:              cfg.NoAuth,
		AllowAgentReplies:   cfg.Config.Daemon.AllowAgentReplies,
		AgentChats:          svc.Executor,
		TrustedProxies:      cfg.Config.Daemon.TrustedProxies,
		APITokens:           cfg.Config.Daemon.APITokens,
		ViewerAPITokens:     cfg.Config.Daemon.ViewerAPITokens,
		OnSignedInVisit:     svc.DetectedURL.Observe,
		DetectedExternalURL: svc.DetectedURL.Load,
		DaemonInfo:          daemonInfo,
		ConfigStale:         configSnap.Stale,
		ConfigWarnings:      reconciler.Warnings,
		CronChanged:         configSnap.CronChanged,
		UpdateStatus:        updateChecker.Status,
		TaskUsage:           svc.Usage.TaskUsage,
		RunUsage:            svc.Usage.RunUsage,
		UsageChunks:         svc.UsageChunks,
		UsageHistory:        svc.ReadUsageHistory,
		RecordUsage:         svc.RecordUsage,
		RunOutputLines:      svc.Executor.RunOutputLines,
		DaemonLogBuffer:     logBuffer,
		MetricsEnabled:      cfg.Config.Daemon.MetricsEnabled,
		MetricsListen:       cfg.Config.Daemon.MetricsListen,
		TLSCert:             tlsCfg.CertPath,
		TLSKey:              tlsCfg.KeyPath,
		Reload:              reloadFn,
		Apps:                svc.Apps,
	})
	if err != nil {
		return err
	}
	// Before any listener starts, so every reload sees it.
	settings.srv = srv

	startupInfo := uikit.StartupInfo{
		Version:    version.Version,
		ConfigPath: absPathOrFallback(f.CfgFile),
		AppConfig:  fromApp,
		DataDir:    absPathOrFallback(f.DataDir),
		DBPath:     f.DBPath(),
		LogDir:     f.LogDir(),
		Port:       f.Port,
		ListenURL:  daemonListenURL(cfg.Config, f),

		TLSFingerprint: tlsCfg.Fingerprint,

		Name:           daemonInfo.Name,
		Fingerprint:    cfg.Fingerprint,
		Capabilities:   daemonInfo.Capabilities,
		Tasks:          daemonInfo.Tasks,
		Timezone:       daemonInfo.ResolvedTimezone,
		TimezoneSource: daemonInfo.TimezoneSource,
		ServiceManaged: daemonInfo.ServiceManaged,

		PasswordEphemeral: cfg.PasswordEphemeral,
		Password:          cfg.Password,
		AuthDisabled:      cfg.NoAuth,

		StationEnabled:   cfg.StationConfig.Enabled,
		SchedulingActive: daemonInfo.SchedulingActive,
		Headless:         headless,

		ScheduleWarnings: svc.ScheduleResult.Warnings,
		InitWarnings:     appendPID1Warning(svc.InitWarnings, os.Getpid(), stdruntime.GOOS),
		CrashedRuns:      svc.CrashedRuns,
		PendingRuns:      svc.PendingSummary,
		CatchUpTriggered: svc.CatchUpResult.Triggered,
	}

	// fatalCh carries the reason for a self-triggered teardown to the shutdown path,
	// so the daemon logs it and exits non-zero. It is buffered and sent before the
	// self-signal, so the value is there when the signal handler reads it.
	fatalCh := make(chan error, 1)

	cancelStation, stationWG := startStationClient(context.Background(), cfg, svc, srv, fatalCh)
	defer cancelStation()
	// After the station bridge subscribed, so it reports every service run.
	svc.StartServices()

	go superviseServerStart(srv, fatalCh)

	emitStartupBanner(startupInfo, f)

	// Subscribe runlog after the banner is on screen: catch-up and service
	// auto-starts fire events asynchronously, so an earlier subscribe would print
	// `run started` lines through the middle of it.
	rt := &daemonRuntime{
		sigCh:         sigCh,
		svc:           svc,
		srv:           srv,
		fatalCh:       fatalCh,
		panicked:      crashguard.Panicked,
		reload:        reloadFn,
		debugWriter:   debugWriter,
		logBuffer:     logBuffer,
		cancelStation: cancelStation,
		stationWG:     stationWG,
		output:        output,
	}

	var runErr error
	if headless {
		defer rt.subscribeRunLogs()()
		emitReadiness(rt, startupInfo.ListenURL, f)
		runErr = runHeadless(rt)
	} else {
		runErr = runWithTUI(rt, startupInfo, f)
	}
	return rt.restartOutcome(runErr)
}

// rerouteLogsToStderrOnError is deferred with a pointer to runDaemon's named
// return, so it sees the final error at unwind.
func rerouteLogsToStderrOnError(err *error) {
	if *err != nil {
		clilog.SetOutput(os.Stderr)
	}
}

// newReconciler wires the reload behind `runwisp reload` and SIGHUP. In station
// mode svc.Scheduler is nil, so no cron entries are touched; the station client
// re-syncs on the tasks.changed event published below.
func newReconciler(cfg *daemonConfig, svc *daemonServices, src config.Source, snap *config.Snapshot, settings *settingsApplier) (*runtime.Reconciler, func() (model.ReloadResult, error)) {
	r := runtime.NewReconciler(runtime.ReconcilerDeps{
		Source:    src,
		Baseline:  cfg.Config,
		Registry:  svc.Tasks,
		Scheduler: svc.Scheduler,
		Manager:   svc.TaskManager,
		DB:        svc.DB,
		Snapshot:  snap,
		Settings:  settings.prepare,
		Now:       time.Now,
	})
	// Everything below runs after Reconcile swapped the registry, so the task list
	// dashboards refetch and /api/daemon's config capability follow the new set.
	// The settings commit runs before the swap and is too early for it. Notify needs
	// no refresh for `failures`: it routes on the bit persisted per run.
	return r, func() (model.ReloadResult, error) {
		result, err := r.Reconcile()
		if err != nil {
			return result, err
		}
		if settings.srv != nil {
			tasks, caps := liveTaskInfo(svc)
			settings.srv.UpdateDaemonInfo(func(info *model.DaemonInfo) {
				info.Tasks, info.Capabilities = tasks, caps
				info.ConfigLoadedAt = snap.LoadedAt()
			})
		}
		if svc.EventBus != nil {
			svc.EventBus.Publish(events.EventTasksChanged, events.TasksChangedEvent{})
		}
		return result, nil
	}
}

// isInteractiveTerminal requires a real terminal on both stdin and stdout;
// bubbletea needs both and would block forever otherwise.
func isInteractiveTerminal() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

// resolveHeadless flips a TUI request to headless without a real terminal, where
// the TUI would hang on input that never arrives. autoDisabled tells the caller
// to log the fallback; it stays false in a container, where headless is the only
// sensible mode.
func resolveHeadless(headless bool) (effective, autoDisabled bool) {
	if !headless && !isInteractiveTerminal() {
		return true, !config.RunningInContainer()
	}
	return headless, false
}

// installSignalHandler arms SIGINT/SIGTERM (shut down), SIGHUP (reload) and
// restartSignal (restart in place). The returned stop func restores the default
// disposition. The buffer covers a rare SIGHUP during shutdown.
func installSignalHandler() (<-chan os.Signal, func()) {
	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, restartSignal)
	return sigCh, func() { signal.Stop(sigCh) }
}

// configureBootLogRouting points slog at stderr when headless or the TUI debug
// panel otherwise, both tee'd to logBuffer. It runs before the database opens so
// the first query's logs land there. The returned writer is nil when headless.
func configureBootLogRouting(logBuffer *server.DaemonLogBuffer, f Flags, headless bool) *tui.DebugLogWriter {
	if headless {
		configureLogs(clilog.Options{
			Level:      f.LogLevel,
			Format:     f.LogFormat,
			Output:     io.MultiWriter(os.Stderr, clilog.NewPlainWriter(logBuffer)),
			DaemonMode: true,
		})
		return nil
	}
	// DebugLogWriter buffers lines until SetProgram is called, so logs from before
	// the TUI attaches are kept. The panel is for full diagnostics, so its level is
	// DEBUG whatever --log-level says; the flag governs only headless output.
	debugWriter := tui.NewDebugLogWriter()
	configureLogs(clilog.Options{
		Level:   slog.LevelDebug,
		Format:  clilog.FormatText,
		Output:  io.MultiWriter(debugWriter, logBuffer),
		TUIMode: true,
	})
	return debugWriter
}

// superviseServerStart hands a srv.Start failure to exitNonZero, so the process
// shuts down instead of staying half-initialized.
func superviseServerStart(srv *server.Server, fatalCh chan<- error) {
	if startErr := srv.Start(); startErr != nil {
		slog.Error("Server failed", "err", startErr)
		_ = exitNonZero(fatalCh, startErr)
	}
}

// exitNonZero reports cause on fatalCh, then sends itself SIGTERM: the normal
// graceful shutdown runs, the process exits 1 and a service manager sees a
// failure. The send must come before the signal so the handler can tell this
// from an external one. A cause already pending exits non-zero just the same.
func exitNonZero(fatalCh chan<- error, cause error) error {
	select {
	case fatalCh <- cause:
	default:
	}
	return signalSelfTerm()
}

func signalSelfTerm() error {
	return syscall.Kill(os.Getpid(), syscall.SIGTERM)
}

// serverReadyTimeout is generous because a bind-mounted data dir can make the
// first socket bind slow. A real bind failure arrives on fatalCh long before.
const serverReadyTimeout = 10 * time.Second

// waitServerReady blocks until the listeners are bound, a fatal server-start
// error occurs, or timeout elapses. A consumed fatal error is put back for the
// shutdown path, which runs later on this same goroutine, so that never races.
func waitServerReady(rt *daemonRuntime, timeout time.Duration) {
	if rt.srv == nil {
		return
	}
	select {
	case <-rt.srv.Ready():
	case err := <-rt.fatalCh:
		rt.fatalCh <- err
	case <-time.After(timeout):
	}
}

// absPathOrFallback returns p unchanged when it can't be resolved: a cosmetic
// failure must not stop the boot.
func absPathOrFallback(p string) string {
	if p == "" {
		return p
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}
