// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"context"

	"github.com/oklog/ulid/v2"
)

const installIDKey = "station_install_id"

// duplicateInstallHint is logged when another daemon connected with the same
// install id, typically from a copied data directory.
const duplicateInstallHint = "another daemon is connected to the station with this daemon's install id. " +
	"If this data directory was copied from another machine, stop this daemon and run 'runwisp station reset-id' to give it an id of its own"

type SettingStore interface {
	GetConfigValue(ctx context.Context, key string) (string, bool, error)
	SetConfigValue(ctx context.Context, key, value string) error
}

// ApplyInstallID sets cfg.InstallID to this data directory's id, random and
// stored on first use. The fingerprint won't do: it is one of a few thousand
// word pairs, and the same for two data directories run from one folder.
func ApplyInstallID(ctx context.Context, store SettingStore, cfg *Config) error {
	if !cfg.Enabled || store == nil {
		return nil
	}
	id, ok, err := store.GetConfigValue(ctx, installIDKey)
	if err != nil {
		return err
	}
	if !ok || id == "" {
		id = ulid.Make().String()
		if err := store.SetConfigValue(ctx, installIDKey, id); err != nil {
			return err
		}
	}
	cfg.InstallID = id
	return nil
}

type InstallResetter interface {
	ResetStationInstall(ctx context.Context, key, installID string) error
}

// ResetInstallID gives a copied data directory its own id. The old install's
// unacked updates and pending uploads are dropped, and its executionIds may be
// dispatched again. Run it with the daemon stopped, which reads the id at boot.
func ResetInstallID(ctx context.Context, store InstallResetter) (string, error) {
	id := ulid.Make().String()
	if err := store.ResetStationInstall(ctx, installIDKey, id); err != nil {
		return "", err
	}
	return id, nil
}
