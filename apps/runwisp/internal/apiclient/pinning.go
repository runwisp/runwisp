// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package apiclient

import (
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"

	"github.com/runwisp/runwisp/apps/runwisp/internal/tlscert"
)

// CertPinStore persists trust-on-first-use certificate pins by daemon base URL.
type CertPinStore interface {
	// Load returns the pinned SHA-256 (hex, or CAVerifiedPin), or ok=false for a
	// daemon not seen before.
	Load(key string) (fingerprint string, ok bool)
	Store(key, fingerprint string)
}

// CertPinMismatchError reports a certificate that differs from the one pinned,
// or an untrusted one for a host that used to present a CA-valid one. It is
// fatal on purpose: the cert was regenerated (the operator clears the pin) or
// the connection is being intercepted.
type CertPinMismatchError struct {
	Host   string
	Pinned string // a SHA-256 fingerprint, or CAVerifiedPin
	Got    string
}

func (e *CertPinMismatchError) Error() string {
	if e.Pinned == CAVerifiedPin {
		return fmt.Sprintf("TLS certificate for %s is no longer signed by a trusted CA: server presented sha256:%s", e.Host, e.Got)
	}
	return fmt.Sprintf("TLS certificate for %s changed: pinned sha256:%s but server presented sha256:%s", e.Host, e.Pinned, e.Got)
}

// CAVerifiedPin is stored in place of a fingerprint for a host whose cert
// chained to a trusted CA, so a later untrusted cert for it is refused.
const CAVerifiedPin = "ca-verified"

// pinningTransport is the default transport with verifyPin as its certificate
// check. InsecureSkipVerify only turns off the stdlib's CA check, which would
// refuse a self-signed daemon; VerifyConnection takes its place.
func pinningTransport(baseURL string, pins CertPinStore) http.RoundTripper {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		base = &http.Transport{}
	}
	tr := base.Clone()
	tr.TLSClientConfig = &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true, //nolint:gosec // not insecure: VerifyConnection checks the CA chain and falls back to pinning the leaf cert by SHA-256 (TOFU) for a self-signed daemon cert
		VerifyConnection: func(cs tls.ConnectionState) error {
			return verifyPin(pins, baseURL, cs, nil)
		},
	}
	return tr
}

// verifyPin trusts a cert that chains to a CA in roots (nil = system roots) and
// remembers the host as CA-verified. Otherwise the first cert seen is recorded,
// later ones must match it, and a CA-verified host must stay CA-valid.
func verifyPin(pins CertPinStore, key string, cs tls.ConnectionState, roots *x509.CertPool) error {
	if len(cs.PeerCertificates) == 0 {
		return errors.New("tls: server presented no certificate")
	}
	if caValid(cs, roots) {
		if pinned, ok := pins.Load(key); !ok || pinned != CAVerifiedPin {
			pins.Store(key, CAVerifiedPin)
		}
		return nil
	}
	got := tlscert.FingerprintDER(cs.PeerCertificates[0].Raw)
	if pinned, ok := pins.Load(key); ok {
		if subtle.ConstantTimeCompare([]byte(pinned), []byte(got)) != 1 {
			return &CertPinMismatchError{Host: key, Pinned: pinned, Got: got}
		}
		return nil
	}
	pins.Store(key, got)
	return nil
}

// caValid is the check InsecureSkipVerify turned off.
func caValid(cs tls.ConnectionState, roots *x509.CertPool) bool {
	inter := x509.NewCertPool()
	for _, c := range cs.PeerCertificates[1:] {
		inter.AddCert(c)
	}
	_, err := cs.PeerCertificates[0].Verify(x509.VerifyOptions{DNSName: cs.ServerName, Roots: roots, Intermediates: inter})
	return err == nil
}
