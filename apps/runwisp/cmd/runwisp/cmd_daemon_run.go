// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	stdruntime "runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"log/slog"

	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/clilog"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/crashguard"
	"github.com/runwisp/runwisp/apps/runwisp/internal/cronprobe"
	"github.com/runwisp/runwisp/apps/runwisp/internal/datadir"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/heartbeat"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/netguard"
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

// daemonMode controls which subsystems runDaemon initializes.
type daemonMode int

const (
	modeStandalone daemonMode = iota
	modeStation
)

// noTUI is the bind target for `runwisp station --no-tui`; cobra needs a stable
// address. The resolved value is read once at the station RunE boundary and
// passed into runDaemon as the headless argument — no logic helper reads it.
// (`runwisp daemon` passes headless=true directly; the bare `runwisp` passes
// false.)
var noTUI bool

func runDaemon(mode daemonMode, f Flags, headless bool) (err error) {
	headless, tuiAutoDisabled := resolveHeadless(headless)
	if f.NoHTTP {
		// Port 0 tells /api/daemon, the banner and the TUI there is no Web UI.
		f.Port = 0
	}

	// Arm SIGINT/SIGTERM before any goroutine could self-signal (superviseServerStart
	// raises SIGTERM on its own PID when srv.Start fails). Registered first so the
	// stop func runs last, after every other defer has unwound.
	sigCh, stopSignals := installSignalHandler()
	defer stopSignals()

	// Ring buffer for streaming daemon logs to remote TUI clients.
	logBuffer := server.NewDaemonLogBuffer(1000)
	debugWriter := configureBootLogRouting(logBuffer, f, headless)
	if tuiAutoDisabled {
		slog.Info("no interactive terminal detected — running headless (pass --no-tui to silence this)")
	}
	// If boot fails before the bubbletea program attaches, slog points at the
	// TUI debug buffer which nobody will ever read. Reroute it back to stderr
	// so the operator always sees why the daemon died.
	if !headless {
		defer rerouteLogsToStderrOnError(&err)
	}

	// Atomically claim ownership of the data dir via an OS-level flock before
	// touching any state. A read-then-write PID file leaves a window where two
	// racing `runwisp daemon` processes both pass the check and both start
	// executing tasks; the flock held here for the rest of the process's life
	// makes that impossible, and the kernel releases it the instant the
	// process dies (including SIGKILL) with no stale-PID heuristic needed.
	lock, err := datadir.AcquireDaemonLock(f.DataDir)
	if err != nil {
		return err
	}
	defer lock.Release()

	// Open database first — config values (fingerprint) live there.
	db, err := storage.New(f.DBPath())
	if err != nil {
		return err
	}

	src := configSource(f)
	cfg, err := loadDaemonConfig(context.Background(), db, mode, src)
	if err != nil {
		_ = db.Close()
		return err
	}

	// Warn standalone users who have a station token set but aren't using the
	// station subcommand.
	if mode == modeStandalone && os.Getenv("RUNWISP_STATION_TOKEN") != "" {
		slog.Warn("RUNWISP_STATION_TOKEN is set but ignored in standalone mode — use 'runwisp station' to start in station mode")
	}

	tlsCfg, err := resolveTLS(f, cfg.Config.Daemon)
	if err != nil {
		_ = db.Close()
		return err
	}

	logSecurityWarnings(cfg, f, tlsCfg)

	// Pin the on-disk identity of runwisp.toml + env_files so /api/daemon can
	// report config_stale and every surface can prompt for a reload.
	configSnap := config.NewSnapshot(src.Path(), cfg.Config, time.Now())

	svc, err := initDaemonServices(context.Background(), cfg, db, mode, f)
	if err != nil {
		return err
	}
	defer svc.DB.Close()

	daemonInfo := buildDaemonInfo(cfg, svc, configSnap.LoadedAt(), f.Port)

	// Background update check: best-effort, opt-out via [daemon] check_updates,
	// and a no-op on dev builds. Constructed before the server so its Status
	// hook can back /api/daemon; the goroutine is started (and stopped) below.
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

	// fatalCh carries the reason for a self-triggered teardown (a fatal
	// server-start error, a station restart request) back to the shutdown
	// path, which logs it instead of a phantom signal and returns it so the
	// daemon exits non-zero. Buffered + send-before-self-signal (exitNonZero)
	// so the value is visible by the time the signal handler reads it.
	fatalCh := make(chan error, 1)

	// Station client is only started in station mode; standalone gets no-ops.
	cancelStation, stationWG := startStationIfEnabled(mode, cfg, svc, srv, fatalCh)
	defer cancelStation()
	// After the station bridge subscribed, so it reports every service run.
	svc.StartServices()

	go superviseServerStart(srv, fatalCh)

	emitStartupBanner(startupInfo, f)

	// Headless: subscribe runlog AFTER the banner is on screen, then signal
	// readiness, then block on signals. Subscribing later matters because
	// catch-up / service-instance auto-starts during initDaemonServices fire
	// events asynchronously; an earlier subscribe would race the banner print
	// and intersperse `run started` lines through the middle of it. Their
	// existence is already visible in the banner ("Triggered N catch-up
	// runs", "service xN"). The TUI path narrates runs visually and so
	// skips this subscription.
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

// rerouteLogsToStderrOnError sends CLI logging back to stderr when runDaemon is
// returning an error. Deferred with a pointer to runDaemon's named return so it
// observes the final error at unwind. Split out to keep runDaemon's cognitive
// complexity in check.
func rerouteLogsToStderrOnError(err *error) {
	if *err != nil {
		clilog.SetOutput(os.Stderr)
	}
}

// newReconciler wires the reload reconciler that powers `runwisp reload` /
// SIGHUP. In station mode svc.Scheduler is nil (the Station schedules), so the
// reconciler swaps tasks, services and settings but touches no cron entries; the
// station client re-syncs the task list on the tasks.changed event published below.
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
	// The `failures` policy lives on model.Task, so Reconcile() swaps it into the
	// live registry and every run terminating afterwards is classified under the
	// new policy — notify routes on that persisted bit, so no notify-side refresh
	// is needed on reload. A successful reload tells dashboards to refetch the
	// task list (added/removed tasks, pauses a reload cleared). /api/daemon's
	// task list and config capability follow the reloaded set too; that refresh
	// runs here, after Reconcile swapped the registry, not in the settings commit
	// (which runs before it).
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

// isInteractiveTerminal reports whether both stdin (TUI key input) and stdout
// (TUI rendering) are attached to a real terminal. bubbletea needs both; when
// either is redirected, attaching the TUI would block forever on input that
// never arrives.
func isInteractiveTerminal() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

// resolveHeadless flips a TUI request (headless=false) to headless when stdin
// and stdout are not a real terminal. The interactive TUI needs both (bubbletea
// reads keys from stdin and renders to stdout); without them — a toolbox with no
// PTY, systemd, Docker, a process manager — attaching it blocks forever on input
// that never arrives, indistinguishable from a hang. `--no-tui` (and `runwisp
// daemon`) already pass headless=true. Returns the effective headless flag and
// whether the fallback fired, so the caller can log it once routing is set up.
// In a container headless is the only sensible mode, so the fallback there
// isn't reported: telling the operator to pass --no-tui would be noise.
func resolveHeadless(headless bool) (effective, autoDisabled bool) {
	if !headless && !isInteractiveTerminal() {
		return true, !config.RunningInContainer()
	}
	return headless, false
}

// installSignalHandler arms SIGINT/SIGTERM/SIGHUP/restartSignal on a buffered
// channel before any goroutine could self-signal (superviseServerStart raises
// SIGTERM on itself when srv.Start fails). SIGINT/SIGTERM shut the daemon down;
// SIGHUP triggers an explicit config reload, restartSignal a restart in place
// (see runHeadless). The returned stop func
// reverses signal.Notify so subsequent processes inherit the default
// disposition. The buffer is sized for the rare SIGHUP-during-shutdown overlap.
func installSignalHandler() (<-chan os.Signal, func()) {
	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, restartSignal)
	return sigCh, func() { signal.Stop(sigCh) }
}

