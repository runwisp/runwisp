// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package model

import (
	"path/filepath"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
)

const DefaultShell = "/bin/sh"

// posixShells are the interpreters known to take `-e` as errexit. `shell` may be
// any absolute path, and others would fail or, worse, silently succeed:
// `perl -e -c <script>` exits 0 having run nothing.
var posixShells = map[string]struct{}{
	"sh": {}, "bash": {}, "dash": {}, "ash": {}, "busybox": {},
	"ksh": {}, "ksh93": {}, "mksh": {}, "lksh": {}, "pdksh": {},
	"oksh": {}, "loksh": {}, "zsh": {}, "yash": {},
}

// ShellSupportsErrexit matches the basename exactly. Guessing at version suffixes
// could bring back the silent success posixShells exists to prevent.
func ShellSupportsErrexit(path string) bool {
	if path == "" {
		// Empty means DefaultShell.
		return true
	}
	_, ok := posixShells[filepath.Base(path)]
	return ok
}

// QuoteShellArg quotes s as one literal word for the interpreter at path ("" =
// DefaultShell). ok is false when RunWisp doesn't know how it quotes: POSIX
// quoting is unsafe in fish and most non-shells, where `\'` inside single quotes
// is an escape. Such an interpreter gets no caller-supplied words at all.
func QuoteShellArg(path, s string) (quoted string, ok bool) {
	if ShellSupportsErrexit(path) {
		return textutil.ShellQuote(s), true
	}
	if filepath.Base(path) == "fish" {
		// fish single quotes honour exactly two escapes: \' and \\.
		return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'", true
	}
	return "", false
}
