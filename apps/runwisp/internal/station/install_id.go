// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"context"

	"github.com/oklog/ulid/v2"
)

// installIDKey is the config entry holding this data directory's install id.
const installIDKey = "station_install_id"

// duplicateInstallHint is logged when the station drops this daemon because
// another one connected with the same install id: typically a data directory
// copied to a second machine.
const duplicateInstallHint = "another daemon is connected to the station with this daemon's install id. " +
	"If this data directory was copied from another machine, stop this daemon and run 'runwisp station reset-id' to give it an id of its own"

// SettingStore persists small daemon settings (storage.SQLiteDatabase).
type SettingStore interface {
	GetConfigValue(ctx context.Context, key string) (string, bool, error)
	SetConfigValue(ctx context.Context, key, value string) error
}

// ApplyInstallID sets cfg.InstallID (hello's installId) to this data
// directory's id, generating a random one and storing it on first use. The
// fingerprint is no substitute: it is a word pair drawn from a few thousand,
// the same for two data directories run from one directory on one machine.
// Call it at boot, before NewClient.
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

// InstallResetter stores a new install id and forgets what the old install
// owed its station (storage.SQLiteDatabase).
type InstallResetter interface {
	ResetStationInstall(ctx context.Context, key, installID string) error
}

// ResetInstallID stores a fresh install id for this data directory and
// returns it, so a copy of the data directory stops presenting the id of the
// one it was copied from. The new install starts clean: the old one's unacked
// updates and pending uploads are dropped, and its executionIds may be
// dispatched again. The daemon reads the id at boot, so run it while the
// daemon is stopped.
func ResetInstallID(ctx context.Context, store InstallResetter) (string, error) {
	id := ulid.Make().String()
	if err := store.ResetStationInstall(ctx, installIDKey, id); err != nil {
		return "", err
	}
	return id, nil
}