// configureBootLogRouting wires the slog default to the right destination for
// the boot path: stderr (tee'd to logBuffer) when headless, or the TUI debug
// panel (also tee'd to logBuffer) when interactive. Returns the debug writer
// the TUI path needs to wire into the bubbletea program later; nil headless.
//
// Routing is set before the database opens so storage logs go to the right
// destination from the very first query. HTTP access logs flow through slog
// too (see internal/server/access_log.go), so the same destination is shared
// by every log line the daemon emits.
func configureBootLogRouting(logBuffer *server.DaemonLogBuffer, f Flags, headless bool) *tui.DebugLogWriter {
	if headless {
		// Headless: slog → stderr (tee'd to the ring buffer for remote TUI
		// streaming) with daemon-mode timestamps and TTY-aware color gating.
		configureLogs(clilog.Options{
			Level:      f.LogLevel,
			Format:     f.LogFormat,
			Output:     io.MultiWriter(os.Stderr, clilog.NewPlainWriter(logBuffer)),
			DaemonMode: true,
		})
		return nil
	}
	// TUI host: route slog into the debug panel + ring buffer right away, at
	// DEBUG, so every line (including HTTP access at DEBUG) is captured from
	// the first query — even before the bubbletea program attaches.
	// DebugLogWriter buffers up to 256 lines until SetProgram is called, then
	// flushes them. The fancy startup banner still prints to stderr via
	// tui.PrintStartup; this only redirects the slog stream.
	//
	// The panel is described as "Internal events and diagnostics": operators who
	// open it want full verbosity, including the HTTP access lines that the
	// headless stream demotes to DEBUG. So the level is pinned to DEBUG whatever
	// --log-level says; the flag still governs the headless / JSON output. Plain
	// text without timestamps, and the lipgloss color profile is left untouched
	// (the TUI owns the screen).
	debugWriter := tui.NewDebugLogWriter()
	configureLogs(clilog.Options{
		Level:   slog.LevelDebug,
		Format:  clilog.FormatText,
		Output:  io.MultiWriter(debugWriter, logBuffer),
		TUIMode: true,
	})
	return debugWriter
}

