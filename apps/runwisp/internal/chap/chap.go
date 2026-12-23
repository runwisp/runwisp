// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package chap computes the login response: PBKDF2-HMAC-SHA256 of the password,
// salted with the single-use nonce. Server, CLI and browser must agree on it
// byte for byte. The slow KDF makes guessing from an intercepted transcript
// expensive on a LAN without TLS; it does not replace TLS.
package chap

import (
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/hex"
)

// Iterations is the PBKDF2 work factor. It MUST match the browser's copy in
// apps/ui/src/lib/api.ts. 600k is OWASP's guidance for PBKDF2-HMAC-SHA256 and
// stays under a second in WebCrypto.
const Iterations = 600_000

const keyLength = 32

// Response is the hex-encoded answer to a challenge.
func Response(password, nonce string) string {
	key, err := pbkdf2.Key(sha256.New, password, []byte(nonce), Iterations, keyLength)
	if err != nil {
		// Key only errors on absurd parameters, and ours are constants.
		panic("chap: pbkdf2 derivation failed: " + err.Error())
	}
	return hex.EncodeToString(key)
}
