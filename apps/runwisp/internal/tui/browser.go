// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"

	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

// canOpenBrowser reports whether there is a graphical session, so false over SSH
// without forwarding, on headless servers and in containers. A var for tests.
var canOpenBrowser = canOpenBrowserDefault

func canOpenBrowserDefault() bool {
	switch runtime.GOOS {
	case "linux":
		return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
	case "darwin":
		return true
	default:
		return false
	}
}

// openBrowser is a var so tests never open a real window.
var openBrowser = openBrowserDefault

func openBrowserDefault(url string) error {
	var err error
	switch runtime.GOOS {
	case "linux":
		_, err = startReaped(exec.Command("xdg-open", url)) //NOSONAR: go:S4036 — the desktop opener is looked up on the operator's own PATH, like any shell would
	case "darwin":
		_, err = startReaped(exec.Command("open", url)) //NOSONAR: go:S4036 — the desktop opener is looked up on the operator's own PATH, like any shell would
	default:
		err = fmt.Errorf("unsupported platform: %s", runtime.GOOS)
	}
	return err
}

// startReaped starts cmd and waits for it in the background, so the exited opener
// doesn't linger as a zombie. The channel delivers Wait's result.
func startReaped(cmd *exec.Cmd) (<-chan error, error) {
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	return done, nil
}

// browseMsg opens url in a browser. Without one it carries just the URL, so the
// handler can fall back to the clipboard.
func browseMsg(url string) uikit.OpenBrowserMsg {
	if !canOpenBrowser() {
		return uikit.OpenBrowserMsg{URL: url}
	}
	if err := openBrowser(url); err != nil {
		return uikit.OpenBrowserMsg{URL: url, Err: err}
	}
	return uikit.OpenBrowserMsg{URL: url, BrowserOpened: true}
}