// startStationIfEnabled spins up the station client when running in station mode and
// returns the cancel/wait pair the shutdown path needs. Standalone gets a
// no-op cancel and empty WaitGroup so callers can defer/wait unconditionally.
func startStationIfEnabled(mode daemonMode, cfg *daemonConfig, svc *daemonServices, srv *server.Server, fatalCh chan<- error) (context.CancelFunc, *sync.WaitGroup) {
	if mode == modeStation {
		return startStationClient(context.Background(), cfg, svc, srv, fatalCh)
	}
	return func() {}, &sync.WaitGroup{}
}

// superviseServerStart runs srv.Start in this goroutine and, on failure, hands
// the cause to exitNonZero so the daemon's signal handler tears the rest of the
// process down cleanly instead of leaving us in a half-initialized state.
func superviseServerStart(srv *server.Server, fatalCh chan<- error) {
	if startErr := srv.Start(); startErr != nil {
		slog.Error("Server failed", "err", startErr)
		_ = exitNonZero(fatalCh, startErr)
	}
}

// exitNonZero reports cause on fatalCh, then self-signals SIGTERM: the signal
// handler runs the normal graceful shutdown and returns cause, so the process
// exits 1 and a service manager (systemd Restart=on-failure and OnFailure=,
// launchd KeepAlive SuccessfulExit=false) sees a failure rather than a clean
// stop. The send happens before the signal so the handler can distinguish this
// from an external signal. Non-blocking: a cause already pending exits
// non-zero just the same.
func exitNonZero(fatalCh chan<- error, cause error) error {
	select {
	case fatalCh <- cause:
	default:
	}
	return signalSelfTerm()
}

