// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package proxycidr validates trusted-proxy CIDRs, for both the [daemon]
// trusted_proxies key and RUNWISP_TRUSTED_PROXIES, so both reject the same
// catch-all ranges.
package proxycidr

import (
	"fmt"
	"net"
	"strings"
)

// Normalize returns the entry as a CIDR (a bare IP gets a host mask), "" for a
// blank one. A range covering the whole address space is an error: any client
// could then spoof X-Forwarded-For and defeat every IP-based check.
func Normalize(raw string) (string, error) {
	cidr := strings.TrimSpace(raw)
	if cidr == "" {
		return "", nil
	}
	if !strings.Contains(cidr, "/") {
		if strings.Contains(cidr, ":") {
			cidr += "/128"
		} else {
			cidr += "/32"
		}
	}
	_, ipNet, err := net.ParseCIDR(cidr)
	if err != nil {
		return "", fmt.Errorf("invalid CIDR %q: %w", cidr, err)
	}
	ones, bits := ipNet.Mask.Size()
	if ones == 0 && bits != 0 {
		return "", fmt.Errorf("%q trusts the entire address space, which defeats spoofing protection", cidr)
	}
	// net.IPNet.Contains compares an IPv4-mapped network (::ffff:0:0/96) by its
	// last 4 mask bytes, so a /96 or shorter covers every IPv4 address even though
	// ones != 0.
	if bits == 8*net.IPv6len && ipNet.IP.To4() != nil && ones <= 96 {
		return "", fmt.Errorf("%q trusts the entire address space, which defeats spoofing protection", cidr)
	}
	return cidr, nil
}
