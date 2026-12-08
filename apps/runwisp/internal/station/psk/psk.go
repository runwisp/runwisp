// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package psk holds the primitives of the station protocol's authentication
// (spec: Authentication), shared by the daemon's client and its test station.
// Only symmetric primitives authenticate, so nothing here falls with RSA or
// elliptic curves; ML-KEM only adds forward secrecy.
package psk

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"math/big"
	"strings"
)

// TokenPrefix starts every runner token.
const TokenPrefix = "rwrun_"

// TagBytes is what sealing adds to a frame.
const TagBytes = 16

// TokenOrg returns the org id of a runner token, ok=false for any other
// shape. A token is rwrun_ and the base62 (0-9a-zA-Z) of
// N = org * 2^256 + secret, the secret 32 random bytes and the org its
// characters as base-38 digits, first character least significant, each
// digit 1 + its index in orgAlphabet. No digit is 0, so the org ends where
// the number does.
func TokenOrg(token string) (org string, ok bool) {
	rest, found := strings.CutPrefix(token, TokenPrefix)
	if !found {
		return "", false
	}
	n, ok := new(big.Int).SetString(rest, 62)
	if !ok || n.Sign() <= 0 {
		return "", false
	}
	n.Rsh(n, 256)
	var b strings.Builder
	base, d := big.NewInt(int64(len(orgAlphabet)+1)), new(big.Int)
	for n.Sign() > 0 {
		n.DivMod(n, base, d)
		if d.Sign() == 0 {
			return "", false
		}
		b.WriteByte(orgAlphabet[d.Int64()-1])
	}
	return b.String(), b.Len() > 0
}

// orgAlphabet is every character an org id (a slug) can hold.
const orgAlphabet = "-0123456789abcdefghijklmnopqrstuvwxyz"

// TokenKey is K = HMAC-SHA256(token, "runwisp.v1 psk"), what the station
// stores in place of the token.
func TokenKey(token string) []byte {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte("runwisp.v1 psk"))
	return mac.Sum(nil)
}

// TokenHash names the token to the station without revealing it.
func TokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// TranscriptHash binds the keys to both authentication frames, byte for byte.
func TranscriptHash(f1, f2 []byte) []byte {
	h := sha256.New()
	h.Write([]byte("runwisp.v1"))
	for _, f := range [][]byte{f1, f2} {
		h.Write(binary.BigEndian.AppendUint32(nil, uint32(len(f))))
		h.Write(f)
	}
	return h.Sum(nil)
}

// Keys are one session's keys.
type Keys struct {
	MAC, D2S, S2D []byte
}

// SessionKeys derives the session's keys from K, the ML-KEM shared secret and
// the transcript hash.
func SessionKeys(k, shared, th []byte) (Keys, error) {
	secret := append(append([]byte{}, k...), shared...)
	out, err := hkdf.Key(sha256.New, secret, th, "runwisp.v1 keys", 96)
	if err != nil {
		return Keys{}, err
	}
	return Keys{MAC: out[:32], D2S: out[32:64], S2D: out[64:]}, nil
}

// Proof is auth:proof's mac.
func Proof(kMac, th []byte) []byte {
	mac := hmac.New(sha256.New, kMac)
	mac.Write(th)
	return mac.Sum(nil)
}

// Counter is one direction of the channel: AES-256-GCM under its own key with
// a 96-bit big-endian frame counter as the nonce. Not safe for concurrent use:
// each frame must go out in the order its counter was taken.
type Counter struct {
	aead cipher.AEAD
	seq  uint64
}

// NewCounter starts a direction at frame 0.
func NewCounter(key []byte) (*Counter, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Counter{aead: aead}, nil
}

func (c *Counter) nonce() []byte {
	n := make([]byte, c.aead.NonceSize())
	binary.BigEndian.PutUint64(n[len(n)-8:], c.seq)
	c.seq++
	return n
}

// Seal encrypts the next frame.
func (c *Counter) Seal(plaintext []byte) []byte {
	return c.aead.Seal(nil, c.nonce(), plaintext, nil)
}

// Open decrypts the next frame.
func (c *Counter) Open(ciphertext []byte) ([]byte, error) {
	return c.aead.Open(nil, c.nonce(), ciphertext, nil)
}
