// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

type dialFunc = func(ctx context.Context, network, addr string) (net.Conn, error)

// DialContext returns a dialer that connects only if every address the host
// resolves to is public. It dials the checked IPs, never the name again, so a
// DNS answer that changes in between can't slip an internal address through.
// trustedHost ("host:port", or "" for none) may resolve to any address.
func DialContext(trustedHost string) dialFunc {
	base := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		ips, err := net.DefaultResolver.LookupHost(ctx, host)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve host %q: %w", host, err)
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("no addresses found for host %q", host)
		}
		trusted := trustedHost != "" && strings.EqualFold(net.JoinHostPort(host, port), trustedHost)
		if err := CheckAddresses(host, ips, trusted); err != nil {
			return nil, err
		}
		return dialAny(ctx, base.DialContext, network, ips, port)
	}
}

// CheckAddresses rejects host if any of its resolved ips is not a public
// address. A trusted host skips that check, but its addresses must still parse.
func CheckAddresses(host string, ips []string, trusted bool) error {
	for _, ipStr := range ips {
		ip := net.ParseIP(ipStr)
		if ip == nil {
			return fmt.Errorf("failed to parse IP %q for host %s", ipStr, host)
		}
		if trusted {
			continue
		}
		if err := RejectNonPublicIP(ip); err != nil {
			return fmt.Errorf("requests to %s (non-public address %s) are blocked: %w", host, ipStr, err)
		}
	}
	return nil
}

// dialAny tries each validated IP in order and returns the first connection, so
// a multi-record host whose first address is unreachable (a down server, a
// broken IPv6 route) still connects through a later one like a plain net.Dial.
func dialAny(ctx context.Context, dial dialFunc, network string, ips []string, port string) (net.Conn, error) {
	var errs []error
	for _, ip := range ips {
		conn, err := dial(ctx, network, net.JoinHostPort(ip, port))
		if err == nil {
			return conn, nil
		}
		errs = append(errs, err)
		if ctx.Err() != nil {
			break
		}
	}
	return nil, errors.Join(errs...)
}
