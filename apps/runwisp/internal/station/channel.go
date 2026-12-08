// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

// The v1 authentication handshake and the encrypted channel after it (spec:
// Authentication). The runner token is a pre-shared secret that never crosses
// the wire, so a forged TLS certificate can neither read the token nor speak
// for the station.

import (
	"context"
	"crypto/mlkem"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/coder/websocket"
	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/station/psk"
)

const (
	typeAuthInit      = "auth:init"
	typeAuthChallenge = "auth:challenge"
	typeAuthProof     = "auth:proof"

	// maxAuthFrameBytes caps each authentication frame.
	maxAuthFrameBytes = 4 << 10
	authNonceBytes    = 32
)

// errMalformedToken is a token without the rwrun_<org>.<runner>.<secret>
// shape. It never authenticates, so the integration stops.
var errMalformedToken = errors.New("RUNWISP_STATION_TOKEN is not a runner token (rwrun_<org>.<runner>.<secret>); copy it from the runner's page in Station")

// channel is an authenticated connection: every frame is encrypted.
type channel struct {
	conn *websocket.Conn
	// writeMu keeps the send counter and the socket's frame order the same:
	// a nonce used twice, or frames sent out of counter order, would break
	// the channel. A one-slot channel rather than a mutex, so a writer
	// waiting on it (the shutdown goodbye) gives up with its context.
	writeMu chan struct{}
	send    *psk.Counter
	// recv is used by one reader at a time: the handshake, then readLoop.
	recv *psk.Counter
}

// errPlaintext is a text frame after authentication. It can only be an
// unauthenticated goodbye.
type errPlaintext struct{ payload []byte }

func (e *errPlaintext) Error() string { return "unencrypted frame after authentication" }

func (c *channel) Write(ctx context.Context, plaintext []byte) error {
	select {
	case c.writeMu <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-c.writeMu }()
	return c.conn.Write(ctx, websocket.MessageBinary, c.send.Seal(plaintext))
}

func (c *channel) Read(ctx context.Context) ([]byte, error) {
	typ, data, err := c.conn.Read(ctx)
	if err != nil {
		return nil, err
	}
	if typ != websocket.MessageBinary {
		return nil, &errPlaintext{payload: data}
	}
	plaintext, err := c.recv.Open(data)
	if err != nil {
		return nil, errors.New("a frame failed to decrypt")
	}
	return plaintext, nil
}

func (c *channel) Close(code websocket.StatusCode, reason string) error {
	return c.conn.Close(code, reason)
}

// unverifiedGoodbye turns a goodbye nobody authenticated into one the daemon
// retries with its own backoff, whatever it asked: anyone on the path could
// have sent it.
func unverifiedGoodbye(payload []byte) error {
	var env protocol.Envelope
	if json.Unmarshal(payload, &env) != nil || env.Type != typeGoodbye {
		return errors.New("unexpected unencrypted frame from the station")
	}
	g, err := decodeData[protocol.Goodbye](env)
	if err != nil {
		return err
	}
	g.Retry, g.RetryAfterMs, g.RetrySpread = true, 0, false
	return &goodbyeError{g}
}

// authenticate runs the three authentication frames on conn and returns the
// encrypted channel. The station's first encrypted frame is what proves it
// holds the token key; the caller reads it through the channel.
func authenticate(ctx context.Context, conn *websocket.Conn, token string) (*channel, error) {
	org, ok := psk.TokenOrg(token)
	if !ok {
		return nil, errMalformedToken
	}
	dk, err := mlkem.GenerateKey768()
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, authNonceBytes)
	_, _ = rand.Read(nonce)
	f1, err := encodeFrame(protocol.Envelope{Type: typeAuthInit}, protocol.AuthInit{
		Org:   org,
		Token: psk.TokenHash(token),
		Nonce: base64.StdEncoding.EncodeToString(nonce),
		Ek:    base64.StdEncoding.EncodeToString(dk.EncapsulationKey().Bytes()),
	})
	if err != nil {
		return nil, err
	}
	if err := conn.Write(ctx, websocket.MessageText, f1); err != nil {
		return nil, fmt.Errorf("send auth:init: %w", err)
	}
	challenge, f2, err := readChallenge(ctx, conn)
	if err != nil {
		return nil, err
	}
	ct, err := base64.StdEncoding.DecodeString(challenge.Ct)
	if err != nil {
		return nil, fmt.Errorf("malformed auth:challenge: %w", err)
	}
	shared, err := dk.Decapsulate(ct)
	if err != nil {
		return nil, fmt.Errorf("malformed auth:challenge: %w", err)
	}
	th := psk.TranscriptHash(f1, f2)
	keys, err := psk.SessionKeys(psk.TokenKey(token), shared, th)
	if err != nil {
		return nil, err
	}
	f3, err := encodeFrame(protocol.Envelope{Type: typeAuthProof}, protocol.AuthProof{
		Mac: base64.StdEncoding.EncodeToString(psk.Proof(keys.MAC, th)),
	})
	if err != nil {
		return nil, err
	}
	if err := conn.Write(ctx, websocket.MessageText, f3); err != nil {
		return nil, fmt.Errorf("send auth:proof: %w", err)
	}
	send, err := psk.NewCounter(keys.D2S)
	if err != nil {
		return nil, err
	}
	recv, err := psk.NewCounter(keys.S2D)
	if err != nil {
		return nil, err
	}
	return &channel{conn: conn, writeMu: make(chan struct{}, 1), send: send, recv: recv}, nil
}

// readChallenge reads auth:challenge and returns it with its exact bytes,
// which the transcript covers.
func readChallenge(ctx context.Context, conn *websocket.Conn) (protocol.AuthChallenge, []byte, error) {
	typ, raw, err := conn.Read(ctx)
	if err != nil {
		return protocol.AuthChallenge{}, nil, fmt.Errorf("wait for auth:challenge: %w", err)
	}
	if typ != websocket.MessageText {
		return protocol.AuthChallenge{}, nil, errors.New("expected auth:challenge, got a binary frame")
	}
	var env protocol.Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return protocol.AuthChallenge{}, nil, fmt.Errorf("malformed frame before auth:challenge: %w", err)
	}
	switch env.Type {
	case typeAuthChallenge:
		challenge, err := decodeData[protocol.AuthChallenge](env)
		return challenge, raw, err
	case typeGoodbye:
		return protocol.AuthChallenge{}, nil, unverifiedGoodbye(raw)
	}
	return protocol.AuthChallenge{}, nil, fmt.Errorf("expected auth:challenge, got %q", env.Type)
}
