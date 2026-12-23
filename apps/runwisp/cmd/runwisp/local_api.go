// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/runwisp/runwisp/apps/runwisp/internal/datadir"
)

// appDataDirCandidates are the data dirs the SDK adapters pick for a framework
// app (Laravel, Symfony, CodeIgniter), relative to the app root.
var appDataDirCandidates = []string{"storage/runwisp", "var/runwisp", "writable/runwisp"}

// daemonSocketPath is where a daemon binds its control socket. Only `runwisp
// daemon` uses it; clients go through localAPISocketPath, which may look
// elsewhere.
func daemonSocketPath(f Flags) string {
	if f.Socket != "" {
		return f.Socket
	}
	return datadir.SocketPath(f.DataDir)
}

// localAPISocketPath is the control socket every client subcommand connects to.
func localAPISocketPath(f Flags) string {
	if f.Socket != "" {
		return f.Socket
	}
	return datadir.SocketPath(clientDataDir(f))
}

// clientDataDir is f.DataDir, unless none was named and the default holds no
// socket: then it is the first conventional app data dir that does, so `runwisp
// status` works from an SDK app's root.
func clientDataDir(f Flags) string {
	if os.Getenv("RUNWISP_DATA") != "" || f.DataDir != defaultDataDir(os.Geteuid(), "") {
		return f.DataDir
	}
	return findAppDataDir(f.DataDir, appDataDirCandidates)
}

// findAppDataDir falls back to def. A socket hidden in another user's private
// data dir counts as found: connecting there says whose daemon it is, where def
// would only say no daemon runs.
func findAppDataDir(def string, candidates []string) string {
	for _, dir := range append([]string{def}, candidates...) {
		if _, err := os.Stat(datadir.SocketPath(dir)); err == nil || errors.Is(err, fs.ErrPermission) {
			return dir
		}
	}
	return def
}

// otherUserDaemonError is non-nil when the data dir is another user's. Its PID
// file can't be looked at, so the lock check would say "no daemon" and starting
// one here could make a second.
func otherUserDaemonError(f Flags) error {
	dir := clientDataDir(f)
	if _, err := os.Stat(datadir.PidFilePath(dir)); !errors.Is(err, fs.ErrPermission) {
		return nil
	}
	return &userFacingError{
		title:   fmt.Sprintf("cannot open the data dir %s", dir),
		details: "The daemon may be running, but " + otherUserHint(socketOwner(datadir.SocketPath(dir)), os.Args[1:]) + ".",
	}
}
