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

// handleCLIError is the fang error handler for every CLI error path. It never
// calls fang's default renderer, which would capitalize the first word and force
// a trailing period.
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
	// A --help hint only fits cobra usage errors; on a config parse failure it
	// would send the operator down the wrong path.
	hint := ""
	if isUsageError(err) {
		cmd, _, _ := rootCmd.Find(os.Args[1:]) // the root when there is no such command
		hint = "Run '" + cmd.CommandPath() + " --help' for usage."
	}
	renderError(w, err.Error(), "", hint)
}

// usageErrorMarkers are the phrases cobra uses in usage errors. They are plain
// errors.errorString values, so matching the message is the only way to tell.
var usageErrorMarkers = []string{
	"unknown command",
	"unknown flag",
	"unknown shorthand flag",
	"flag needs an argument",
	"invalid argument",
	"required flag",
	"accepts ",
}

func isUsageError(err error) bool {
	msg := err.Error()
	return slices.ContainsFunc(usageErrorMarkers, func(marker string) bool {
		return strings.Contains(msg, marker)
	})
}

// daemonNotRunningHint names the next command after a "daemon not reachable"
// error. On a box running the system service the daemon is up but root's, so the
// hint is the same command under sudo; a local setup in this directory is named
// first when there is one.
func daemonNotRunningHint(f Flags) string {
	if !systemDaemonElsewhere(f) {
		return ownDaemonHint(f)
	}
	if hasLocalSetup(f) {
		return startDaemonHint + ". For the system service instead, whose socket is root's: " + sudoSystemRunwisp(os.Args[1:]...)
	}
	return systemServiceHint(os.Args[1:]...)
}

// ownDaemonHint sends the operator to the installed service this user controls
// rather than start a second daemon beside it.
func ownDaemonHint(f Flags) string {
	unit, ok := unitArgs(os.Geteuid() == 0)
	switch {
	case !ok || f.Socket != "":
		return startDaemonHint
	case sameFile(unit.DataDir, f.DataDir):
		return "it is installed as a service, so start it with 'runwisp restart'. 'runwisp service status' shows its state"
	}
	return startDaemonHint + ". The installed service uses --data " + textutil.ShellWord(unit.DataDir)
}

// systemServiceHint is the same command under sudo, for a normal user on a box
// where RunWisp runs as the system service. It names the binary the unit runs,
// never a stale copy in ~/.local/bin.
func systemServiceHint(args ...string) string {
	return "RunWisp runs as the system service. Use `" + sudoSystemRunwisp(args...) + "`."
}

// systemServiceError is the whole error for a normal user whose shell found no
// setup of its own on a box with the system service. Nil when that isn't the
// case, and inside a RunWisp run, which can't sudo.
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

// noDaemonError is what every command that needs a local daemon says when none
// runs.
func noDaemonError(f Flags) error {
	if svcErr := systemServiceError(f, os.Args[1:]...); svcErr != nil {
		return svcErr
	}
	if err := otherUserDaemonError(f); err != nil {
		return err
	}
	return &userFacingError{title: noDaemonTitle(f), details: sentence(controlNotRunningHint(f))}
}

func noDaemonTitle(f Flags) string {
	if f.Socket != "" {
		return "no daemon is running at " + f.Socket
	}
	return "no daemon is running on data dir " + absPathOrFallback(f.DataDir)
}

func sentence(s string) string {
	return strings.ToUpper(s[:1]) + strings.TrimSuffix(s[1:], ".") + "."
}

// localUnreachableError explains a failed connection to the local socket. A
// socket this user may not open belongs to a running daemon, so starting one here
// would be a second daemon, not the fix.
func localUnreachableError(f Flags, err error) error {
	socket := localAPISocketPath(f)
	switch {
	case errors.Is(err, fs.ErrPermission):
		return &userFacingError{
			title:   "cannot open the daemon's socket at " + socket,
			details: "The daemon is running, but " + otherUserHint(socketOwner(socket), os.Args[1:]) + ".",
		}
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ECONNREFUSED):
		return noDaemonError(f)
	}
	return fmt.Errorf("the daemon at %s failed its health check: %w", socket, err)
}

// otherUserHint says to run the same command as the daemon's user. owner is
// empty when it could not be determined.
func otherUserHint(owner string, args []string) string {
	if insideRun() {
		return "this task runs as another user, which can't open it. " + hookTokenHint
	}
	if owner == "" {
		return "it belongs to another user; run the same command as them"
	}
	rerun := strings.TrimPrefix(sudoRunwisp(args...), "sudo ")
	return fmt.Sprintf("it belongs to %s; run the same command as them with 'sudo -u %s %s'", owner, owner, rerun)
}

// socketOwner is the user that owns the data dir holding socketPath, or "". It
// stats the dir because the daemon makes it owner-only, which puts the socket
// inside out of reach.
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

