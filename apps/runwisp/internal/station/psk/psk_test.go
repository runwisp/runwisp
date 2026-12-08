// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package psk

import (
	"bytes"
	"crypto/mlkem"
	"crypto/mlkem/mlkemtest"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// vectorFile is the handshake's golden vector, shared with the station so
// both sides derive the same keys from the same frames.
const vectorFile = "../../../../../packages/asyncapi/vectors/auth.json"

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	require.NoError(t, err)
	return b
}

func TestVector(t *testing.T) {
	raw, err := os.ReadFile(vectorFile)
	require.NoError(t, err)
	var v map[string]string
	require.NoError(t, json.Unmarshal(raw, &v))

	token := v["token"]
	org, ok := TokenOrg(token)
	require.True(t, ok)
	assert.Equal(t, "org1", org)
	assert.Equal(t, v["tokenKey"], hex.EncodeToString(TokenKey(token)))

	// The KEM, from its seed and randomness, gives the vector's frames.
	dk, err := mlkem.NewDecapsulationKey768(unhex(t, v["mlkemSeed"]))
	require.NoError(t, err)
	shared, ct, err := mlkemtest.Encapsulate768(dk.EncapsulationKey(), unhex(t, v["encapsulationRandomness"]))
	require.NoError(t, err)
	assert.Equal(t, v["sharedSecret"], hex.EncodeToString(shared))
	var init, challenge struct {
		Data map[string]string `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(v["authInit"]), &init))
	require.NoError(t, json.Unmarshal([]byte(v["authChallenge"]), &challenge))
	assert.Equal(t, base64.StdEncoding.EncodeToString(dk.EncapsulationKey().Bytes()), init.Data["ek"])
	assert.Equal(t, TokenHash(token), init.Data["token"])
	assert.Equal(t, base64.StdEncoding.EncodeToString(ct), challenge.Data["ct"])

	th := TranscriptHash([]byte(v["authInit"]), []byte(v["authChallenge"]))
	assert.Equal(t, v["transcriptHash"], hex.EncodeToString(th))
	keys, err := SessionKeys(TokenKey(token), shared, th)
	require.NoError(t, err)
	assert.Equal(t, v["kMac"], hex.EncodeToString(keys.MAC))
	assert.Equal(t, v["kD2S"], hex.EncodeToString(keys.D2S))
	assert.Equal(t, v["kS2D"], hex.EncodeToString(keys.S2D))
	assert.Equal(t, v["proof"], base64.StdEncoding.EncodeToString(Proof(keys.MAC, th)))

	send, err := NewCounter(keys.D2S)
	require.NoError(t, err)
	assert.Equal(t, v["firstSealedD2S"], hex.EncodeToString(send.Seal([]byte(v["firstPlaintext"]))))
	recv, err := NewCounter(keys.D2S)
	require.NoError(t, err)
	plain, err := recv.Open(unhex(t, v["firstSealedD2S"]))
	require.NoError(t, err)
	assert.Equal(t, v["firstPlaintext"], string(plain))
}

// A frame opened out of counter order, or tampered with, fails.
func TestCounter_RejectsReplayAndTampering(t *testing.T) {
	key := make([]byte, 32)
	send, _ := NewCounter(key)
	first, second := send.Seal([]byte("one")), send.Seal([]byte("two"))

	recv, _ := NewCounter(key)
	_, err := recv.Open(second)
	assert.Error(t, err, "frame 1 opened as frame 0")

	recv, _ = NewCounter(key)
	tampered := append([]byte{}, first...)
	tampered[0] ^= 1
	_, err = recv.Open(tampered)
	assert.Error(t, err)

	recv, _ = NewCounter(key)
	got, err := recv.Open(first)
	require.NoError(t, err)
	assert.Equal(t, "one", string(got))
	_, err = recv.Open(first)
	assert.Error(t, err, "replayed frame")
}

// token builds a runner token from org digits (1 + index in orgAlphabet,
// 0 to test a malformed one) and a secret, as Station mints it.
func token(digits []int64, secret []byte) string {
	n := new(big.Int)
	for i := len(digits) - 1; i >= 0; i-- {
		n.Mul(n, big.NewInt(38)).Add(n, big.NewInt(digits[i]))
	}
	return TokenPrefix + n.Lsh(n, 256).Or(n, new(big.Int).SetBytes(secret)).Text(62)
}

func orgDigits(org string) []int64 {
	d := make([]int64, len(org))
	for i := range org {
		d[i] = int64(strings.IndexByte(orgAlphabet, org[i]) + 1)
	}
	return d
}

func TestTokenOrg(t *testing.T) {
	secret := bytes.Repeat([]byte{0xff}, 32)
	for _, org := range []string{"a", "org1", "my-company-a1b2", "-0z"} {
		got, ok := TokenOrg(token(orgDigits(org), secret))
		assert.True(t, ok, org)
		assert.Equal(t, org, got)
	}
	// A secret with leading zero bytes keeps the org intact.
	got, ok := TokenOrg(token(orgDigits("acme"), make([]byte, 32)))
	assert.True(t, ok)
	assert.Equal(t, "acme", got)

	for name, tok := range map[string]string{
		"no prefix":      strings.TrimPrefix(token(orgDigits("acme"), secret), TokenPrefix),
		"not base62":     "rwrun_org1.runner1.secret",
		"empty":          TokenPrefix,
		"secret, no org": token(nil, secret),
		"zero org digit": token([]int64{1, 0, 2}, secret),
		"negative":       "rwrun_-1",
	} {
		_, ok := TokenOrg(tok)
		assert.False(t, ok, name)
	}
}
