// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/netguard"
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

// openWebUI opens the browser with a launch ticket, or offers the URL to copy
// without a graphical session.
func (m *Model) openWebUI() tea.Cmd {
	return m.openLaunchURL("/")
}

// downloadExecLog opens the raw-log endpoint in the browser with a single-use
// launch ticket, with the same fallbacks as openWebUI.
func (m *Model) downloadExecLog() tea.Cmd {
	if m.currentRun() == nil {
		return nil
	}
	run := m.execView.Run
	if run.ID == "" {
		return nil
	}
	target := fmt.Sprintf("/api/runs/%s/log/raw", url.PathEscape(run.ID))
	return m.openLaunchURL(target)
}

// openLaunchURL opens target (a same-origin path, default "/") with a launch
// ticket. A ticket redeems into a full session, so when it would travel in clear
// text over the network, a confirm dialog comes first.
func (m *Model) openLaunchURL(target string) tea.Cmd {
	if m.launchTicketFunc == nil {
		return nil
	}
	if target == "" {
		target = "/"
	}
	base := m.info.WebURL()
	if isInsecureRemoteURL(base) {
		return m.showDangerConfirm(
			"Insecure connection",
			fmt.Sprintf("The Web UI at\n%s\nuses unencrypted HTTP. Opening it sends a single-use\nsession ticket in clear text over the network.\n\nContinue anyway?", base),
			m.launchBrowserCmd(base, target),
		)
	}
	return m.launchBrowserCmd(base, target)
}

// launchBrowserCmd mints a launch ticket and opens or offers the URL.
func (m *Model) launchBrowserCmd(base, target string) tea.Cmd {
	ticketFunc := m.launchTicketFunc
	return func() tea.Msg {
		ticket, err := ticketFunc()
		if err != nil {
			return uikit.OpenBrowserMsg{Err: err}
		}
		launchURL := fmt.Sprintf("%s/api/auth/launch-ticket?ticket=%s&redirect=%s",
			strings.TrimRight(base, "/"), ticket, url.QueryEscape(target))
		return browseMsg(launchURL)
	}
}

// isInsecureRemoteURL reports an http:// URL to a non-loopback host, where a
// launch ticket would be exposed on the network.
func isInsecureRemoteURL(base string) bool {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "http" {
		return false
	}
	return !netguard.IsLoopbackHost(u.Hostname())
}
