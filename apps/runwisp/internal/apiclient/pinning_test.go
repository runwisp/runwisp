// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package apiclient

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/runwisp/runwisp/apps/runwisp/internal/tlscert"
)

type fakeStore struct{ m map[string]string }

func newFakeStore() *fakeStore { return &fakeStore{m: map[string]string{}} }

func (f *fakeStore) Load(k string) (string, bool) { v, ok := f.m[k]; return v, ok }
func (f *fakeStore) Store(k, v string)            { f.m[k] = v }

func TestNewPinned_RecordsPinOnFirstUse(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	store := newFakeStore()
	c := NewPinned(srv.URL, "", store)
	if err := c.HealthCheck(t.Context()); err != nil {
		t.Fatalf("first connect should succeed (TOFU): %v", err)
	}

	want := tlscert.FingerprintDER(srv.Certificate().Raw)
	if got, ok := store.Load(NormalizeBaseURL(srv.URL)); !ok || got != want {
		t.Fatalf("pin not recorded: got %q ok=%v, want %q", got, ok, want)
	}

	// A second connection with the same cert still succeeds.
	if err := c.HealthCheck(t.Context()); err != nil {
		t.Fatalf("matching pin should still connect: %v", err)
	}
}

// A daemon whose cert chains to a trusted CA (e.g. behind a Let's Encrypt
// proxy) is verified the normal way, so a renewed cert keeps working, and the
// host is remembered as CA-verified: an untrusted cert presented later (a MITM
// with a self-signed cert) is refused instead of silently trusted.
func TestVerifyPin_CAValidHostRefusesUntrustedCertLater(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer srv.Close()
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	store := newFakeStore()
	cs := tls.ConnectionState{ServerName: "example.com", PeerCertificates: []*x509.Certificate{srv.Certificate()}}

	if err := verifyPin(store, "k", cs, roots); err != nil {
		t.Fatalf("CA-valid cert rejected: %v", err)
	}
	if err := verifyPin(store, "k", cs, roots); err != nil {
		t.Fatalf("CA-valid cert rejected on reconnect: %v", err)
	}

	// The same cert for a name it doesn't cover is no longer CA-valid: what a
	// MITM's cert looks like. It must not be accepted.
	cs.ServerName = "other.invalid"
	var mismatch *CertPinMismatchError
	if err := verifyPin(store, "k", cs, roots); !errors.As(err, &mismatch) {
		t.Fatalf("untrusted cert for a CA-verified host: got %v, want *CertPinMismatchError", err)
	}
}

// Without a CA-valid chain (the daemon's own self-signed cert), the first cert
// seen is pinned.
func TestVerifyPin_UntrustedCertIsPinnedOnFirstUse(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer srv.Close()
	store := newFakeStore()
	cs := tls.ConnectionState{ServerName: "example.com", PeerCertificates: []*x509.Certificate{srv.Certificate()}}
	if err := verifyPin(store, "k", cs, x509.NewCertPool()); err != nil {
		t.Fatalf("TOFU rejected: %v", err)
	}
	if got, _ := store.Load("k"); got != tlscert.FingerprintDER(srv.Certificate().Raw) {
		t.Fatalf("pin = %q, want the cert fingerprint", got)
	}
}

func TestNewPinned_RejectsChangedCert(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	// Pre-seed a pin for this URL that doesn't match the server's actual cert,
	// simulating a cert that changed since first connect.
	store := &fakeStore{m: map[string]string{NormalizeBaseURL(srv.URL): "00deadbeef"}}
	c := NewPinned(srv.URL, "", store)

	err := c.HealthCheck(t.Context())
	if err == nil {
		t.Fatal("expected a pin mismatch error, got nil")
	}
	var mismatch *CertPinMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("expected *CertPinMismatchError, got %T: %v", err, err)
	}
	if mismatch.Pinned != "00deadbeef" {
		t.Fatalf("mismatch.Pinned = %q, want the pre-seeded pin", mismatch.Pinned)
	}
}