// signalSelfTerm sends this process SIGTERM so it shuts down through the
// ordinary signal path.
func signalSelfTerm() error {
	return syscall.Kill(os.Getpid(), syscall.SIGTERM)
}

// appendPID1Warning adds a warning when the daemon is PID 1 on Linux, i.e. the
// init process of a container started without --init. RunWisp doesn't reap
// orphaned grandchildren, so they would pile up as zombies unnoticed. pid and
// goos are parameters so the check is testable without being PID 1.
func appendPID1Warning(warnings []string, pid int, goos string) []string {
	if pid != 1 || goos != "linux" {
		return warnings
	}
	return append(warnings, "RunWisp is PID 1 and doesn't reap orphaned processes, so they pile up as zombies. Run the container with --init (compose: init: true)")
}

// emitStartupBanner picks between the fancy multi-section TTY banner and the
// plain slog summary. The fancy banner is for interactive terminals; piped
// into Docker logs / journald (non-TTY) or under --log-format=json it would
// be escape-code noise, so headless emits the same essential facts as plain
// slog lines.
func emitStartupBanner(info uikit.StartupInfo, f Flags) {
	if clilog.FancyBanner(f.LogFormat) {
		tui.PrintStartup(info)
		return
	}
	logStartupSummary(info, webUIReachable(info.ListenURL, f.Host, config.RunningInContainer()))
}

// webUIReachable reports whether anyone could open the Web UI. A loopback
// bind inside a container (the station image's default without a password)
// is closed to everyone but `docker exec`, unless external_url says a proxy
// in the same network namespace fronts it. On a host, loopback still serves
// the local browser.
func webUIReachable(listenURL, bindHost string, inContainer bool) bool {
	if listenURL == "" {
		return false
	}
	if !inContainer || isNonLoopbackBind(bindHost) {
		return true
	}
	u, err := url.Parse(listenURL)
	return err != nil || !netguard.IsLoopbackHost(u.Hostname())
}

// logStartupSummary emits the banner's essential facts as plain slog lines for
// non-TTY / JSON output, so a headless operator still sees version, paths, task
// count, and any startup warnings without ANSI escapes in the log stream. The
// listen URL is reported separately by emitReadiness once the daemon is up.
func logStartupSummary(info uikit.StartupInfo, webUIReachable bool) {
	slog.Info("RunWisp starting",
		"version", info.Version,
		"config", info.ConfigPath,
		"data_dir", info.DataDir,
		"db", info.DBPath,
		"log_dir", info.LogDir,
		"tasks", len(info.Tasks),
	)
	if info.Fingerprint != "" {
		slog.Info("instance fingerprint", "fingerprint", info.Fingerprint)
	}
	if info.Timezone != "" {
		slog.Info("scheduler timezone", "timezone", info.Timezone, "source", info.TimezoneSource)
	}
	// The TTY banner and the TUI header both surface the ephemeral password, so
	// only the headless path — every container, every systemd unit — could
	// otherwise come up with a login nobody can perform and say nothing about
	// it in the log. A Web UI nobody can reach makes that Info, not a warning.
	if info.PasswordEphemeral && !info.AuthDisabled {
		level := slog.LevelWarn
		if !webUIReachable {
			level = slog.LevelInfo
		}
		slog.Log(context.Background(), level, "no RUNWISP_PASSWORD set, so this boot generated a random Web UI password; print it with `runwisp password`. It changes on every restart and signs out existing sessions",
			"hint", "runwisp password")
	}
	if info.CrashedRuns > 0 {
		slog.Warn("marked crashed runs from previous session", "count", info.CrashedRuns)
	}
	if pr := info.PendingRuns; pr.Total > 0 {
		slog.Info("recovered pending runs",
			"resumed", pr.Resumed, "requeued", pr.Queued,
			"skipped", pr.Skipped, "failed", pr.Failed)
	}
	if info.CatchUpTriggered > 0 {
		slog.Info("triggered catch-up runs for missed cron ticks", "count", info.CatchUpTriggered)
	}
	for _, w := range info.InitWarnings {
		slog.Warn("init warning", "detail", w)
	}
	for _, w := range info.ScheduleWarnings {
		slog.Warn("schedule warning", "detail", w)
	}
	// AuthDisabled needs no line here: logSecurityWarnings already emits the
	// WARN (and the stderr banner) in every mode before this summary runs.
}

