//go:build !windows

// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package e2e

import (
	"bytes"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/creack/pty"
	"github.com/hinshun/vt10x"
	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/autostart"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil"
	"github.com/stretchr/testify/require"
)

const (
	// 138 cols ⇒ main pane (cols − SidebarWidth 28) == uikit.MaxContentWidth 110,
	// so the exec table fills the pane exactly. At a wider 140 the table caps at
	// 110 and leaves a 2-col gap (the orphaned scrollbar in the docs screenshots).
	screenCols         = 138
	screenRows         = 40
	screenPollInterval = 50 * time.Millisecond
	processExitTimeout = 5 * time.Second
)

type tuiSuite struct {
	configPath string
	daemon     *daemonProcess
	tui        *tuiSession
}

func newTUISuite(t *testing.T) *tuiSuite {
	t.Helper()
	configDir := t.TempDir()
	configPath := writeE2EConfig(t, configDir)
	daemon := startDaemon(t, configPath)
	tui := startRemoteTUI(t, configPath, daemon)

	return &tuiSuite{
		configPath: configPath,
		daemon:     daemon,
		tui:        tui,
	}
}

func runwispProjectDir(t testing.TB) string {
	t.Helper()

	projectDir, err := filepath.Abs(filepath.Join("..", ".."))
	require.NoError(t, err)

	return projectDir
}

var (
	appBinaryOnce sync.Once
	appBinaryPath string
)

// buildRunwispBinary returns the binary under test, built once per run. The moon
// screenshot tasks pass their version-stamped build instead, so the TUI shows
// the release version rather than 0.0.0-dev.
func buildRunwispBinary(t testing.TB) string {
	t.Helper()

	if prebuilt := os.Getenv("RUNWISP_TUI_SHOOT_BINARY"); prebuilt != "" {
		return prebuilt
	}

	appBinaryOnce.Do(func() {
		buildDir, err := os.MkdirTemp("", "runwisp-e2e-")
		require.NoError(t, err)
		appBinaryPath = filepath.Join(buildDir, "runwisp")
		buildCmd := exec.Command("go", "build", "-cover", "-o", appBinaryPath, "./cmd/runwisp")
		buildCmd.Dir = runwispProjectDir(t)

		buildOutput, err := buildCmd.CombinedOutput()
		require.NoErrorf(t, err, "build RunWisp binary: %s", string(buildOutput))
	})

	return appBinaryPath
}

func (s *tuiSuite) client(t *testing.T) *apiclient.Client {
	t.Helper()

	return socketClient(t, s.daemon.dataDir)
}

// socketClient builds a Unix-socket apiclient pointed at the daemon's data
// dir, waiting briefly for the socket file to appear so it works across the
// race window between daemon start and listener bind. No password or
// authentication step is needed: the daemon trusts local-socket peers.
func socketClient(t testing.TB, dataDir string) *apiclient.Client {
	t.Helper()

	socketPath := filepath.Join(dataDir, "runwisp.sock")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(socketPath); err == nil {
			break
		}
		time.Sleep(screenPollInterval)
	}
	require.FileExists(t, socketPath, "runwisp.sock should be created by the daemon")
	return apiclient.NewUnix(socketPath)
}

func (s *tuiSuite) selectAlphaTask(t *testing.T) string {
	t.Helper()

	// Sidebar: Dashboard, Runs, Notifications, alpha-stream, bravo-fail, Info.
	s.tui.press(t, keyDown, keyDown, keyDown, keyEnter)
	return s.tui.waitForAll(t, 5*time.Second,
		"alpha-stream",
		"Schedule: manual",
		"Run Now (r)",
	)
}

func (s *tuiSuite) selectBravoTask(t *testing.T) string {
	t.Helper()

	s.tui.press(t, keyDown, keyDown, keyDown, keyDown, keyEnter)
	return s.tui.waitForAll(t, 5*time.Second,
		"bravo-fail",
		"Schedule: manual",
		"Run Now (r)",
	)
}

