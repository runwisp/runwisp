// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"fmt"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/netguard"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tlscert"
)

// tlsSetup is the resolved transport of the main listener. The cert and key paths
// are empty for plain HTTP. The fingerprint is what the operator verifies and the
// remote CLI pins.
type tlsSetup struct {
	CertPath    string
	KeyPath     string
	Scheme      string // "http" or "https"
	Fingerprint string // cert SHA-256 (hex); empty for plain HTTP
	Generated   bool   // true when auto self-signed, false when operator-provided
}

// resolveTLS decides how the main listener serves:
//   - tls_cert and tls_key set: HTTPS with those files
//   - tls = "off" (the default): plain HTTP
//   - tls = "auto", non-loopback bind: self-signed HTTPS
//   - tls = "auto", loopback bind: plain HTTP
//
// It runs before the server is built, so a cert failure aborts startup instead of
// falling back to cleartext on an exposed bind.
func resolveTLS(f Flags, d config.Daemon) (tlsSetup, error) {
	if f.NoHTTP || tlsScheme(d, f.Host) == "http" {
		return tlsSetup{Scheme: "http"}, nil
	}

	if d.TLSCert != "" && d.TLSKey != "" {
		fp, err := tlscert.Fingerprint(d.TLSCert)
		if err != nil {
			return tlsSetup{}, fmt.Errorf("read tls_cert fingerprint: %w", err)
		}
		return tlsSetup{CertPath: d.TLSCert, KeyPath: d.TLSKey, Scheme: "https", Fingerprint: fp}, nil
	}

	certPath, keyPath, err := tlscert.EnsureSelfSigned(f.DataDir, tlscert.DefaultHosts(f.Host))
	if err != nil {
		return tlsSetup{}, fmt.Errorf("generate self-signed certificate: %w", err)
	}
	fp, err := tlscert.Fingerprint(certPath)
	if err != nil {
		return tlsSetup{}, fmt.Errorf("read generated cert fingerprint: %w", err)
	}
	return tlsSetup{CertPath: certPath, KeyPath: keyPath, Scheme: "https", Fingerprint: fp, Generated: true}, nil
}

// tlsScheme is the URL scheme for a config and bind host, without generating a
// certificate.
func tlsScheme(d config.Daemon, host string) string {
	if d.TLSCert != "" && d.TLSKey != "" {
		return "https"
	}
	if d.TLS == config.TLSModeOff {
		return "http"
	}
	if isNonLoopbackBind(host) {
		return "https"
	}
	return "http"
}

// isNonLoopbackBind is the one definition of an exposed bind. An empty host binds
// every interface, so it counts.
func isNonLoopbackBind(host string) bool {
	return !netguard.IsLoopbackHost(host)
}
