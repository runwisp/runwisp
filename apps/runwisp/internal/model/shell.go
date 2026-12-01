// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package model

import (
	"path/filepath"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
)

// DefaultShell is the interpreter for `run` scripts when neither the task nor
// [defaults] selects one.
const DefaultShell = "/bin/sh"

// posixShells are the interpreter basenames known to accept `-e` (errexit) as
// an argv flag with POSIX semantics. The executor consults this set before
// arming fail-fast, because `shell` is only validated as an absolute path — an
// operator may legitimately point it at a non-shell interpreter, and handing
// `-e` to one of those ranges from a loud startup error (python) to a silent
// no-op that reports success (`perl -e -c <script>` treats `-c` as the program
// and exits 0 having run nothing). The latter is exactly the invisible failure
// fail-fast exists to prevent, so the flag is gated rather than unconditional.
var posixShells = map[string]struct{}{
	"sh": {}, "bash": {}, "dash": {}, "ash": {}, "busybox": {},
	"ksh": {}, "ksh93": {}, "mksh": {}, "lksh": {}, "pdksh": {},
	"oksh": {}, "loksh": {}, "zsh": {}, "yash": {},
}

// ShellSupportsErrexit reports whether the interpreter at path takes `-e` to
// mean "stop at the first failing command". Matching is on the basename only,
// so absolute paths from any prefix resolve — /bin/bash, /usr/local/bin/dash,
// /opt/homebrew/bin/zsh, /nix/store/<hash>-bash-5.2/bin/bash. Matching is
// exact: no prefix or version-suffix guessing, because a wrong guess here
// reintroduces the silent-success case the set exists to avoid.
func ShellSupportsErrexit(path string) bool {
	if path == "" {
		// Empty means "fall back to /bin/sh" (see ShellExecution.Shell).
		return true
	}
	_, ok := posixShells[filepath.Base(path)]
	return ok
}

// QuoteShellArg quotes s as one literal word for the interpreter at path ("" =
// DefaultShell). ok is false when RunWisp doesn't know how that interpreter
// quotes: POSIX close-escape-reopen quoting is not inert everywhere (fish and most
// non-shell interpreters treat `\'` inside single quotes as an escape), so an
// unknown interpreter gets no caller-supplied words at all.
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
