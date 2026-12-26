// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/proxycidr"
)

type defaultsWire struct {
	Timeout      string `toml:"timeout,omitempty"`
	Jitter       string `toml:"jitter,omitempty"`
	WarnAfter    string `toml:"warn_after,omitempty"`
	Shell        string `toml:"shell,omitempty"`
	StopSignal   string `toml:"stop_signal,omitempty"`
	LogMaxSize   string `toml:"log_max_size,omitempty"`
	LogOnFull    string `toml:"log_on_full,omitempty"`
	KeepRuns     *int   `toml:"keep_runs,omitempty"`
	KeepSkips    *int   `toml:"keep_skips,omitempty"`
	KeepFor      string `toml:"keep_for,omitempty"`
	HealthyAfter string `toml:"healthy_after,omitempty"`
	// Nil when omitted, as in serviceSupervisionWire.
	RestartAttempts *int   `toml:"restart_attempts,omitempty"`
	RestartDelay    string `toml:"restart_delay,omitempty"`
	RestartBackoff  string `toml:"restart_backoff,omitempty"`

	CatchUp      *int   `toml:"catch_up,omitempty"`
	GracefulStop string `toml:"graceful_stop,omitempty"`

	limitsWire

	Failures []string `toml:"failures,omitempty"`

	Env         map[string]string `toml:"env,omitempty"`
	EnvFile     string            `toml:"env_file,omitempty"`
	Secrets     map[string]string `toml:"secrets,omitempty"`
	SecretsFile string            `toml:"secrets_file,omitempty"`
}

func (w *defaultsWire) toDefaults() (Defaults, error) {
	var err error
	timeout := parseField(&err, "defaults.timeout", parseDuration, w.Timeout)
	jitter := parseField(&err, "defaults.jitter", parseDuration, w.Jitter)
	warnAfter := parseField(&err, "defaults.warn_after", parseDuration, w.WarnAfter)
	keepFor := parseField(&err, "defaults.keep_for", parseKeepFor, w.KeepFor)
	keepRuns := parseField(&err, "defaults.keep_runs", parseKeepRuns, w.KeepRuns)
	keepSkips := parseField(&err, "defaults.keep_skips", parseKeepRuns, w.KeepSkips)
	logMaxSize := parseField(&err, "defaults.log_max_size", parseLogMaxSize, w.LogMaxSize)
	healthyAfter := parseField(&err, "defaults.healthy_after", parseDurationPtr, w.HealthyAfter)
	restartDelay := parseField(&err, "defaults.restart_delay", parseDurationPtr, w.RestartDelay)
	gracefulStop := parseField(&err, "defaults.graceful_stop", parseDurationPtr, w.GracefulStop)
	maxMemory := parseField(&err, "defaults.max_memory", parseMaxMemory, w.MaxMemory)
	maxCPUs := parseField(&err, "defaults.max_cpus", parseMaxCPUs, w.MaxCPUs)
	if err != nil {
		return Defaults{}, err
	}
	// Always resolved, so tasks without `failures` have something to inherit.
	failures := model.DefaultFailures()
	if w.Failures != nil {
		spec, perr := model.ParseFailures(w.Failures)
		if perr != nil {
			return Defaults{}, fmt.Errorf("invalid defaults.%w", perr)
		}
		failures = spec.Resolve(failures)
	}
	return Defaults{
		Timeout:         timeout,
		Jitter:          jitter,
		WarnAfter:       warnAfter,
		Shell:           w.Shell,
		StopSignal:      w.StopSignal,
		LogMaxSize:      logMaxSize,
		LogOnFull:       w.LogOnFull,
		KeepRuns:        keepRuns,
		KeepSkips:       keepSkips,
		KeepFor:         keepFor,
		HealthyAfter:    healthyAfter,
		RestartAttempts: w.RestartAttempts,
		RestartDelay:    restartDelay,
		RestartBackoff:  model.BackoffCurve(w.RestartBackoff),
		CatchUp:         w.CatchUp,
		GracefulStop:    gracefulStop,
		MaxMemory:       maxMemory,
		MaxCPUs:         maxCPUs,
		Failures:        failures,
		Env:             w.Env,
		EnvFile:         w.EnvFile,
		Secrets:         w.Secrets,
		SecretsFile:     w.SecretsFile,
	}, nil
}

type storageWire struct {
	MaxSize      string `toml:"max_size,omitempty"`
	MinFreeSpace string `toml:"min_free_space,omitempty"`
}

func (w *storageWire) toStorage() (Storage, error) {
	maxSize, err := parseScopedByteSize("storage.max_size", w.MaxSize)
	if err != nil {
		return Storage{}, err
	}
	minFree, err := parseScopedByteSize("storage.min_free_space", w.MinFreeSpace)
	if err != nil {
		return Storage{}, err
	}
	return Storage{
		MaxSize:      maxSize,
		MinFreeSpace: minFree,
	}, nil
}

