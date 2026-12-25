// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/pelletier/go-toml/v2"

	"github.com/runwisp/runwisp/apps/runwisp/internal/atomicfile"
	"github.com/runwisp/runwisp/apps/runwisp/internal/autostart"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/settings"
)

// tuiSettingsFile is in the user's config dir, not the data dir: the choices are
// the person's, not the daemon's, and a remote client has no data dir. Empty
// without a home.
func tuiSettingsFile() string {
	home, _ := os.UserHomeDir()
	config := autostart.XDGConfigPath(home, os.Getenv("XDG_CONFIG_HOME"))
	if config == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(config), "tui.toml")
}

// loadTUISettings falls back to the defaults, so a broken file can't block the TUI.
func loadTUISettings() settings.Values {
	var v settings.Values
	data, err := os.ReadFile(tuiSettingsFile())
	if err != nil {
		return v
	}
	if err := toml.Unmarshal(data, &v); err != nil {
		slog.Warn("Ignoring unreadable TUI settings", "path", tuiSettingsFile(), "err", err)
		return settings.Values{}
	}
	return v
}

func saveTUISettings(v settings.Values) error {
	path := tuiSettingsFile()
	if path == "" {
		return errors.New("no home directory")
	}
	data, err := toml.Marshal(v)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return atomicfile.Write(path, data, 0o600)
}