func hasLocalSetup(f Flags) bool {
	for _, p := range []string{f.CfgFile, datadir.DBPath(f.DataDir)} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

const startDaemonHint = "start it with 'runwisp' (interactive) or 'runwisp daemon' (headless), or pass --data if it runs with another data dir"

// A var so a test can describe a box that has one.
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

// configMissing tells a missing f.CfgFile from a missing file it includes.
func configMissing(f Flags, err error) bool {
	if !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	_, statErr := os.Stat(f.CfgFile)
	return errors.Is(statErr, fs.ErrNotExist)
}

// configLoadError wraps a failure to load f.CfgFile. A missing file on a box
// with the system service gets the command that reaches root's config.
func configLoadError(f Flags, err error) error {
	if configMissing(f, err) {
		if systemDaemonElsewhere(f) {
			return &userFacingError{
				title:   fmt.Sprintf("there is no %s here", f.CfgFile),
				details: systemServiceHint(os.Args[1:]...),
			}
		}
		return noConfigError(f.CfgFile)
	}
	return fmt.Errorf("failed to load %s: %w", f.CfgFile, err)
}

// userFacingError carries an already formatted message that the top-level error
// renderer prints verbatim.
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

func isUserFacing(err error) (*userFacingError, bool) {
	return errors.AsType[*userFacingError](err)
}

// renderError writes the error block behind every CLI error path. w gets its own
// colorprofile writer because lipgloss's package-level profile derives from
// os.Stdout, which would put escape sequences into a redirected error log.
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

// runwispPortConflictError is for a port held by another RunWisp daemon with a
// different data directory, so it can name that daemon and how to reach it.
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

func instanceSummaryLines(info *model.InstanceInfo) []string {
	return []string{
		"  - data dir:  " + info.DataDir,
		"  - config:    " + info.ConfigPath,
	}
}

func remoteAuthRequiredError(baseURL string) error {
	return &userFacingError{
		title: fmt.Sprintf("a password is required to authenticate with %s", baseURL),
		details: "Provide the daemon's password so RunWisp can log in:\n" +
			"  - Pass --password <PASSWORD>\n" +
			"  - Or set RUNWISP_PASSWORD in the environment",
	}
}

func remoteAuthFailedError(baseURL string) error {
	return &userFacingError{
		title: fmt.Sprintf("authentication with %s failed", baseURL),
		details: "The daemon rejected the password.\n" +
			"  - Check --password / RUNWISP_PASSWORD matches the daemon's password",
	}
}

// remoteAuthError maps a remote daemon's 401, 429 or read-only 403 to its
// user-facing error. Nil for any other error, or when baseURL is empty (the
// local socket).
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

func remoteReadOnlyError(baseURL string) error {
	return &userFacingError{
		title: fmt.Sprintf("%s signed you in read-only", baseURL),
		details: "The password you used is the daemon's read-only password: it can view but not change anything.\n" +
			"  - Use the full password (--password / RUNWISP_PASSWORD) to run, stop or restart tasks",
	}
}

func remoteRateLimitedError(baseURL string) error {
	return &userFacingError{
		title: fmt.Sprintf("too many authentication attempts against %s", baseURL),
		details: "After several wrong passwords the daemon makes your IP wait before the next try, up to 90 seconds.\n" +
			"  - Wait a minute and try again\n" +
			"  - Confirm --password / RUNWISP_PASSWORD is correct",
	}
}

func remoteUnreachableError(baseURL string, cause error) error {
	if !strings.HasPrefix(baseURL, "http://") && !strings.HasPrefix(baseURL, "https://") {
		return &userFacingError{
			title:   fmt.Sprintf("%q is not a daemon URL", baseURL),
			details: "Start it with http:// or https://, for example http://" + baseURL + ".",
		}
	}
	return &userFacingError{
		title: fmt.Sprintf("daemon at %s is not reachable (%v)", baseURL, cause),
		details: "Check that:\n" +
			"  - The URL is correct (scheme, host, and port)\n" +
			"  - The daemon is bound beyond loopback (runwisp daemon --host 0.0.0.0) or reachable through your reverse proxy\n" +
			"  - No firewall is blocking the connection",
	}
}

// certPinMismatchError refuses to proceed when a remote daemon's certificate no
// longer matches the pinned one: it was regenerated, or the connection is being
// intercepted.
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

func remoteManualTriggerDisabledError(taskName string) error {
	return &userFacingError{
		title: fmt.Sprintf("task %q cannot be triggered over the API", taskName),
		details: "This task has manual_trigger = false in runwisp.toml.\n" +
			"  - Remove that line (manual_trigger defaults to true) to allow remote triggering",
	}
}

// standaloneManualTriggerDisabledError: manual_trigger = false means
// schedule-only everywhere, not just over a daemon's API.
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

// noConfigError is returned when runwisp.toml is missing and the daemon isn't in
// station mode, which tolerates that. No fallback config is substituted, as that
// would hide the operator's mistake.
func noConfigError(path string) error {
	where := configLocation(path)
	other := ""
	switch {
	case path == "runwisp.toml":
		other = filepath.Dir(systemConfigFile)
	case path == systemConfigFile && os.Geteuid() == 0:
		other = configLocation("runwisp.toml")
	}
	if other != "" {
		where += " or " + other
	}
	installed := ""
	if unit, ok := installedUnitArgs(); ok && os.Geteuid() == 0 && unit.Config != path {
		installed = "The installed service reads another one: pass --config " + textutil.ShellWord(unit.Config) + "\n\n"
	}
	return &userFacingError{
		title: "no runwisp.toml found at " + where,
		details: installed + "Create one to define your tasks:\n" +
			"  - Run `runwisp` in a terminal to set one up, or pass --config if it is elsewhere\n" +
			"  - See https://docs.runwisp.com/configuration/overview/ for the format\n" +
			"  - Or run `runwisp demo` to explore a fully-populated instance without writing one",
	}
}

// ensureDataDir names the folder and the flag, as a container's normal user often
// starts in one it can't write to.
func ensureDataDir(f Flags) error {
	err := datadir.EnsureDir(f.DataDir)
	if errors.Is(err, fs.ErrPermission) {
		return &userFacingError{
			title:   "can't create the data dir " + absPathOrFallback(f.DataDir) + ": permission denied",
			details: "Pass a folder this user can write to with --data, or set RUNWISP_DATA.",
		}
	}
	return err
}
