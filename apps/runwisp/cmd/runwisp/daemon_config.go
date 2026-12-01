// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/datadir"
	"github.com/runwisp/runwisp/apps/runwisp/internal/fingerprint"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server/auth"
	"github.com/runwisp/runwisp/apps/runwisp/internal/station"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
	"github.com/runwisp/runwisp/apps/runwisp/internal/version"
)

// daemonConfig holds resolved configuration and secrets for the daemon.
type daemonConfig struct {
	Fingerprint       string
	StationConfig     station.Config
	Config            *config.Config
	Password          string
	PasswordEphemeral bool
	ViewerPassword    string // RUNWISP_VIEWER_PASSWORD; "" leaves read-only access off
	SessionKey        []byte
	NoAuth            bool
}

func loadDaemonConfig(ctx context.Context, configRepo *storage.SQLiteDatabase, mode daemonMode, src config.Source) (*daemonConfig, error) {
	// Fingerprint resolution priority: an env override (not persisted), then the
	// DB (canonical store), then a freshly generated one persisted for next boot.
	fp, err := resolveFingerprint(ctx, configRepo)
	if err != nil {
		return nil, err
	}

	var stationCfg station.Config
	if mode == modeStation {
		if stationCfg, err = loadStationConfig(ctx, configRepo, fp); err != nil {
			return nil, err
		}
	}

	cfg, err := loadConfig(src, stationCfg.Enabled)
	if err != nil {
		return nil, err
	}

	noAuth, err := resolveAuthMode()
	if err != nil {
		return nil, err
	}
	if err := checkAPITokensNeedAuth(noAuth, cfg.Daemon); err != nil {
		return nil, err
	}

	password, ephemeral, err := resolvePassword()
	if err != nil {
		return nil, err
	}

	viewerPassword, err := resolveViewerPassword(password)
	if err != nil {
		return nil, err
	}

	warnShortPassword("RUNWISP_PASSWORD", password, ephemeral)
	warnShortPassword("RUNWISP_VIEWER_PASSWORD", viewerPassword, false)

	if viewerPassword != "" {
		slog.Info("read-only access enabled: RUNWISP_VIEWER_PASSWORD signs in sessions that can view but not change anything")
	}

	sessionKey, err := auth.DeriveSessionKey(password, fp)
	if err != nil {
		return nil, err
	}

	return &daemonConfig{
		Fingerprint:       fp,
		StationConfig:     stationCfg,
		Config:            cfg,
		Password:          password,
		PasswordEphemeral: ephemeral,
		ViewerPassword:    viewerPassword,
		SessionKey:        sessionKey,
		NoAuth:            noAuth,
	}, nil
}

// resolveAuthMode reads RUNWISP_AUTH and decides whether the daemon runs with
// authentication disabled. Auth is on by default; only the unambiguous value
// "off" (case-insensitive) turns it off, and "on" restates the default.
// Anything else is a configuration mistake the operator must see, not a value
// to be guessed at. Turning auth off while RUNWISP_PASSWORD is set is
// contradictory — a password that is never checked gives a false sense of
// security — so that is rejected too.
func resolveAuthMode() (noAuth bool, err error) {
	raw := strings.TrimSpace(os.Getenv("RUNWISP_AUTH"))
	if raw == "" {
		return false, nil
	}
	switch strings.ToLower(raw) {
	case "on":
		return false, nil
	case "off":
	default:
		return false, fmt.Errorf("RUNWISP_AUTH must be \"on\" or \"off\" when set (got %q)", raw)
	}
	if os.Getenv("RUNWISP_PASSWORD") != "" {
		return false, errors.New("RUNWISP_AUTH=off and RUNWISP_PASSWORD are mutually exclusive — unset one of them")
	}
	if os.Getenv("RUNWISP_VIEWER_PASSWORD") != "" {
		return false, errors.New("RUNWISP_AUTH=off and RUNWISP_VIEWER_PASSWORD are mutually exclusive — unset one of them")
	}
	return true, nil
}

// checkAPITokensNeedAuth rejects [daemon] api_tokens and viewer_api_tokens
// under RUNWISP_AUTH=off, as resolveAuthMode does RUNWISP_VIEWER_PASSWORD: with
// no auth boundary every caller can write, so a "read-only" token would be a
// false promise. Checked at boot and on every reload.
func checkAPITokensNeedAuth(noAuth bool, d config.Daemon) error {
	if noAuth && (len(d.APITokens) > 0 || len(d.ViewerAPITokens) > 0) {
		return errors.New("RUNWISP_AUTH=off accepts every request, so [daemon] api_tokens and viewer_api_tokens can't be used with it; remove them or turn auth on")
	}
	return nil
}

