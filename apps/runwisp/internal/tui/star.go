// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"bytes"
	"context"
	"os/exec"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/home"
)

// starEndpoint is the GitHub API path for the operator's star on the repo.
const starEndpoint = "user/starred/runwisp/runwisp"

// ghTimeout bounds each gh call so a hung network never leaves a command
// goroutine behind for the TUI's lifetime.
const ghTimeout = 10 * time.Second

// runGH runs the gh CLI and returns its stderr with the error.
//
// Indirected through a function variable like openBrowser: it reaches the
// developer's own GitHub account. The package's TestMain replaces it so no
// test can star (or even query) anything.
var runGH = runGHDefault

func runGHDefault(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), ghTimeout)
	defer cancel()
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "gh", args...) //NOSONAR: go:S4036 — gh is looked up on the operator's own PATH, like any shell would
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stderr.String(), err
}

// starStateMsg carries the star button's state, from the startup check or
// from a star attempt.
type starStateMsg home.Star

// checkStarCmd asks gh whether the operator has starred the repo. Starred
// hides the button; a 404 means gh works and can star it; anything else (no
// gh, not logged in, offline) keeps the plain open-in-browser button.
func checkStarCmd() tea.Msg {
	stderr, err := runGH("api", "--hostname", "github.com", starEndpoint)
	switch {
	case err == nil:
		return starStateMsg(home.StarHidden)
	case strings.Contains(stderr, "HTTP 404"):
		return starStateMsg(home.StarViaGH)
	}
	return starStateMsg(home.StarBrowser)
}

// starCmd returns what pressing the star button does in state star.
func starCmd(star home.Star) tea.Cmd {
	if star != home.StarViaGH {
		return func() tea.Msg { return browseMsg(home.RepoURL) }
	}
	return func() tea.Msg {
		if _, err := runGH("api", "--hostname", "github.com", "-X", "PUT", starEndpoint); err != nil {
			// gh could read but not star (token scope, network): let the
			// operator do it in the browser instead.
			return browseMsg(home.RepoURL)
		}
		return starStateMsg(home.StarStarred)
	}
}

func (m *Model) handleStarState(msg starStateMsg) {
	m.star = home.Star(msg)
	// Hidden while focused: drop the focus with it.
	if m.star == home.StarHidden {
		m.starFocused = false
	}
}
