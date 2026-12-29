// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/runwisp/runwisp/apps/runwisp/internal/autostart"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/update"
)

// sudoFinds reports whether sudo's secure_path has dir. Only root can read it,
// and RHEL and openSUSE leave /usr/local/bin out, so other distros get the full
// path. A var so tests can describe either host.
var sudoFinds = func(dir string) bool {
	if slices.Contains([]string{"/usr/sbin", "/usr/bin", "/sbin", "/bin"}, dir) {
		return true
	}
	_, err := os.Stat("/etc/debian_version")
	return slices.Contains([]string{"/usr/local/sbin", "/usr/local/bin"}, dir) && (err == nil || runtime.GOOS == "darwin")
}

// sudoRunwisp renders `sudo runwisp <args>`, with an absolute path when sudo's
// PATH doesn't find this binary.
func sudoRunwisp(args ...string) string {
	exe, err := update.Executable()
	if err != nil {
		exe = ""
	}
	return sudoRunwispFor(exe, args...)
}

// rootRunwisp is sudoRunwisp for a box that may have no sudo, such as most
// container images: there it says to run the command as root.
func rootRunwisp(args ...string) string {
	_, err := exec.LookPath("sudo")
	exe, exeErr := update.Executable()
	if exeErr != nil {
		exe = ""
	}
	return rootRunwispFor(err == nil, exe, args...)
}

func rootRunwispFor(hasSudo bool, exe string, args ...string) string {
	cmd := sudoRunwispFor(exe, args...)
	if hasSudo {
		return cmd
	}
	return strings.TrimPrefix(cmd, "sudo ") + "   (run as root; there is no sudo here)"
}

func sudoRunwispFor(exe string, args ...string) string {
	name := "runwisp"
	if exe != "" && !sudoFinds(filepath.Dir(exe)) {
		name = exe
	}
	words := []string{"sudo", textutil.ShellWord(name)}
	for _, a := range args {
		words = append(words, textutil.ShellWord(a))
	}
	return strings.Join(words, " ")
}

// sudoForwardedEnv are the settings a re-run under sudo keeps, as sudo resets the
// environment. Secrets are left out on purpose: they would sit on sudo's command
// line, which every user can read in ps.
var sudoForwardedEnv = []string{
	"RUNWISP_CONFIG", "RUNWISP_DATA", "RUNWISP_HOST", "RUNWISP_PORT", "RUNWISP_BASE_PATH", "RUNWISP_TLS",
	"RUNWISP_LOG_LEVEL", "RUNWISP_LOG_FORMAT", "RUNWISP_LOG_OUTPUT", "SSH_CONNECTION",
}

// sudoArgv re-runs this invocation as root by absolute path, with sudoForwardedEnv
// passed as VAR=value assignments.
func sudoArgv(sudo, exe string, args, environ []string) []string {
	argv := []string{sudo}
	for _, kv := range environ {
		if name, _, _ := strings.Cut(kv, "="); slices.Contains(sudoForwardedEnv, name) {
			argv = append(argv, kv)
		}
	}
	argv = append(argv, exe)
	return append(argv, args...)
}

// reexecAsRoot replaces this process with the same command under sudo. It returns
// only when there is no sudo or exec failed.
func reexecAsRoot(stderr io.Writer, why string) error {
	sudo, err := exec.LookPath("sudo")
	if err != nil {
		return nil
	}
	exe, err := update.Executable()
	if err != nil {
		return nil
	}
	fmt.Fprintf(stderr, "%s Re-running with sudo…\n", why)
	err = syscall.Exec(sudo, sudoArgv(sudo, exe, os.Args[1:], os.Environ()), os.Environ())
	return fmt.Errorf("re-run with sudo: %w", err)
}

// elevateOnLinux re-runs through sudo when not root on Linux. Elsewhere, or
// without sudo, it returns nil and the command's own needs-root answer stands.
func elevateOnLinux(stderr io.Writer, why string) error {
	if runtime.GOOS != "linux" || os.Geteuid() == 0 {
		return nil
	}
	return reexecAsRoot(stderr, why)
}

// sudoSystemRunwisp names the binary the installed unit runs, not this one, which
// may be a stale copy sudo can't find.
func sudoSystemRunwisp(args ...string) string {
	if unit, ok := installedUnitArgs(); ok {
		return sudoRunwispFor(unit.Binary, args...)
	}
	return sudoRunwisp(args...)
}

// installedUnitArgs reads the settings the installed system unit runs with, which
// any user can do. ok is false when there is no unit or it isn't ours.
func installedUnitArgs() (autostart.InstallOptions, bool) {
	body, err := os.ReadFile(systemUnitFile)
	if err != nil {
		return autostart.InstallOptions{}, false
	}
	return autostart.ParseExecStart(body)
}
