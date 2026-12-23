// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
)

type conflictChoice int

const (
	// conflictAbort: give up. The error says why, or is nil when the operator quit.
	conflictAbort conflictChoice = iota
	// conflictConnect: attach the TUI to the discovered daemon over its socket.
	conflictConnect
	// conflictStopAndLaunch: stop the discovered daemon, then start one here.
	conflictStopAndLaunch
)

// probeRunwispInstance asks whoever holds host:port for its RunWisp identity. Nil
// for everything else, including a daemon bound beyond loopback (403, paths
// withheld). The short timeout keeps a slow holder from stalling the launcher.
func probeRunwispInstance(host string, port int) *model.InstanceInfo {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	client := apiclient.New(fmt.Sprintf("http://%s:%d", bindHost(host), port), "") //NOSONAR: go:S5332 — plain HTTP is this daemon's own loopback default (see resolveTLS); the identity endpoint is server-gated to loopback callers regardless of scheme
	info, err := client.GetInstanceInfo(ctx)
	if err != nil || info == nil || info.App != server.AppName {
		return nil
	}
	return info
}

func portConflictMessage(host string, port int, bindErr error, info *model.InstanceInfo) error {
	if info == nil {
		return portConflictError(host, port, bindErr)
	}
	return runwispPortConflictError(host, port, info)
}

// resolvePortConflict decides what to do when host:port is taken. info is nil
// when the holder isn't an identifiable RunWisp daemon. That, or a
// non-interactive session, aborts; otherwise the operator chooses.
func resolvePortConflict(f Flags, bindErr error, info *model.InstanceInfo, interactive bool, in io.Reader, out io.Writer) (conflictChoice, error) {
	if info == nil || !interactive {
		return conflictAbort, portConflictMessage(f.Host, f.Port, bindErr, info)
	}

	fmt.Fprintf(out, "A RunWisp daemon (v%s, pid %d) is already running on port %d.\n", info.Version, info.Pid, f.Port)
	fmt.Fprintln(out, "It was started from a different data directory:")
	for _, line := range instanceSummaryLines(info) {
		fmt.Fprintln(out, line)
	}

	reader := bufio.NewReader(in)
	for {
		fmt.Fprint(out, "\nConnect to it, stop it and launch here, or quit? [c/s/q] ")
		answer, err := reader.ReadString('\n')
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "c", "connect":
			return conflictConnect, nil
		case "s", "stop":
			return conflictStopAndLaunch, nil
		case "q", "quit", "":
			return conflictAbort, nil
		default:
			fmt.Fprintln(out, "Please answer c, s, or q.")
		}
		// Treat a closed stdin as "quit" so the prompt can't spin forever.
		if err != nil {
			if errors.Is(err, io.EOF) {
				return conflictAbort, nil
			}
			return conflictAbort, fmt.Errorf("read prompt response: %w", err)
		}
	}
}

// stopDaemonByInstance uses the data dir and socket the daemon itself reports, so
// it hits the right daemon even when --data points elsewhere.
func stopDaemonByInstance(f Flags, info *model.InstanceInfo) error {
	other := f
	other.DataDir = info.DataDir
	other.Socket = info.SocketPath
	return shutdownDaemon(other)
}
