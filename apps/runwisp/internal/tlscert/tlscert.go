// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package tlscert generates and persists the daemon's self-signed TLS certificate,
// which works offline where ACME doesn't. The remote CLI pins its SHA-256
// fingerprint on first use and the operator verifies it from the startup banner.
package tlscert

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/datadir"
)

const (
	// Long, because rotating means a new browser warning and every pinned client
	// re-pinning. A cert pinned by fingerprint has no revocation risk.
	certValidity = 10 * 365 * 24 * time.Hour

	// renewBefore regenerates a cert this close to expiry, before clients start
	// rejecting it.
	renewBefore = 30 * 24 * time.Hour

	certFileName = "cert.pem"
	keyFileName  = "key.pem"
	tlsDirName   = "tls"
)

// EnsureSelfSigned returns a usable cert/key pair under dataDir/tls. It generates
// one if it is missing, near expiry, or doesn't cover every host in hosts (see
// DefaultHosts). The files are 0600 inside a 0700 directory.
func EnsureSelfSigned(dataDir string, hosts []string) (certPath, keyPath string, err error) {
	return ensureSelfSigned(dataDir, hosts, time.Now())
}

func ensureSelfSigned(dataDir string, hosts []string, now time.Time) (certPath, keyPath string, err error) {
	dir := filepath.Join(dataDir, tlsDirName)
	certPath = filepath.Join(dir, certFileName)
	keyPath = filepath.Join(dir, keyFileName)

	if usableCert(certPath, keyPath, hosts, now) {
		return certPath, keyPath, nil
	}

	certPEM, keyPEM, err := generate(hosts, now)
	if err != nil {
		return "", "", err
	}
	if err := datadir.EnsureDir(dir); err != nil {
		return "", "", fmt.Errorf("create tls dir: %w", err)
	}
	if err := datadir.WriteSecretFile(certPath, certPEM); err != nil {
		return "", "", fmt.Errorf("write cert: %w", err)
	}
	if err := datadir.WriteSecretFile(keyPath, keyPEM); err != nil {
		return "", "", fmt.Errorf("write key: %w", err)
	}
	return certPath, keyPath, nil
}

// usableCert reports whether the pair on disk can be reused. On any failure it is
// regenerated, which is safe because the daemon owns both files.
//
// The two files are written separately, so a crash in between can leave a new cert
// with an old key. Loading them as a pair catches that.
func usableCert(certPath, keyPath string, hosts []string, now time.Time) bool {
	if _, err := os.Stat(keyPath); err != nil {
		return false
	}
	leaf, err := loadLeaf(certPath)
	if err != nil {
		return false
	}
	if now.Before(leaf.NotBefore) || now.Add(renewBefore).After(leaf.NotAfter) {
		return false
	}
	if !coversHosts(leaf, hosts) {
		return false
	}
	_, err = tls.LoadX509KeyPair(certPath, keyPath)
	return err == nil
}

// coversHosts reports whether leaf's SANs include every host, so a new --host forces
// a new cert.
func coversHosts(leaf *x509.Certificate, hosts []string) bool {
	for _, h := range hosts {
		if h == "" {
			continue
		}
		if err := leaf.VerifyHostname(h); err != nil {
			return false
		}
	}
	return true
}

// generate mints a self-signed ECDSA P-256 cert and key for hosts, as PEM.
func generate(hosts []string, now time.Time) (certPEM, keyPEM []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("generate key: %w", err)
	}

	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, nil, fmt.Errorf("generate serial: %w", err)
	}

	dnsNames, ipAddrs := classifyHosts(hosts)
	tmpl := x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "RunWisp self-signed"},
		NotBefore:             now.Add(-time.Hour), // tolerate minor clock skew on clients
		NotAfter:              now.Add(certValidity),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              dnsNames,
		IPAddresses:           ipAddrs,
	}

	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, fmt.Errorf("create certificate: %w", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal key: %w", err)
	}

	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return certPEM, keyPEM, nil
}

// classifyHosts splits hosts into DNS names and IP addresses, dropping empties and
// duplicates and keeping the order.
func classifyHosts(hosts []string) (dnsNames []string, ipAddrs []net.IP) {
	seen := make(map[string]struct{}, len(hosts))
	for _, h := range hosts {
		if h == "" {
			continue
		}
		if _, dup := seen[h]; dup {
			continue
		}
		seen[h] = struct{}{}
		if ip := net.ParseIP(h); ip != nil {
			ipAddrs = append(ipAddrs, ip)
		} else {
			dnsNames = append(dnsNames, h)
		}
	}
	return dnsNames, ipAddrs
}

// DefaultHosts is the SAN set for a daemon binding to bindHost: that address, the
// loopback aliases and the machine's hostname.
func DefaultHosts(bindHost string) []string {
	hosts := []string{bindHost, "127.0.0.1", "::1", "localhost"}
	if hn, err := os.Hostname(); err == nil && hn != "" {
		hosts = append(hosts, hn)
	}
	return hosts
}

// Fingerprint returns the certificate's SHA-256 over its DER bytes as lower-case
// hex. This is the value the remote CLI pins.
func Fingerprint(certPath string) (string, error) {
	leaf, err := loadLeaf(certPath)
	if err != nil {
		return "", err
	}
	return FingerprintDER(leaf.Raw), nil
}

// FingerprintDER is Fingerprint for a certificate's raw DER bytes, as taken from a
// live connection.
func FingerprintDER(der []byte) string {
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}

func loadLeaf(certPath string) (*x509.Certificate, error) {
	data, err := os.ReadFile(certPath)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("no certificate found in %s", certPath)
	}
	return x509.ParseCertificate(block.Bytes)
}