func (s *tuiSuite) selectInfoScreen(t *testing.T) string {
	t.Helper()

	// Info is two rows below alpha-stream, where selectAlphaTask leaves the cursor.
	s.tui.press(t, keyDown, keyDown, keyEnter)
	return s.tui.waitForAll(t, 5*time.Second, "Daemon", "Configuration", "Tasks (2)")
}

func (s *tuiSuite) selectDebugScreen(t *testing.T) string {
	t.Helper()

	// Debug is not in the sidebar; the backtick key opens it. We assert
	// on a stable INFO-level startup line (rather than e.g. an HTTP access
	// path) because the headless daemon emits HTTP access at DEBUG by
	// default — the Debug panel still receives daemon diagnostics at INFO,
	// which is what "Internal events and diagnostics" promises.
	s.tui.press(t, "`")
	return s.tui.waitForAll(t, 5*time.Second,
		"Debug Log",
		"Internal events and diagnostics",
		"RunWisp starting",
	)
}

func writeE2EConfig(t *testing.T, dir string) string {
	t.Helper()

	configPath := filepath.Join(dir, "runwisp.e2e.toml")
	config := `
[daemon]
shutdown_timeout = "500ms"

[tasks.alpha-stream]
run = """
echo "alpha-line-1"
sleep 1
echo "alpha-line-2"
sleep 1
echo "alpha-line-3"
"""

[tasks.bravo-fail]
run = """
echo "bravo-line-1"
sleep 1
>&2 echo "bravo-line-2"
exit 1
"""
`

	require.NoError(t, os.WriteFile(configPath, []byte(config), 0o600))

	return configPath
}

type tuiSession struct {
	cmd      *exec.Cmd
	ptyFile  *os.File
	term     vt10x.Terminal
	output   *lockedBuffer
	waitDone chan struct{}
	waitErr  error
	stopOnce sync.Once

	repliedBackground bool
	repliedCursor     bool

	// sessionStart and castEntries record every chunk of raw PTY output with a
	// timestamp relative to session start, for TestCaptureTUIDemo's animated
	// replay (apps/ui/e2e/screenshots/tui.demo.ts). Always on: a session's
	// total output is at most a few hundred KB, so recording unconditionally
	// is simpler than an opt-in toggle and avoids missing the initial paint
	// (see castSnapshot).
	sessionStart time.Time
	castMu       sync.Mutex
	castEntries  []tuiCastEntry
	// keyEntries records every key press the same way, so the replay can
	// overlay key chips on the clip.
	keyEntries []tuiKeyEntry
}

// tuiCastEntry is one timestamped chunk of raw PTY output. D is
// base64-encoded automatically by encoding/json ([]byte).
type tuiCastEntry struct {
	T float64 `json:"t"`
	D []byte  `json:"d"`
}

// tuiKeyEntry is one key sent to the PTY, timestamped like tuiCastEntry.
type tuiKeyEntry struct {
	T float64 `json:"t"`
	K string  `json:"k"`
}

type daemonProcess struct {
	baseURL string
	dataDir string
	port    int

	cmd      *exec.Cmd
	output   *lockedBuffer
	waitDone chan struct{}
	waitErr  error
	stopOnce sync.Once
}

func startDaemon(t *testing.T, configPath string) *daemonProcess {
	t.Helper()

	return startDaemonOn(t, configPath, testutil.ShortTempDir(t), reserveTCPPort(t))
}

// startDaemonOn boots a daemon against a caller-chosen data dir and port. Tests
// that must survive a daemon restart (or pre-seed the data dir before first
// boot) own the dir/port and reuse them across boots; startDaemon is the
// convenience wrapper that picks a throwaway dir and a free port.
func startDaemonOn(t *testing.T, configPath, dataDir string, port int) *daemonProcess {
	t.Helper()

	return launchDaemon(t, configPath, dataDir, port, nil)
}

