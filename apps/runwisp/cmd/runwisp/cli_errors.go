// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/fang"
	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/autostart"
	"github.com/runwisp/runwisp/apps/runwisp/internal/datadir"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

// handleCLIError is the fang error handler, and it owns *every* CLI error path
// so the whole surface shares one branded look. RunWisp's hand-authored errors
// carry multi-line, bulleted guidance (CHAP, port conflicts, cert pins, unknown
// tasks, …); cobra contributes flat usage errors (unknown command / unknown
// flag). Both route through renderError — fang's styled default is never called,
// so its capitalize-first-word / force-trailing-period quirk never applies and
// our lowercase title convention holds. The fang.Styles argument is ignored;
// renderError draws from the shared brand hex constants instead.
func handleCLIError(w io.Writer, _ fang.Styles, err error) {
	if errors.Is(err, errRestartInPlace) {
		return // not an error: main re-executes the daemon
	}
	if ufe, ok := isUserFacing(err); ok {
		renderError(w, ufe.title, ufe.details, "")
		return
	}
	// Every prompt comes before the first change, so a missing --yes means
	// nothing happened yet: say that first, then how to answer.
	if errors.Is(err, autostart.ErrNeedsYes) {
		renderError(w, "Nothing was changed. There's no terminal to ask, so pass --yes.", "", "")
		return
	}
	if errors.Is(err, autostart.ErrNeedsTerminal) {
		renderError(w, "Nothing was changed. Confirming this needs a terminal to type the word into.", "", "")
		return
	}
	// A --help hint only makes sense for cobra usage errors; appending it to
	// e.g. a config parse failure would send the operator down the wrong path.
	hint := ""
	if isUsageError(err) {
		hint = "Run 'runwisp --help' for usage."
	}
	renderError(w, err.Error(), "", hint)
}

// usageErrorMarkers are the stable substrings cobra uses to phrase the errors
// that mean "you invoked the command wrong" — the class for which a --help hint
// is genuinely useful. Matching on the message is the only seam cobra gives us:
// these errors are plain *errors.errorString values with no distinguishing type.
var usageErrorMarkers = []string{
	"unknown command",
	"unknown flag",
	"unknown shorthand flag",
	"flag needs an argument",
	"invalid argument",
	"required flag",
	"accepts ",
}