// minPasswordLength is the shortest RUNWISP_PASSWORD or RUNWISP_VIEWER_PASSWORD
// that boots without a warning. Login throttling slows guessing per client IP,
// but many IPs together can still work through a short password.
const minPasswordLength = 12

// warnShortPassword logs a warning when an operator-supplied password is
// shorter than minPasswordLength. Generated passwords are long enough, and an
// unset one ("") has nothing to guess. It only warns: refusing would stop
// existing installs from booting after an upgrade.
func warnShortPassword(envVar, password string, generated bool) {
	if generated || password == "" || len(password) >= minPasswordLength {
		return
	}
	slog.Warn(fmt.Sprintf("%s is short and easy to guess over the network; use at least %d characters, e.g. from `openssl rand -base64 18`", envVar, minPasswordLength),
		"length", len(password))
}

// resolveViewerPassword returns the optional read-only password from
// RUNWISP_VIEWER_PASSWORD, or "" when read-only access is off (the default).
// It must differ from the admin password: a login answering both secrets would
// have no way to say which role the operator meant.
func resolveViewerPassword(adminPassword string) (string, error) {
	pw := os.Getenv("RUNWISP_VIEWER_PASSWORD")
	if pw == "" {
		return "", nil
	}
	if pw == adminPassword {
		return "", errors.New("RUNWISP_VIEWER_PASSWORD must differ from RUNWISP_PASSWORD")
	}
	return pw, nil
}

// resolvePassword returns the daemon password. If RUNWISP_PASSWORD is set, the
// env value is used and ephemeral=false (sessions stay stable across restarts
// because auth.DeriveSessionKey will produce the same key). Otherwise a fresh
// random password is minted in memory for this boot only; ephemeral=true.
//
// The password is never read from or written to disk. Persisting it would
// undo the whole point of the env-var path (operators set RUNWISP_PASSWORD
// specifically to keep credentials out of the data directory) and would
// expose a durable credential to anyone with a momentary read of the data
// directory.
func resolvePassword() (password string, ephemeral bool, err error) {
	if envPw := os.Getenv("RUNWISP_PASSWORD"); envPw != "" {
		return envPw, false, nil
	}
	pw, err := datadir.GeneratePassword()
	if err != nil {
		return "", false, err
	}
	return pw, true, nil
}

// loadStationConfig loads the station settings with this data directory's
// install id and the token the station last rotated in. Env vars were already
// set by cmd_station.go, so LoadConfig gets empty overrides.
func loadStationConfig(ctx context.Context, configRepo *storage.SQLiteDatabase, fp string) (station.Config, error) {
	cfg, err := station.LoadConfig(version.Version, "", "", fp)
	if err != nil || configRepo == nil {
		return cfg, err
	}
	if err := station.ApplyInstallID(ctx, configRepo, &cfg); err != nil {
		return cfg, fmt.Errorf("station install id: %w", err)
	}
	if err := station.ApplyRotatedToken(ctx, configRepo, &cfg); err != nil {
		slog.Warn("failed to read the token the station rotated in; using the configured token", "err", err)
	}
	return cfg, nil
}

// resolveFingerprint resolves the daemon's per-install fingerprint: an env
// override wins (not persisted), else the DB's stored value, else a freshly
// generated one persisted for next boot.
func resolveFingerprint(ctx context.Context, configRepo *storage.SQLiteDatabase) (string, error) {
	if fp := strings.TrimSpace(os.Getenv("RUNWISP_FINGERPRINT")); fp != "" {
		return fp, nil
	}
	if fp, found, err := configRepo.GetConfigValue(ctx, storage.ConfigKeyFingerprint); err != nil {
		return "", err
	} else if found {
		return fp, nil
	}
	fp := fingerprint.Generate()
	if err := configRepo.SetConfigValue(ctx, storage.ConfigKeyFingerprint, fp); err != nil {
		return "", err
	}
	return fp, nil
}

func loadConfig(src config.Source, stationEnabled bool) (*config.Config, error) {
	cfg, err := src.Load()
	if err == nil {
		return cfg, nil
	}

	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	if stationEnabled {
		cfg := &config.Config{}
		config.ApplyDefaults(cfg)
		if perr := config.ApplyDaemonEnv(cfg); perr != nil {
			return nil, perr
		}
		return cfg, nil
	}

	return nil, noConfigError(src.Path())
}