// launchDaemon boots `runwisp daemon`; a non-nil appDoc runs it with `--app`,
// the config document on its stdin.
func launchDaemon(t *testing.T, configPath, dataDir string, port int, appDoc []byte) *daemonProcess {
	t.Helper()

	baseURL := "http://127.0.0.1:" + strconv.Itoa(port)

	output := &lockedBuffer{}
	args := []string{
		"--config", configPath,
		"--data", dataDir,
		"--port", strconv.Itoa(port),
		"daemon",
	}
	if appDoc != nil {
		args = append(args, "--app")
	}
	cmd := exec.Command(buildRunwispBinary(t), args...)
	if appDoc != nil {
		cmd.Stdin = bytes.NewReader(appDoc)
	}
	cmd.Dir = runwispProjectDir(t)
	cmd.Env = subprocEnv("TERM=xterm-256color")
	cmd.Stdout = output
	cmd.Stderr = output
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	require.NoError(t, cmd.Start())

	process := &daemonProcess{
		baseURL:  baseURL,
		dataDir:  dataDir,
		port:     port,
		cmd:      cmd,
		output:   output,
		waitDone: make(chan struct{}),
	}

	go func() {
		process.waitErr = cmd.Wait()
		close(process.waitDone)
	}()

	t.Cleanup(func() {
		process.stop(t)
	})

	client := apiclient.New(baseURL, "")
	process.waitForReady(t, client, 10*time.Second)

	return process
}

func (d *daemonProcess) stop(t testing.TB) {
	t.Helper()

	d.stopOnce.Do(func() {
		if d.exited() {
			return
		}

		_ = killProcessGroup(d.cmd.Process.Pid, syscall.SIGINT)
		if d.waitForExit(processExitTimeout) {
			return
		}

		_ = killProcessGroup(d.cmd.Process.Pid, syscall.SIGKILL)
		d.waitForExit(processExitTimeout)
	})
}

func (d *daemonProcess) exited() bool {
	select {
	case <-d.waitDone:
		return true
	default:
		return false
	}
}

func (d *daemonProcess) waitForExit(timeout time.Duration) bool {
	select {
	case <-d.waitDone:
		return true
	case <-time.After(timeout):
		return false
	}
}

func (d *daemonProcess) waitForReady(t testing.TB, client *apiclient.Client, timeout time.Duration) {
	t.Helper()

	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if client.HealthCheck(t.Context()) == nil {
			return
		}
		if d.exited() {
			require.FailNowf(t, "daemon exited early", "daemon output:\n%s", d.output.Tail(16_000))
		}
		time.Sleep(screenPollInterval)
	}

	require.FailNowf(t, "daemon did not become healthy", "daemon output:\n%s", d.output.Tail(16_000))
}

func startRemoteTUI(t *testing.T, configPath string, daemon *daemonProcess) *tuiSession {
	t.Helper()

	return startRemoteTUIEnv(t, configPath, daemon, "TERM=dumb")
}

// startRemoteTUIEnv is startRemoteTUI with caller-chosen extra env. The TUI
// screenshot capture passes a colour-capable TERM so lipgloss emits real SGR
// (the default "TERM=dumb" is enough for text assertions but strips colour).
func startRemoteTUIEnv(t *testing.T, configPath string, daemon *daemonProcess, extraEnv ...string) *tuiSession {
	t.Helper()

	cmd := exec.Command(
		buildRunwispBinary(t),
		"--config", configPath,
		"--data", daemon.dataDir,
		"--port", strconv.Itoa(daemon.port),
		"tui",
	)
	cmd.Dir = runwispProjectDir(t)
	cmd.Env = subprocEnv(extraEnv...)

	session := launchTUISession(t, cmd)
	session.waitForAll(t, 10*time.Second,
		"Dashboard",
		"Web UI",
		"Open Web UI",
	)

	return session
}

// startHTTPTUI launches a TUI that connects to the daemon purely over HTTP
// (--url), against a FRESH empty data dir that holds no socket — so the only
// way it can reach the daemon is the HTTP transport. extraEnv carries the auth
// inputs (e.g. RUNWISP_PASSWORD). Unlike startRemoteTUI it does not wait for a
// specific screen: auth and no-auth paths land on different first frames, so
// callers assert what they expect.
func startHTTPTUI(t *testing.T, configPath string, daemon *daemonProcess, extraEnv ...string) *tuiSession {
	t.Helper()

	cmd := exec.Command(
		buildRunwispBinary(t),
		"--config", configPath,
		"--data", testutil.ShortTempDir(t),
		"--url", daemon.baseURL,
		"tui",
	)
	cmd.Dir = runwispProjectDir(t)
	cmd.Env = subprocEnv(append([]string{"TERM=dumb"}, extraEnv...)...)

	return launchTUISession(t, cmd)
}

