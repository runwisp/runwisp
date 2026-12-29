// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"log/slog"

	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/basepath"
	"github.com/runwisp/runwisp/apps/runwisp/internal/clilog"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/netguard"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

// appendPID1Warning warns when the daemon is PID 1 on Linux (a container without
// --init): RunWisp doesn't reap orphaned grandchildren, so they would pile up as
// zombies. pid and goos are parameters for tests.
func appendPID1Warning(warnings []string, pid int, goos string) []string {
	if pid != 1 || goos != "linux" {
		return warnings
	}
	return append(warnings, "RunWisp is PID 1 and doesn't reap orphaned processes, so they pile up as zombies. Run the container with --init (compose: init: true)")
}

// emitStartupBanner prints the TTY banner, or plain slog lines for non-TTY and
// JSON output, where the banner would be escape-code noise.
func emitStartupBanner(info uikit.StartupInfo, f Flags) {
	if clilog.FancyBanner(f.LogFormat) {
		tui.PrintStartup(info)
		return
	}
	logStartupSummary(info, webUIReachable(info.ListenURL, f.Host, config.RunningInContainer()))
}

// webUIReachable reports whether anyone could open the Web UI. A loopback bind
// inside a container is closed to everyone but `docker exec`, unless
// external_url says a proxy in the same network namespace fronts it.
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

// logStartupSummary emits the banner's essential facts as plain slog lines. The
// listen URL is left to emitReadiness, once the daemon is up.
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
	// The banner and the TUI both show the ephemeral password. Without this line a
	// headless daemon could come up with a login nobody can perform and never say
	// so. If nobody can reach the Web UI either, it is only Info.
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
	// AuthDisabled needs no line here: logSecurityWarnings already warned.
}

// daemonListenURL is the operator-reachable base URL of the Web UI: "" under
// --no-http, external_url when configured, else the bind URL.
func daemonListenURL(cfg *config.Config, f Flags) string {
	if f.NoHTTP {
		return ""
	}
	base, _ := basepath.Normalize(f.BasePath)
	if u := cfg.Daemon.ExternalURL; u != "" {
		return basepath.ExternalURL(u, base)
	}
	return localBindURL(tlsScheme(cfg.Daemon, f.Host), f.Host, f.Port) + base
}

// localBindURL maps wildcard binds to localhost, since 0.0.0.0 and :: are not
// connectable addresses.
func localBindURL(scheme, host string, port int) string {
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "localhost"
	}
	return fmt.Sprintf("%s://%s:%d", scheme, host, port)
}

// emitReadiness logs the "daemon is up" line headless operators rely on, once
// the local API answers. The TTY banner already prints the URL, so it is skipped
// there.
func emitReadiness(rt *daemonRuntime, listenURL string, f Flags) {
	// Wait for the listeners first, so a slow boot doesn't log a spurious "health
	// check did not pass" warning.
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

func logSecurityWarnings(cfg *daemonConfig, f Flags, tlsCfg tlsSetup) {
	if cfg.Config.Daemon.AllowStationDispatch {
		slog.Warn("Station dispatch enabled — the Station control plane can execute arbitrary commands (shell, container, compose) on this host")
	}
	nonLoopback := isNonLoopbackBind(f.Host)
	serving := tlsCfg.Scheme == "https"
	// Exactly one banner: auth disabled subsumes the non-loopback message, and the
	// cleartext banner only fires while a non-loopback bind is plain HTTP. With
	// HTTPS the operator gets a calm fingerprint line instead.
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
	// A banner, not a log line: the TUI's alt screen would wipe a lone warning, and
	// the operator has to see that these jobs are deliberately not scheduled.
	if held := config.Held(cfg.Config); held.Any() {
		slog.Warn("cron still owns some tasks; RunWisp is holding them",
			"count", len(held.Tasks), "cron", held.CronState)
		printHeldBanner(os.Stderr, held.Tasks, held.CronState)
	}
}

// printNoAuthBanner warns without blocking, since RUNWISP_AUTH=off is an explicit
// opt-in. On a non-loopback bind it carries both warnings, so they never stack.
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

// printNonLoopbackBanner warns that plain HTTP on a non-loopback bind exposes the
// auth cookie and session token in cleartext. It doesn't block: the operator may
// be on a private LAN or behind a TLS proxy.
func printNonLoopbackBanner(host string) {
	printBanner(os.Stderr, fmt.Sprintf(`  SECURITY: HTTP server is binding to %q (not loopback).
  The web UI and API will be reachable from the network in cleartext HTTP.
  Auth tokens travel over the wire — terminate TLS at a reverse proxy
  (nginx, caddy, traefik) and set RUNWISP_TRUSTED_PROXIES=<proxy-CIDR> so the
  daemon honors X-Forwarded-Proto. Do not expose plaintext HTTP to the
  public internet.
`, host))
}

func printBanner(w io.Writer, body string) {
	rule := strings.Repeat("=", 80)
	_, _ = fmt.Fprintf(w, "\n%s\n%s%s\n", rule, body, rule)
}