// daemonWire is the [daemon] table.
//
// Include and IncludeCron are deliberately absent from the Daemon model:
// runtime.CheckNonReloadable compares Daemon structs, so a field there would make adding
// a crontab require a restart.
type daemonWire struct {
	Name            string `toml:"name,omitempty"`
	ShutdownTimeout string `toml:"shutdown_timeout,omitempty"`
	ExternalURL     string `toml:"external_url,omitempty"`
	// Nil (omitted) means true.
	CheckUpdates *bool  `toml:"check_updates,omitempty"`
	HeartbeatURL string `toml:"heartbeat_url,omitempty"`
	LogOutput    bool   `toml:"log_output,omitempty"`
	// Nil (omitted) means implied by metrics_listen.
	MetricsEnabled  *bool    `toml:"metrics_enabled,omitempty"`
	MetricsListen   string   `toml:"metrics_listen,omitempty"`
	TLS             string   `toml:"tls,omitempty"`
	TLSCert         string   `toml:"tls_cert,omitempty"`
	TLSKey          string   `toml:"tls_key,omitempty"`
	TrustedProxies  []string `toml:"trusted_proxies,omitempty"`
	APITokens       []string `toml:"api_tokens,omitempty"`
	ViewerAPITokens []string `toml:"viewer_api_tokens,omitempty"`
	Include         []string `toml:"include,omitempty"`
	IncludeCron     []string `toml:"include_cron,omitempty"`
	// Nil when omitted, so an explicit 0 can be rejected.
	MaxAgents *int   `toml:"max_agents,omitempty"`
	Timezone  string `toml:"timezone,omitempty"`
}

func (w *daemonWire) toDaemon() (Daemon, error) {
	shutdown, err := parseDuration(w.ShutdownTimeout)
	if err != nil {
		return Daemon{}, fmt.Errorf("invalid daemon.shutdown_timeout: %w", err)
	}
	externalURL, err := parseExternalURL(w.ExternalURL)
	if err != nil {
		return Daemon{}, err
	}
	heartbeatURL, err := parseHTTPURL("daemon.heartbeat_url", w.HeartbeatURL)
	if err != nil {
		return Daemon{}, err
	}
	metricsListen, err := parseMetricsListen(w.MetricsListen)
	if err != nil {
		return Daemon{}, err
	}
	// metrics_listen implies metrics are enabled, so an explicit false next to
	// it is a contradiction rather than a silent winner.
	if w.MetricsEnabled != nil && !*w.MetricsEnabled && metricsListen != "" {
		return Daemon{}, fmt.Errorf("invalid [daemon]: metrics_enabled = false cannot be combined with metrics_listen; remove metrics_listen, or drop metrics_enabled to let it stay implied")
	}
	tlsMode, err := parseTLSMode(w.TLS)
	if err != nil {
		return Daemon{}, err
	}
	trustedProxies, err := parseTrustedProxies(w.TrustedProxies)
	if err != nil {
		return Daemon{}, fmt.Errorf("invalid daemon.trusted_proxies: %w", err)
	}
	if err := validateAPITokens(w.APITokens, w.ViewerAPITokens); err != nil {
		return Daemon{}, err
	}
	if w.MaxAgents != nil && *w.MaxAgents < 1 {
		return Daemon{}, fmt.Errorf("invalid daemon.max_agents: %d (must be at least 1)", *w.MaxAgents)
	}
	return Daemon{
		Name:            strings.TrimSpace(w.Name),
		ShutdownTimeout: shutdown,
		ExternalURL:     externalURL,
		CheckUpdates:    model.OrDefault(w.CheckUpdates, true),
		MaxAgents:       model.OrDefault(w.MaxAgents, 0),
		HeartbeatURL:    heartbeatURL,
		LogOutput:       w.LogOutput,
		MetricsEnabled:  model.OrDefault(w.MetricsEnabled, metricsListen != ""),
		MetricsListen:   metricsListen,
		TLS:             tlsMode,
		TLSCert:         strings.TrimSpace(w.TLSCert),
		TLSKey:          strings.TrimSpace(w.TLSKey),
		TrustedProxies:  trustedProxies,
		APITokens:       w.APITokens,
		ViewerAPITokens: w.ViewerAPITokens,
	}, nil
}

// parseTrustedProxies returns the normalised CIDRs, dropping blanks. Catch-all
// ranges are rejected here so `runwisp validate` finds them.
func parseTrustedProxies(entries []string) ([]string, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(entries))
	for _, raw := range entries {
		cidr, err := proxycidr.Normalize(raw)
		if err != nil {
			return nil, err
		}
		if cidr != "" {
			out = append(out, cidr)
		}
	}
	return out, nil
}
