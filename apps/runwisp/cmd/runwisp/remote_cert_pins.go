// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

// A remote daemon's self-signed certificate is trusted the way ssh trusts host
// keys: pin its SHA-256 on first connect, keyed by daemon URL, and refuse the URL
// if it ever changes. A cert that chains to a trusted CA is verified normally,
// and the URL is then pinned as CA-verified.

// certPinStore keeps the pins. The apiclient calls Load and Store from inside the
// TLS handshake, so both must tolerate a missing or corrupt file.
type certPinStore struct{}

func pinStorePath() (string, error) {
	return runwispCacheFile("pinned_certs.json")
}

// Load treats an unreadable file as first contact.
func (certPinStore) Load(key string) (string, bool) {
	path, err := pinStorePath()
	if err != nil {
		return "", false
	}
	fp, ok := loadJSONCacheMap[string](path)[key]
	return fp, ok && fp != ""
}

// Store records the fingerprint seen on first contact. A failed write is only
// logged: the next connection pins again.
func (certPinStore) Store(key, fingerprint string) {
	path, err := pinStorePath()
	if err != nil {
		return
	}
	storeJSONCacheEntry(path, "cert pin", key, fingerprint)
}
