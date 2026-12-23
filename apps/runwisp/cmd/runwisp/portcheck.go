// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"fmt"
	"net"
)

// probePortAvailable returns nil when host:port can be bound right now, else the
// bind error.
func probePortAvailable(host string, port int) error {
	ln, err := net.Listen("tcp", fmt.Sprintf("%s:%d", bindHost(host), port))
	if err != nil {
		return err
	}
	return ln.Close()
}

func freePort(host string) (int, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort(bindHost(host), "0"))
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// bindHost fills in the loopback address RunWisp binds by default.
func bindHost(host string) string {
	if host == "" {
		return "127.0.0.1"
	}
	return host
}

// portConflictError is for a port held by something other than a RunWisp daemon.
func portConflictError(host string, port int, cause error) error {
	return &userFacingError{
		title: fmt.Sprintf("port %d on %s is already in use by another process (%v)", port, bindHost(host), cause),
		details: "RunWisp could not start because something else is already listening on this port.\n" +
			"The process there did not respond to the RunWisp health check, so it does not appear to be a RunWisp daemon.\n\n" +
			"To resolve this you can:\n" +
			fmt.Sprintf("  - Stop the other process and try again\n"+
				"  - Run RunWisp on a different port:  runwisp --port <PORT>\n"+
				"  - Identify the culprit with:        ss -ltnp 'sport = :%d'   (or 'lsof -iTCP:%d -sTCP:LISTEN')",
				port, port),
	}
}