// isUsageError reports whether err is a cobra usage error, so handleCLIError can
// append the "run --help" hint only where it points somewhere useful.
func isUsageError(err error) bool {
	msg := err.Error()
	for _, marker := range usageErrorMarkers {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// daemonNotRunningHint is appended to "daemon not reachable" errors so a
// failed connection never dead-ends — the operator learns the next command
// without a docs lookup.
//
// On a box where RunWisp runs as the system service (what `takeover` leaves
// behind), the daemon is up; it is just root's, and a normal user's command
// looked in ./.runwisp. Then the next command is this one again, under sudo.
// A local setup in this directory may be what the operator meant instead, so
// then both ways are named, the local one first.
func daemonNotRunningHint(f Flags) string {
	if !systemDaemonElsewhere(f) {
		return startDaemonHint
	}
	if hasLocalSetup(f) {
		return startDaemonHint + ". For the system service instead, whose socket is root's: " + sudoSystemRunwisp(os.Args[1:]...)
	}
	return systemServiceHint(os.Args[1:]...)
}

// systemServiceHint is the one thing every command says to a normal user on a
// box where RunWisp runs as the system service and their own shell found no
// config or daemon: the same command, under sudo. It names the binary the unit
// runs, never a stale copy in ~/.local/bin.
func systemServiceHint(args ...string) string {
	return "RunWisp runs as the system service. Use `" + sudoSystemRunwisp(args...) + "`."
}

// systemServiceError is the whole error a normal user gets on a box where
// RunWisp runs as the system service and their shell found no setup of its
// own: just the same command under sudo. Nil when that isn't the case, and
// inside a RunWisp run, which can't sudo.
func systemServiceError(f Flags, args ...string) error {
	if insideRun() || !systemDaemonElsewhere(f) || hasLocalSetup(f) {
		return nil
	}
	return &userFacingError{title: systemServiceHint(args...)}
}

// insideRun reports whether this command runs inside a RunWisp run, which
// always has RUNWISP_INSTANCE_INDEX set.
func insideRun() bool {
	return os.Getenv("RUNWISP_INSTANCE_INDEX") != ""
}

// daemonUnreachableHint is daemonNotRunningHint for a connection that failed
// with err. A socket this user may not open belongs to a daemon that is up, so
// starting one here would be a second daemon, not the fix.
func daemonUnreachableHint(f Flags, err error) string {
	if errors.Is(err, fs.ErrPermission) {
		return otherUserHint(socketOwner(localAPISocketPath(f)), os.Args[1:])
	}
	return daemonNotRunningHint(f)
}

// otherUserHint says whose daemon it is and how to reach it: the same command,
// as them. owner is empty when it could not be determined.
func otherUserHint(owner string, args []string) string {
	if owner == "" {
		return "it belongs to another user; run the same command as them"
	}
	rerun := strings.TrimPrefix(sudoRunwisp(args...), "sudo ")
	return fmt.Sprintf("it belongs to %s; run the same command as them with 'sudo -u %s %s'", owner, owner, rerun)
}

// socketOwner is the user that owns the data dir holding socketPath, or "" when
// that cannot be told. It stats the dir: the daemon makes it owner-only, so the
// socket inside is out of reach, but its parent can still be searched.
func socketOwner(socketPath string) string {
	info, err := os.Stat(filepath.Dir(socketPath))
	if err != nil {
		return ""
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	u, err := user.LookupId(strconv.FormatUint(uint64(st.Uid), 10))
	if err != nil {
		return ""
	}
	return u.Username
}

// hasLocalSetup reports a RunWisp setup of this directory's own: a config, or a
// data dir some daemon has already run in.
func hasLocalSetup(f Flags) bool {
	for _, p := range []string{f.CfgFile, datadir.DBPath(f.DataDir)} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

const startDaemonHint = "start it with 'runwisp' (interactive) or 'runwisp daemon' (headless)"

// systemUnitFile is the unit a system install writes. A var so a test can
// describe a box that has one.
var systemUnitFile = "/etc/systemd/system/runwisp.service"

// systemDaemonElsewhere reports that a non-root command took the default data
// dir on a box with a system install, so it missed the system daemon.
func systemDaemonElsewhere(f Flags) bool {
	if os.Geteuid() == 0 || f.Socket != "" || f.DataDir != defaultDataDir(os.Geteuid(), "") {
		return false
	}
	_, err := os.Stat(systemUnitFile)
	return err == nil
}

// configLoadError wraps a failure to load f.CfgFile. A missing file on a box
// with the system service is the operator's own shell missing root's config, so
// it names the command that reaches it.
func configLoadError(f Flags, err error) error {
	if errors.Is(err, fs.ErrNotExist) && systemDaemonElsewhere(f) {
		return &userFacingError{
			title:   fmt.Sprintf("there is no %s here", f.CfgFile),
			details: systemServiceHint(os.Args[1:]...),
		}
	}
	return fmt.Errorf("failed to load %s: %w", f.CfgFile, err)
}

// userFacingError carries an already-formatted, human-readable message that
// the top-level error renderer should print verbatim instead of through slog.
// Wrap lower-level errors with one of the helpers in this file whenever the
// message is meant to be seen by the end user.
type userFacingError struct {
	title   string
	details string
}

func (e *userFacingError) Error() string {
	if e.details == "" {
		return e.title
	}
	return e.title + "\n\n" + e.details
}

// isUserFacing reports whether err (or any error in its chain) is a
// userFacingError. Used by the CLI entry point to choose pretty rendering.
func isUserFacing(err error) (*userFacingError, bool) {
	var ufe *userFacingError
	if errors.As(err, &ufe) {
		return ufe, true
	}
	return nil, false
}

// renderError writes a branded error block to w: an "ERROR" badge (matching
// fang's badge aesthetic — bold, dark text on the brand red) followed by the
// title, then the optional bulleted details, then an optional dim hint line.
// It is the single renderer behind every CLI error path (cobra/generic,
// userFacingError, and cmd_password). w is wrapped in a colorprofile writer rather than styled against lipgloss's package-level
// profile (which derives from os.Stdout): errors go to stderr, and styling
// them by what os.Stdout happens to be writes escape sequences into a
// redirected error log.
func renderError(w io.Writer, title, details, hint string) {
	cw := colorprofile.NewWriter(w, os.Environ())
	badge := lipgloss.NewStyle().
		Bold(true).
		Foreground(uikit.ColorBg).
		Background(uikit.ColorTermDanger).
		Padding(0, 1).
		Render("ERROR")
	fmt.Fprintln(cw, badge+" "+title)

	if details != "" {
		fmt.Fprintln(cw)
		bullet := lipgloss.NewStyle().Foreground(uikit.ColorTermDanger).Render("•")
		for _, line := range strings.Split(strings.TrimRight(details, "\n"), "\n") {
			if strings.HasPrefix(line, "  - ") {
				fmt.Fprintln(cw, "  "+bullet+" "+strings.TrimPrefix(line, "  - "))
				continue
			}
			fmt.Fprintln(cw, line)
		}
	}

	if hint != "" {
		fmt.Fprintln(cw)
		fmt.Fprintln(cw, lipgloss.NewStyle().Faint(true).Render(hint))
	}
}

// unknownTaskError is returned when `runwisp run` names a task that doesn't
// exist. It suggests the closest match for a likely typo and lists what is
// actually defined, so the operator never has to open runwisp.toml to find
// the right name.
func unknownTaskError(taskName string, available []string) error {
	sorted := append([]string(nil), available...)
	slices.Sort(sorted)

	var b strings.Builder
	if suggestion := textutil.Closest(taskName, sorted); suggestion != "" {
		fmt.Fprintf(&b, "Did you mean %q?\n\n", suggestion)
	}
	if len(sorted) == 0 {
		b.WriteString("No tasks are defined. Add a [tasks.<name>] block to runwisp.toml first.")
	} else {
		b.WriteString("Available tasks:\n")
		for _, name := range sorted {
			b.WriteString("  - " + name + "\n")
		}
	}
	return &userFacingError{
		title:   fmt.Sprintf("task %q not found", taskName),
		details: b.String(),
	}
}

// runwispPortConflictError is shown (non-interactively) when the port is held
// by *another RunWisp daemon* started from a different data directory. Unlike
// portConflictError, we know exactly what is there — so we name its datadir and
// config and point at the commands to connect to or stop it.
func runwispPortConflictError(host string, port int, info *model.InstanceInfo) error {
	var b strings.Builder
	b.WriteString("It was started from a different data directory, so it has its own socket and config:\n")
	for _, line := range instanceSummaryLines(info) {
		b.WriteString(line + "\n")
	}
	b.WriteString("\nYou can:\n")
	fmt.Fprintf(&b, "  - Connect to it:        runwisp tui --socket %s\n", info.SocketPath)
	fmt.Fprintf(&b, "  - Stop it:              runwisp stop --data %s\n", info.DataDir)
	b.WriteString("  - Or run on a different port:  runwisp --port <PORT>")
	return &userFacingError{
		title:   fmt.Sprintf("another RunWisp daemon (v%s, pid %d) is already running on %s:%d", info.Version, info.Pid, bindHost(host), port),
		details: b.String(),
	}
}

// instanceSummaryLines renders a discovered daemon's identity as aligned
// bullet lines, shared by the non-interactive error and the interactive prompt
// so both describe the running instance the same way.
func instanceSummaryLines(info *model.InstanceInfo) []string {
	return []string{
		"  - data dir:  " + info.DataDir,
		"  - config:    " + info.ConfigPath,
	}
}

// remoteAuthRequiredError is returned when `runwisp run --url` needs to run
// the CHAP handshake (no cached session) but no password was supplied.
func remoteAuthRequiredError(baseURL string) error {
	return &userFacingError{
		title: fmt.Sprintf("a password is required to authenticate with %s", baseURL),
		details: "Provide the daemon's password so RunWisp can log in:\n" +
			"  - Pass --password <PASSWORD>\n" +
			"  - Or set RUNWISP_PASSWORD in the environment",
	}
}

// remoteAuthFailedError is returned when the remote daemon rejects our login
// (a 401), i.e. the password is wrong.
func remoteAuthFailedError(baseURL string) error {
	return &userFacingError{
		title: fmt.Sprintf("authentication with %s failed", baseURL),
		details: "The daemon rejected the password.\n" +
			"  - Check --password / RUNWISP_PASSWORD matches the daemon's password",
	}
}

// remoteAuthError maps a remote daemon's 401/429/read-only 403 to its user-facing error, or
// returns nil for any other error — or when baseURL is empty (the local
// socket) — so the caller can fall through to its own mapping.
func remoteAuthError(err error, baseURL string) error {
	switch {
	case baseURL == "":
		return nil
	case errors.Is(err, apiclient.ErrUnauthorized):
		return remoteAuthFailedError(baseURL)
	case errors.Is(err, apiclient.ErrRateLimited):
		return remoteRateLimitedError(baseURL)
	case errors.Is(err, apiclient.ErrReadOnly):
		return remoteReadOnlyError(baseURL)
	}
	return nil
}

// remoteReadOnlyError is returned when the daemon rejects a write (403) because
// the session was opened with its read-only password.
func remoteReadOnlyError(baseURL string) error {
	return &userFacingError{
		title: fmt.Sprintf("%s signed you in read-only", baseURL),
		details: "The password you used is the daemon's read-only password: it can view but not change anything.\n" +
			"  - Use the full password (--password / RUNWISP_PASSWORD) to run, stop or restart tasks",
	}
}

// remoteRateLimitedError is returned when the remote daemon throttles our
// login (a 429) after repeated wrong passwords from this IP.
func remoteRateLimitedError(baseURL string) error {
	return &userFacingError{
		title: fmt.Sprintf("too many authentication attempts against %s", baseURL),
		details: "After several wrong passwords the daemon makes your IP wait before the next try, up to 90 seconds.\n" +
			"  - Wait a minute and try again\n" +
			"  - Confirm --password / RUNWISP_PASSWORD is correct",
	}
}

// remoteUnreachableError is returned when the remote daemon can't be dialed.
func remoteUnreachableError(baseURL string, cause error) error {
	return &userFacingError{
		title: fmt.Sprintf("daemon at %s is not reachable (%v)", baseURL, cause),
		details: "Check that:\n" +
			"  - The URL is correct (scheme, host, and port)\n" +
			"  - The daemon is bound beyond loopback (runwisp daemon --host 0.0.0.0) or reachable through your reverse proxy\n" +
			"  - No firewall is blocking the connection",
	}
}

// certPinMismatchError is returned when a remote daemon's TLS certificate no
// longer matches the fingerprint pinned on first connect. Like ssh's
// host-key-changed warning it refuses to proceed: the operator either
// regenerated the cert (and should clear the stale pin) or the connection is
// being intercepted.
func certPinMismatchError(baseURL string, mismatch *apiclient.CertPinMismatchError) error {
	path, err := pinStorePath()
	if err != nil {
		path = "~/.cache/runwisp/pinned_certs.json"
	}
	pinned := "sha256:" + mismatch.Pinned
	if mismatch.Pinned == apiclient.CAVerifiedPin {
		pinned = "a certificate signed by a trusted CA"
	}
	return &userFacingError{
		title: fmt.Sprintf("TLS certificate for %s changed since first connect", baseURL),
		details: fmt.Sprintf("Pinned:   %s\n", pinned) +
			fmt.Sprintf("Presented: sha256:%s\n", mismatch.Got) +
			"This means the daemon's certificate was replaced. If you regenerated it\n" +
			"intentionally (or moved the daemon), verify the new fingerprint against the\n" +
			"daemon's startup banner, then remove the stale pin:\n" +
			fmt.Sprintf("  - Edit %s and delete the entry for %s\n", path, apiclient.NormalizeBaseURL(baseURL)) +
			"Otherwise the connection may be intercepted — do not proceed.",
	}
}

// remoteManualTriggerDisabledError is returned when the task exists but has
// manual_trigger = false, so it can't be triggered over the API.
func remoteManualTriggerDisabledError(taskName string) error {
	return &userFacingError{
		title: fmt.Sprintf("task %q cannot be triggered over the API", taskName),
		details: "This task has manual_trigger = false in runwisp.toml.\n" +
			"  - Remove that line (manual_trigger defaults to true) to allow remote triggering",
	}
}

// standaloneManualTriggerDisabledError is the --standalone (no daemon)
// sibling of remoteManualTriggerDisabledError: manual_trigger = false means
// cron/schedule-only everywhere, not just over a daemon's API.
func standaloneManualTriggerDisabledError(taskName string) error {
	return &userFacingError{
		title: fmt.Sprintf("task %q cannot be run manually", taskName),
		details: "This task has manual_trigger = false in runwisp.toml.\n" +
			"  - Remove that line (manual_trigger defaults to true) to allow manual runs",
	}
}

// standaloneSDKTaskError is returned for an sdk task with no daemon running:
// its callback lives in the app, which only a daemon can hand the run to.
func standaloneSDKTaskError(taskName string) error {
	return &userFacingError{
		title: fmt.Sprintf("task %q runs in your app (sdk = true)", taskName),
		details: "An sdk task only runs in a RunWisp daemon that its app is connected to.\n" +
			"  - Start the app, then run the task from the web UI, or with `runwisp run` against the app's data directory",
	}
}

// noConfigError is returned when the daemon can't find runwisp.toml and isn't
// running under `runwisp station` (which tolerates an absent config and relies
// on ad-hoc dispatch instead). It never substitutes a fallback config — a
// missing file that silently ran something else would hide the operator's
// actual mistake, so the daemon fails loudly and points at the two ways
// forward: write one, or explore without one via the explicit demo command.
func noConfigError(path string) error {
	return &userFacingError{
		title: fmt.Sprintf("no runwisp.toml found at %s", configLocation(path)),
		details: "Create one to define your tasks:\n" +
			"  - See https://docs.runwisp.com/configuration/overview/ for the format\n" +
			"  - Or run `runwisp demo` to explore a fully-populated instance without writing one",
	}
}
