// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package netguard is the one SSRF gate for outbound requests made on behalf of
// an untrusted peer: HTTP tasks and Station log uploads. Only publicly routable
// unicast addresses pass; loopback, private, link-local, CGNAT, multicast and
// all other special-use ranges are rejected.
package netguard

import (
	"errors"
	"fmt"
	"net"
)

// deniedCIDRs are the IANA special-purpose prefixes. They include the metadata
// endpoints 100.100.100.200 and 192.0.0.192. IPv4-mapped IPv6 is normalized
// first, so the v4 rows cover ::ffff:a.b.c.d too.
var deniedCIDRs = mustParseCIDRs(
	"0.0.0.0/8",       // "this host on this network" (RFC 1122)
	"10.0.0.0/8",      // private (RFC 1918) //NOSONAR: go:S1313 — deniedCIDRs is a deliberate SSRF denylist, see doc above
	"100.64.0.0/10",   // CGNAT / shared address space (RFC 6598) — incl. Alibaba metadata 100.100.100.200 //NOSONAR: go:S1313 — deniedCIDRs is a deliberate SSRF denylist, see doc above
	"127.0.0.0/8",     // loopback
	"169.254.0.0/16",  // link-local — incl. cloud metadata 169.254.169.254 //NOSONAR: go:S1313 — deniedCIDRs is a deliberate SSRF denylist, see doc above
	"172.16.0.0/12",   // private (RFC 1918) //NOSONAR: go:S1313 — deniedCIDRs is a deliberate SSRF denylist, see doc above
	"192.0.0.0/24",    // IETF protocol assignments — incl. OCI metadata 192.0.0.192 //NOSONAR: go:S1313 — deniedCIDRs is a deliberate SSRF denylist, see doc above
	"192.0.2.0/24",    // documentation TEST-NET-1
	"192.88.99.0/24",  // 6to4 relay anycast (deprecated) //NOSONAR: go:S1313 — deniedCIDRs is a deliberate SSRF denylist, see doc above
	"192.168.0.0/16",  // private (RFC 1918) //NOSONAR: go:S1313 — deniedCIDRs is a deliberate SSRF denylist, see doc above
	"198.18.0.0/15",   // benchmarking (RFC 2544) //NOSONAR: go:S1313 — deniedCIDRs is a deliberate SSRF denylist, see doc above
	"198.51.100.0/24", // documentation TEST-NET-2
	"203.0.113.0/24",  // documentation TEST-NET-3
	"224.0.0.0/4",     // multicast //NOSONAR: go:S1313 — deniedCIDRs is a deliberate SSRF denylist, see doc above
	"240.0.0.0/4",     // reserved for future use (incl. 255.255.255.255 broadcast) //NOSONAR: go:S1313 — deniedCIDRs is a deliberate SSRF denylist, see doc above
	"::/128",          // unspecified
	"::1/128",         // loopback
	"::/96",           // deprecated IPv4-compatible addresses; do not let them bypass IPv4 range checks
	"64:ff9b::/96",    // NAT64 well-known prefix
	"64:ff9b:1::/48",  // NAT64 local-use
	"100::/64",        // discard-only
	"2001::/23",       // IETF protocol assignments (incl. Teredo 2001::/32)
	"2001:db8::/32",   // documentation
	"2002::/16",       // 6to4
	"fc00::/7",        // unique-local (ULA)
	"fe80::/10",       // link-local unicast
	"ff00::/8",        // multicast
)

// RejectNonPublicIP returns an error unless ip is a publicly routable unicast
// address. Every SSRF-sensitive dialer must call it on each resolved IP before
// connecting.
func RejectNonPublicIP(ip net.IP) error {
	if ip == nil {
		return errors.New("nil IP")
	}
	// IPv4-mapped IPv6 must match the v4 prefixes.
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	for _, block := range deniedCIDRs {
		if block.Contains(ip) {
			return fmt.Errorf("address %s is in blocked range %s", ip, block)
		}
	}
	// A second check, in case a prefix is missing above.
	if !ip.IsGlobalUnicast() {
		return fmt.Errorf("address %s is not global unicast", ip)
	}
	return nil
}

func mustParseCIDRs(cidrs ...string) []*net.IPNet {
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			panic("netguard: bad CIDR " + c + ": " + err.Error())
		}
		out = append(out, n)
	}
	return out
}

// IsLoopbackHost reports whether host is "localhost" or a loopback IP. "" is
// not: as a bind address it means every interface, so a caller that takes it as
// a default must handle it itself.
func IsLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
