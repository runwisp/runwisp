// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/home"
)

// stubGH replaces the gh CLI with fn for one test and records each call.
func stubGH(t *testing.T, fn func(args string) (string, error)) *[]string {
	t.Helper()
	var calls []string
	prev := runGH
	runGH = func(args ...string) (string, error) {
		joined := strings.Join(args, " ")
		calls = append(calls, joined)
		return fn(joined)
	}
	t.Cleanup(func() { runGH = prev })
	return &calls
}

func TestCheckStarCmd(t *testing.T) {
	cases := []struct {
		name   string
		stderr string
		err    error
		want   home.Star
	}{
		{"already starred", "", nil, home.StarHidden},
		{"not starred", "gh: Not Found (HTTP 404)", errors.New("exit 1"), home.StarViaGH},
		{"no gh or not logged in", "", errors.New("exec: \"gh\": not found"), home.StarBrowser},
	}
	for _, tc := range cases {
		stubGH(t, func(string) (string, error) { return tc.stderr, tc.err })
		assert.Equal(t, starStateMsg(tc.want), checkStarCmd(), tc.name)
	}
}

func TestStarCmd_StarsViaGHAndTurnsStarred(t *testing.T) {
	calls := stubGH(t, func(string) (string, error) { return "", nil })
	m := newTestModel(nil)
	m.star = home.StarViaGH
	m.width, m.height = 120, 40
	x := uikit.SidebarWidth + m.contentWidth() - 4
	_, cmd := m.handleHomePageClick(x, home.StarButtonY)
	msg := cmd()
	assert.Equal(t, starStateMsg(home.StarStarred), msg)
	assert.Equal(t, []string{"api --hostname github.com -X PUT user/starred/runwisp/runwisp"}, *calls)
	assert.Empty(t, takeBrowserOpens(t))

	m.handleStarState(msg.(starStateMsg))
	assert.Equal(t, home.StarStarred, m.star)
}

func TestStarCmd_FallsBackToBrowserWhenGHFails(t *testing.T) {
	stubCanOpenBrowser(t, false)
	stubGH(t, func(string) (string, error) { return "HTTP 403", errors.New("exit 1") })
	msg, ok := starCmd(home.StarViaGH)().(uikit.OpenBrowserMsg)
	assert.True(t, ok)
	assert.Equal(t, home.RepoURL, msg.URL)
}

func TestHandleStarState_HiddenDropsFocus(t *testing.T) {
	m := newTestModel(nil)
	m.starFocused = true
	m.handleStarState(starStateMsg(home.StarHidden))
	assert.False(t, m.starFocused)
	assert.False(t, home.StarButtonFits(m.contentWidth(), m.star))
}
