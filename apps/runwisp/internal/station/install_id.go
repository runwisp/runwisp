// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"context"

	"github.com/oklog/ulid/v2"
)

// installIDKey is the config entry holding this data directory's install id.
const installIDKey = "station_install_id"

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