// launchTUISession starts cmd under a PTY, wires a vt10x virtual terminal to
// capture rendered output, answers terminal capability probes, and registers
// cleanup. Shared by the socket and HTTP TUI launchers.
func launchTUISession(t *testing.T, cmd *exec.Cmd) *tuiSession {
	t.Helper()

	ptyFile, err := pty.StartWithSize(cmd, &pty.Winsize{
		Cols: screenCols,
		Rows: screenRows,
	})
	require.NoError(t, err)

	session := &tuiSession{
		cmd:          cmd,
		ptyFile:      ptyFile,
		term:         vt10x.New(vt10x.WithSize(screenCols, screenRows)),
		output:       &lockedBuffer{},
		waitDone:     make(chan struct{}),
		sessionStart: time.Now(),
	}

	go func() {
		session.waitErr = cmd.Wait()
		close(session.waitDone)
	}()

	go session.readOutput()

	t.Cleanup(func() {
		session.forceStop()
	})

	return session
}

func (s *tuiSession) readOutput() {
	buffer := make([]byte, 4096)
	for {
		readBytes, err := s.ptyFile.Read(buffer)
		if readBytes > 0 {
			chunk := append([]byte(nil), buffer[:readBytes]...)
			_, _ = s.output.Write(chunk)
			_, _ = s.term.Write(chunk)
			s.replyToTerminalQueries(chunk)
			s.recordCast(chunk)
		}
		if err != nil {
			return
		}
	}
}

func (s *tuiSession) recordCast(chunk []byte) {
	s.castMu.Lock()
	defer s.castMu.Unlock()

	s.castEntries = append(s.castEntries, tuiCastEntry{
		T: time.Since(s.sessionStart).Seconds(),
		D: append([]byte(nil), chunk...),
	})
}

// elapsed returns how long the session has been running. TestCaptureTUIDemo
// uses this to mark the boundary between the "fast-forward" prefix (daemon
// connect, initial paint) and the "real-time" portion of a recorded cast.
func (s *tuiSession) elapsed() time.Duration {
	return time.Since(s.sessionStart)
}

// castSnapshot returns a copy of every chunk captured so far, timestamped
// relative to session start (see the tuiSession.castEntries doc comment).
func (s *tuiSession) castSnapshot() []tuiCastEntry {
	s.castMu.Lock()
	defer s.castMu.Unlock()

	return append([]tuiCastEntry(nil), s.castEntries...)
}

// keySnapshot returns a copy of every key pressed so far.
func (s *tuiSession) keySnapshot() []tuiKeyEntry {
	s.castMu.Lock()
	defer s.castMu.Unlock()

	return append([]tuiKeyEntry(nil), s.keyEntries...)
}

func (s *tuiSession) press(t testing.TB, keys ...string) {
	t.Helper()

	s.pressEvery(t, 100*time.Millisecond, keys...)
}

// pressEvery is press with a caller-chosen gap after each write, for input
// that must be faster than typing (a mouse glide).
func (s *tuiSession) pressEvery(t testing.TB, gap time.Duration, keys ...string) {
	t.Helper()

	for _, key := range keys {
		s.castMu.Lock()
		s.keyEntries = append(s.keyEntries, tuiKeyEntry{T: time.Since(s.sessionStart).Seconds(), K: key})
		s.castMu.Unlock()
		_, err := s.ptyFile.WriteString(key)
		require.NoError(t, err)
		time.Sleep(gap)
	}
}

func (s *tuiSession) snapshot() string {
	return normalizeScreen(s.term.String())
}

func (s *tuiSession) waitForAll(t testing.TB, timeout time.Duration, values ...string) string {
	t.Helper()

	return s.waitForScreen(t, timeout, strings.Join(values, ", "), func(screen string) bool {
		for _, value := range values {
			if !strings.Contains(screen, value) {
				return false
			}
		}
		return true
	})
}

