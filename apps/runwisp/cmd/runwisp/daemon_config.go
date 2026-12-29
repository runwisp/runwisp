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

// loadBootConfig is loadDaemonConfig plus the checks that also need the flags.
func loadBootConfig(ctx context.Context, configRepo *storage.SQLiteDatabase, mode daemonMode, src config.Source, basePath string) (*daemonConfig, error) {
	cfg, err := loadDaemonConfig(ctx, configRepo, mode, src)
	if err != nil {
		return nil, err
	}
	return cfg, validateExternalURLBasePath(cfg.Config.Daemon.ExternalURL, basePath)
}

func loadDaemonConfig(ctx context.Context, configRepo *storage.SQLiteDatabase, mode daemonMode, src config.Source) (*daemonConfig, error) {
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

	cfg, err := loadConfig(src)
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

// resolveAuthMode reads RUNWISP_AUTH. Only "off" and "on" are accepted, as a typo
// must not be guessed at. "off" together with RUNWISP_PASSWORD is rejected: a
// password that is never checked gives a false sense of security.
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

// checkAPITokensNeedAuth rejects API tokens under RUNWISP_AUTH=off: every caller
// can write then, so a "read-only" token would be a false promise. Checked at
// boot and on every reload.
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

// warnShortPassword only warns, since refusing would stop existing installs from
// booting after an upgrade.
func warnShortPassword(envVar, password string, generated bool) {
	if generated || password == "" || len(password) >= minPasswordLength {
		return
	}
	slog.Warn(fmt.Sprintf("%s is short and easy to guess over the network; use at least %d characters, e.g. from `openssl rand -base64 18`", envVar, minPasswordLength),
		"length", len(password))
}

// resolveViewerPassword returns "" when read-only access is off. It must differ
// from the admin password, or a login could not tell which role was meant.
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

// resolvePassword uses RUNWISP_PASSWORD, or mints an ephemeral password for this
// boot. It is never written to disk: that would leave a durable credential for
// anyone with a momentary read of the data directory.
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

// loadStationConfig passes empty overrides because cmd_station.go already put
// them in the environment.
func loadStationConfig(ctx context.Context, configRepo *storage.SQLiteDatabase, fp string) (station.Config, error) {
	cfg, err := station.LoadConfig(version.Version, "", "", fp)
	if err != nil || configRepo == nil {
		return cfg, err
	}
	if err := station.ApplyInstallID(ctx, configRepo, &cfg); err != nil {
		return cfg, fmt.Errorf("station install id: %w", err)
	}
	return cfg, nil
}

// resolveFingerprint tries the env override (not persisted), the stored value,
// then a freshly generated one that is persisted for the next boot.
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

// stationSource lets a station daemon run without a runwisp.toml: the station
// supplies its work. Only the root file may be missing; a file it names must exist.
type stationSource struct{ config.Source }

func (s stationSource) Load() (*config.Config, error) {
	cfg, err := s.Source.Load()
	if !configMissing(Flags{CfgFile: s.Path()}, err) {
		return cfg, err
	}
	return config.LoadMissing(s.Path())
}

func loadConfig(src config.Source) (*config.Config, error) {
	cfg, err := src.Load()
	if configMissing(Flags{CfgFile: src.Path()}, err) {
		return nil, noConfigError(src.Path())
	}
	return cfg, err
}
