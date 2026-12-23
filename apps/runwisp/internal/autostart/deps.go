// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package autostart

import (
	"cmp"
	"io"
	"os"
	"os/user"
	"time"

	"golang.org/x/term"

	"github.com/runwisp/runwisp/apps/runwisp/internal/fingerprint"
)

// Deps holds the injected seams.
type Deps struct {
	FS       FileSystem
	Cmd      Runner
	Prompter Prompter
	Stdout   io.Writer

	Sleep func(time.Duration)

	Home string
	// User is the login name (for `loginctl enable-linger`).
	User        string
	XDGDataHome string
	XDGConfHome string

	WSL bool

	// Fingerprint is the suffix on the user unit name and launchd label, so
	// several RunWisp daemons on one host don't collide.
	Fingerprint string

	StdinIsTTY bool

	// Euid decides whether a system-wide systemctl call gets a "sudo" prefix:
	// minimal root images may not have sudo at all.
	Euid int
}

// DefaultDeps returns the production seams, reading home, user, XDG, WSL and
// TTY from the environment.
func DefaultDeps(stdout io.Writer, stdin *os.File, autoOK bool) (Deps, error) {
	u, err := user.Current()
	if err != nil {
		return Deps{}, err
	}
	// cloud-init and other provisioners run commands with no $HOME.
	home := cmp.Or(os.Getenv("HOME"), u.HomeDir)
	isTTY := stdin != nil && term.IsTerminal(int(stdin.Fd()))
	d := Deps{
		FS:          osFS{},
		Cmd:         execRunner{},
		Stdout:      stdout,
		Home:        home,
		User:        u.Username,
		XDGDataHome: os.Getenv("XDG_DATA_HOME"),
		XDGConfHome: os.Getenv("XDG_CONFIG_HOME"),
		WSL:         DetectWSLFromEnv(),
		Fingerprint: fingerprint.Generate(),
		StdinIsTTY:  isTTY,
		Euid:        os.Geteuid(),
		Sleep:       time.Sleep,
	}
	var stdinReader io.Reader = os.Stdin
	if stdin != nil {
		stdinReader = stdin
	}
	d.Prompter = NewStdioPrompter(stdinReader, stdout, isTTY, autoOK)
	return d, nil
}