// waitForScreen is the predicate form of waitForAll, for readiness conditions no
// set of substrings can express — "the table has at least one data row" being the
// motivating case, since a table paints its headers before its rows arrive.
// description names what is being waited for in the failure message.
func (s *tuiSession) waitForScreen(t testing.TB, timeout time.Duration, description string, ready func(screen string) bool) string {
	t.Helper()

	deadline := time.Now().Add(timeout)
	lastScreen := s.snapshot()

	for time.Now().Before(deadline) {
		lastScreen = s.snapshot()

		if ready(lastScreen) {
			return lastScreen
		}
		if s.exited() {
			require.FailNowf(t, "tui exited early", "waiting for %s\nexit error: %v\nscreen:\n%s\nraw output:\n%s", description, s.waitErr, lastScreen, s.output.Tail(16_000))
		}
		time.Sleep(screenPollInterval)
	}

	require.FailNowf(t, "timed out waiting for tui screen", "waiting for %s\nscreen:\n%s\nraw output:\n%s", description, lastScreen, s.output.Tail(16_000))
	return ""
}

func (s *tuiSession) currentScreen(t testing.TB) string {
	t.Helper()

	screen := s.snapshot()
	if s.exited() {
		require.FailNowf(t, "tui exited early", "exit error: %v\nscreen:\n%s\nraw output:\n%s", s.waitErr, screen, s.output.Tail(16_000))
	}
	return screen
}

// replyToTerminalQueries manually answers OSC and DSR capability probes sent by
// bubbletea's terminal detection. Without responses the TUI stalls indefinitely.
func (s *tuiSession) replyToTerminalQueries(chunk []byte) {
	text := string(chunk)

	if !s.repliedBackground && (strings.Contains(text, "\x1b]11;?\x07") || strings.Contains(text, "\x1b]11;?\x1b\\")) {
		_, _ = s.ptyFile.WriteString("\x1b]11;rgb:0000/0000/0000\x1b\\")
		s.repliedBackground = true
	}

	if !s.repliedCursor && strings.Contains(text, "\x1b[6n") {
		_, _ = s.ptyFile.WriteString("\x1b[1;1R")
		s.repliedCursor = true
	}
}

func (s *tuiSession) exited() bool {
	select {
	case <-s.waitDone:
		return true
	default:
		return false
	}
}

// quit presses q in a TUI attached to the suite's already-running daemon. The
// TUI didn't start that daemon, so it must exit without a quit dialog and leave
// the daemon running.
func (s *tuiSuite) quit(t testing.TB) {
	t.Helper()

	if s.tui.exited() {
		return
	}

	s.tui.press(t, "q")

	select {
	case <-s.tui.waitDone:
	case <-time.After(processExitTimeout):
		require.FailNowf(t, "tui did not exit after q", "raw output:\n%s", s.tui.output.Tail(16_000))
	}
	require.False(t, s.daemon.exited(), "quitting an attached TUI must leave the daemon running")
}

func (s *tuiSession) forceStop() {
	s.stopOnce.Do(func() {
		if s.ptyFile != nil {
			defer s.ptyFile.Close()
		}
		if s.cmd == nil || s.cmd.Process == nil || s.exited() {
			return
		}

		_ = s.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-s.waitDone:
			return
		case <-time.After(2 * time.Second):
		}
		_ = s.cmd.Process.Kill()
		select {
		case <-s.waitDone:
		case <-time.After(processExitTimeout):
		}
	})
}

func waitForRunCount(t testing.TB, client *apiclient.Client, taskName string, expectedTotal int64, timeout time.Duration) int64 {
	t.Helper()

	deadline := time.Now().Add(timeout)
	var lastTotal int64

	for time.Now().Before(deadline) {
		_, total, err := client.ListRuns(t.Context(), apiclient.RunsParams{TaskName: taskName, Limit: 20})
		require.NoError(t, err)
		lastTotal = total
		if total >= expectedTotal {
			return total
		}
		time.Sleep(screenPollInterval)
	}

	require.FailNowf(t, "run count did not reach expected total", "task: %s\nexpected at least: %d\nactual: %d", taskName, expectedTotal, lastTotal)
	return lastTotal
}

