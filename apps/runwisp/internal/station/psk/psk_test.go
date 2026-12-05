// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package psk

import (
	"crypto/mlkem"
	"crypto/mlkem/mlkemtest"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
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

func TestTokenOrg(t *testing.T) {
	for token, want := range map[string]bool{
		"rwrun_o.r.s":       true,
		"rwrun_abc":         false, // minted before the handshake
		"rwrun_o.r.":        false,
		"rwrun_o.r.s.extra": false,
		"other_o.r.s":       false,
	} {
		_, ok := TokenOrg(token)
		assert.Equal(t, want, ok, token)
	}
}
