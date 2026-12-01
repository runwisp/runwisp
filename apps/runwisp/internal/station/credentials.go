// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/oklog/ulid/v2"
)

// credentialsKey is the config entry holding the token the station rotated in.
const credentialsKey = "station_credentials"

// installIDKey is the config entry holding this data directory's install id.
const installIDKey = "station_install_id"

// CredentialStore persists small daemon settings (storage.SQLiteDatabase).
type CredentialStore interface {
	GetConfigValue(ctx context.Context, key string) (string, bool, error)
	SetConfigValue(ctx context.Context, key, value string) error
}

// storedCredentials is a rotated token and a fingerprint of the token the
// operator had configured when it was rotated in. The rotated token applies
// only while the operator still configures that same token, so configuring a
// new one (a fresh registration) always wins over a stale rotation.
type storedCredentials struct {
	Token            string `json:"token"`
	ConfiguredSHA256 string `json:"configuredSha256"`
}

func tokenFingerprint(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func saveRotatedToken(ctx context.Context, store CredentialStore, configured, token string) error {
	raw, err := json.Marshal(storedCredentials{Token: token, ConfiguredSHA256: tokenFingerprint(configured)})
	if err != nil {
		return err
	}
	return store.SetConfigValue(ctx, credentialsKey, string(raw))
}

// ApplyRotatedToken switches cfg to the token the station last rotated in,
// if the operator still configures the token it replaced. Call it at boot,
// before NewClient.
func ApplyRotatedToken(ctx context.Context, store CredentialStore, cfg *Config) error {
	if !cfg.Enabled || store == nil {
		return nil
	}
	raw, ok, err := store.GetConfigValue(ctx, credentialsKey)
	if err != nil || !ok {
		return err
	}
	var stored storedCredentials
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		return err
	}
	if stored.Token != "" && stored.ConfiguredSHA256 == tokenFingerprint(cfg.ConfiguredToken) {
		cfg.StationToken = stored.Token
	}
	return nil
}

// ApplyInstallID sets cfg.InstallID (hello's installId) to this data
// directory's id, generating a random one and storing it on first use. The
// fingerprint is no substitute: it is a word pair drawn from a few thousand,
// the same for two data directories run from one directory on one machine.
// Call it at boot, before NewClient.
func ApplyInstallID(ctx context.Context, store CredentialStore, cfg *Config) error {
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