// firstPort is random, so test runs side by side rarely overlap.
var (
	firstPort  = rand.Uint32N(12000) //nolint:gosec // test port choice, not security
	portsTried atomic.Uint32
)

// reserveTCPPort picks a free port below the kernel's ephemeral range (Linux
// 32768+, macOS 49152+). An ephemeral port freed here can be handed to any
// outgoing connection before the daemon binds it; one below the range can't. Ports
// are handed out in sequence, so two parallel tests never get the same one.
func reserveTCPPort(t testing.TB) int {
	t.Helper()

	for range 100 {
		port := 20000 + int((firstPort+portsTried.Add(1))%12000)
		listener, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			continue
		}
		_ = listener.Close()
		return port
	}
	require.FailNow(t, "no free TCP port in 20000-31999")
	return 0
}

func killProcessGroup(pid int, signal syscall.Signal) error {
	if pid <= 0 {
		return nil
	}
	return syscall.Kill(-pid, signal)
}

// subprocEnv builds an env slice for daemon/TUI subprocesses. It strips the
// GOCOVERDIR that `go test -covermode=atomic` injects (pointing at a temp dir
// we can't access) and re-injects our stable E2E coverage dir if
// RUNWISP_E2E_COVDIR is set. This lets `go tool covdata textfmt` merge daemon
// and TUI subprocess coverage into the final report.
//
// When RUNWISP_E2E_COVDIR is not set the binary still needs a GOCOVERDIR
// (it is always built with -cover) or it writes a warning to stderr that
// breaks tests which assert on clean stderr. Use a throwaway temp dir in
// that case.
func subprocEnv(extra ...string) []string {
	// A stray RUNWISP_SERVICE_MANAGED would make spawned daemons self-detect as
	// service-managed. Strip it so e2e behavior is host-independent.
	base := os.Environ()
	env := make([]string, 0, len(base)+len(extra)+1)
	for _, e := range base {
		if strings.HasPrefix(e, "GOCOVERDIR=") || strings.HasPrefix(e, autostart.ServiceManagedEnv+"=") {
			continue
		}
		// The test runner (moon/CI) sets NO_COLOR on its subprocesses; left in
		// place it leaks through and makes termenv force the no-colour profile.
		// Strip it so the screenshot capture gets real SGR from its TERM/
		// COLORTERM. No-op for the default TERM=dumb sessions and non-TTY daemon
		// stdio, which never emit colour anyway.
		if strings.HasPrefix(e, "NO_COLOR=") || strings.HasPrefix(e, "CLICOLOR=") {
			continue
		}
		env = append(env, e)
	}
	covdir := os.Getenv("RUNWISP_E2E_COVDIR")
	if covdir == "" {
		covdir, _ = os.MkdirTemp("", "runwisp-nocov-")
	}
	if covdir != "" {
		env = append(env, "GOCOVERDIR="+covdir)
	}
	return append(env, extra...)
}

func normalizeScreen(screen string) string {
	lines := strings.Split(strings.ReplaceAll(screen, "\x00", ""), "\n")
	for index := range lines {
		lines[index] = strings.TrimRight(lines[index], " \t")
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return strings.Join(lines, "\n")
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.b.Write(p)
}

func (b *lockedBuffer) Tail(limit int) string {
	b.mu.Lock()
	defer b.mu.Unlock()

	output := ansi.Strip(b.b.String())
	if len(output) <= limit {
		return output
	}
	return output[len(output)-limit:]
}

// Bytes returns a copy of the raw buffer with escape sequences intact (unlike
// Tail, which strips them). The screenshot capture replays these bytes into a
// browser terminal emulator, so the colour/cursor codes must survive.
func (b *lockedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()

	return append([]byte(nil), b.b.Bytes()...)
}

const (
	keyEnter = "\r"
	keyEsc   = "\x1b"
	keyUp    = "\x1b[A"
	keyDown  = "\x1b[B"
	keyRight = "\x1b[C"
	keyLeft  = "\x1b[D"
)