// absPathOrFallback resolves p to an absolute path, falling back to the
// original value if resolution fails (e.g. unreadable CWD). Refusing to
// boot over a cosmetic resolution failure would be the wrong trade.
func absPathOrFallback(p string) string {
	if p == "" {
		return p
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

// daemonListenURL returns the operator-reachable base URL of the Web UI:
// "" under --no-http, [daemon] external_url when configured, else <scheme>://<bind-host>:<port>
// where scheme follows the resolved TLS mode. Wildcard binds are mapped to
// localhost because 0.0.0.0/:: are not themselves connectable addresses.
func daemonListenURL(cfg *config.Config, f Flags) string {
	if f.NoHTTP {
		return ""
	}
	if u := cfg.Daemon.ExternalURL; u != "" {
		return u
	}
	return localBindURL(tlsScheme(cfg.Daemon, f.Host), f.Host, f.Port)
}

// localBindURL builds the operator-reachable <scheme>://host:port for a bind,
// mapping wildcard binds to localhost (0.0.0.0/:: are not connectable
// addresses). It is the external_url-free fallback shared by daemonListenURL
// and takeover.
func localBindURL(scheme, host string, port int) string {
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "localhost"
	}
	return fmt.Sprintf("%s://%s:%d", scheme, host, port)
}

// serverReadyTimeout bounds how long readiness probes wait for the listeners
// to bind before giving up and proceeding. Generous because a bind-mounted
// data dir can make the first socket bind slow; a genuine bind failure
// short-circuits via fatalCh long before this elapses.
const serverReadyTimeout = 10 * time.Second

// waitServerReady blocks until the server's listeners are bound, a fatal
// server-start error occurs, or timeout elapses. A consumed fatal error is put
// back on fatalCh so the shutdown path can still read it (readiness and
// shutdown run sequentially on the same goroutine, so the re-send never races).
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

// emitReadiness waits for the daemon's local API to answer, then logs an
// accurate readiness line. Headless operators (Docker / systemd / JSON
// pipelines) rely on this as the "daemon is up" signal in the absence of a
// banner cue. When the fancy TTY banner is shown it already prints
// "Listening on <url>" — emitting an extra slog line on top would duplicate
// the message and break the clean visual hand-off from banner → run events.
func emitReadiness(rt *daemonRuntime, listenURL string, f Flags) {
	// Wait for the listeners to bind before probing, so a slow (bind-mount)
	// boot doesn't trip a spurious "health check did not pass" warning. A fatal
	// bind error short-circuits the wait and flows through the shutdown path.
	waitServerReady(rt, serverReadyTimeout)
	client := apiclient.NewUnix(daemonSocketPath(f))
	if err := pollHealth(client, 3*time.Second); err != nil {
		slog.Warn("health check did not pass during startup", "err", err)
	}
	if clilog.FancyBanner(f.LogFormat) {
		return
	}
	if listenURL == "" {
		slog.Info("ready")
		return
	}
	slog.Info("ready, listening", "url", listenURL)
}

// logSecurityWarnings emits log warnings for security-sensitive configurations.
func logSecurityWarnings(cfg *daemonConfig, f Flags, tlsCfg tlsSetup) {
	if cfg.Config.Daemon.AllowStationDispatch {
		slog.Warn("Station dispatch enabled — the Station control plane can execute arbitrary commands (shell, container, compose) on this host")
	}
	nonLoopback := isNonLoopbackBind(f.Host)
	serving := tlsCfg.Scheme == "https"
	// Exactly one banner: when auth is disabled it subsumes the non-loopback
	// message, so the two warnings never stack. The cleartext-exposure banner
	// only fires when a non-loopback bind is still plain HTTP (tls = "off");
	// auto-HTTPS removes the eavesdrop risk, so it gets a calm fingerprint line
	// instead — the same SHA-256 the startup banner shows for verification.
	switch {
	case f.NoHTTP:
		// Nothing listens on the network, so auth and bind address don't matter.
	case cfg.NoAuth:
		slog.Warn("Authentication is DISABLED (RUNWISP_AUTH=off) — the API and Web UI accept unauthenticated requests")
		printNoAuthBanner(f.Host, nonLoopback)
	case nonLoopback && !serving:
		printNonLoopbackBanner(f.Host)
	}
	if serving {
		origin := "self-signed"
		if !tlsCfg.Generated {
			origin = "operator-provided"
		}
		slog.Info("Serving HTTPS", "bind", f.Host, "cert", origin, "fingerprint", "sha256:"+tlsCfg.Fingerprint)
	}
	for _, w := range config.Warnings(cfg.Config) {
		slog.Warn(w)
	}
	// Held jobs get a banner rather than a warning line: the operator has to see
	// that a set of their jobs is deliberately not being scheduled, and a single
	// slog.Warn among the boot INFO lines is exactly what the TUI's alt-screen
	// switch then wipes off the terminal.
	if held := config.Held(cfg.Config); held.Any() {
		slog.Warn("cron still owns some tasks; RunWisp is holding them",
			"count", len(held.Tasks), "cron", held.CronState)
		printHeldBanner(os.Stderr, held.Tasks, held.CronState)
	}
}

// printNoAuthBanner writes an unmissable stderr banner when the daemon runs
// with RUNWISP_AUTH=off. Like printNonLoopbackBanner it warns without blocking:
// the operator opted in explicitly and may be on a trusted setup (local dev,
// container on a private network) — they get a clear statement of what is
// exposed, not a roadblock. When the bind address is also non-loopback, this
// single banner carries both warnings so they never stack.
func printNoAuthBanner(host string, nonLoopback bool) {
	var network string
	if nonLoopback {
		network = fmt.Sprintf("  The HTTP server is binding to %q (not loopback), so this applies to\n  anyone on the network.\n", host)
	}
	printBanner(os.Stderr, "  SECURITY: Authentication is DISABLED (RUNWISP_AUTH=off).\n"+network+
		`  Whoever can reach this port has FULL control of the daemon: browsing run
  history and logs, and triggering tasks that execute shell commands as this
  user. Only use this for local development or on a trusted, isolated
  network. Never expose this port to the public internet.
`)
}

// printNonLoopbackBanner writes an unmissable stderr banner when the daemon
// is binding to an address reachable beyond localhost. Plain HTTP over a real
// network exposes the auth cookie and session token in cleartext; we want operators to
// see this clearly without forcing them to add extra flags or terminate the
// process — they may know what they're doing (private LAN, behind a TLS proxy,
// etc.) and just need a visible reminder, not a roadblock.
func printNonLoopbackBanner(host string) {
	printBanner(os.Stderr, fmt.Sprintf(`  SECURITY: HTTP server is binding to %q (not loopback).
  The web UI and API will be reachable from the network in cleartext HTTP.
  Auth tokens travel over the wire — terminate TLS at a reverse proxy
  (nginx, caddy, traefik) and set RUNWISP_TRUSTED_PROXIES=<proxy-CIDR> so the
  daemon honors X-Forwarded-Proto. Do not expose plaintext HTTP to the
  public internet.
`, host))
}

// printBanner frames body between two full-width rules, so a warning stands out
// among the lines around it.
func printBanner(w io.Writer, body string) {
	rule := strings.Repeat("=", 80)
	_, _ = fmt.Fprintf(w, "\n%s\n%s%s\n", rule, body, rule)
}
