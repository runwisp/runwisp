// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package netguard

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckAddresses(t *testing.T) {
	tests := []struct {
		name    string
		host    string
		ip      string
		wantErr string // substring; "" means no error
	}{
		{"invalid IP", "example.com", "not-an-ip", "failed to parse IP"},
		{"loopback IPv4", "localhost", "127.0.0.1", "blocked"},
		{"loopback IPv6", "localhost", "::1", "blocked"},
		{"RFC1918 192.168", "internal", "192.168.1.1", "blocked"},
		{"RFC1918 10.0", "internal", "10.0.0.1", "blocked"},
		{"RFC1918 172.16", "internal", "172.16.0.1", "blocked"},
		{"link-local IPv4", "169.254.1.1", "169.254.1.1", "blocked"},
		{"link-local IPv6", "fe80::1", "fe80::1", "blocked"},
		{"unspecified", "any", "0.0.0.0", "blocked"},
		// ::ffff:127.0.0.1 normalizes to 127.0.0.1 via To4(); must be blocked.
		{"IPv6-mapped loopback", "localhost", "::ffff:127.0.0.1", "blocked"},
		// Cloud metadata endpoints, now covered by netguard's CGNAT / IETF
		// special-use prefixes (100.64.0.0/10, 192.0.0.0/24).
		{"Alibaba metadata", "metadata", "100.100.100.200", "blocked"},
		{"Oracle Cloud metadata", "metadata", "192.0.0.192", "blocked"},
		// Additional special-use ranges netguard now rejects.
		{"CGNAT shared", "cgnat", "100.64.0.1", "blocked"},
		{"TEST-NET-1 doc", "doc", "192.0.2.1", "blocked"},
		{"benchmarking", "bench", "198.18.0.1", "blocked"},
		{"multicast", "mcast", "224.0.0.1", "blocked"},
		{"reserved future", "reserved", "240.0.0.1", "blocked"},
		{"public IPv4", "dns.google", "8.8.8.8", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckAddresses(tt.host, []string{tt.ip}, false)
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestCheckAddresses_OnePrivateAddressRejectsTheHost(t *testing.T) {
	require.ErrorContains(t, CheckAddresses("mixed", []string{"8.8.8.8", "10.0.0.1"}, false), "blocked")
}

func TestCheckAddresses_TrustedHost(t *testing.T) {
	require.NoError(t, CheckAddresses("station", []string{"10.0.0.1"}, true))
	require.ErrorContains(t, CheckAddresses("station", []string{"not-an-ip"}, true), "parse")
}

func TestDialContext_RejectsMalformedAddr(t *testing.T) {
	d := DialContext("")
	_, err := d(context.Background(), "tcp", "no-colon-no-port")
	require.Error(t, err)
}

func TestDialContext_RejectsPrivateIP(t *testing.T) {
	// Localhost resolves to a loopback address; CheckAddresses must block it.
	d := DialContext("")
	_, err := d(context.Background(), "tcp", "127.0.0.1:1")
	require.ErrorContains(t, err, "blocked")
}

func TestDialContext_DnsFailureBubblesUp(t *testing.T) {
	d := DialContext("")
	// `.invalid` is reserved by RFC 2606 to always fail resolution.
	_, err := d(context.Background(), "tcp", "nonexistent.invalid:80")
	require.ErrorContains(t, err, "resolve host")
}

func TestDialAny_FallsBackWhenFirstAddressUnreachable(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	var tried []string
	dial := func(_ context.Context, _, addr string) (net.Conn, error) {
		tried = append(tried, addr)
		if addr == "[2001:db8::1]:443" {
			return nil, errors.New("network unreachable")
		}
		return client, nil
	}
	conn, err := dialAny(context.Background(), dial, "tcp", []string{"2001:db8::1", "93.184.216.34"}, "443")
	require.NoError(t, err)
	assert.Same(t, client, conn)
	assert.Equal(t, []string{"[2001:db8::1]:443", "93.184.216.34:443"}, tried)
}

func TestDialAny_AllFailReturnsError(t *testing.T) {
	dial := func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("refused") }
	_, err := dialAny(context.Background(), dial, "tcp", []string{"93.184.216.34", "93.184.216.35"}, "80")
	require.ErrorContains(t, err, "refused")
}
