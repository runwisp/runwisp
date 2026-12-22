// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/chatpane"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func chatRun(id string) *model.Run {
	return &model.Run{ID: id, TaskName: "t1", ChatID: new("1"), Status: model.PhaseEnded, EndReason: new(model.ReasonSuccess)}
}

func openChat(t *testing.T) Model {
	t.Helper()
	m := newTestModel(nil)
	m.width, m.height, m.ready = 100, 30, true
	m.panelFocus = uikit.PanelMain
	m.openExecView(chatRun("1"))
	require.True(t, m.execView.ShowsChat())
	return m
}

func TestChat_ShowsInPlaceOfTheLog(t *testing.T) {
	m := openChat(t)
	assert.Contains(t, ansi.Strip(m.View().Content), "Loading the chat")

	m, _ = press(t, m, tea.KeyPressMsg{Code: 'c', Text: "c"})
	assert.False(t, m.execView.ShowsChat())
	m, _ = press(t, m, tea.KeyPressMsg{Code: 'c', Text: "c"})
	assert.True(t, m.execView.ShowsChat())

	m, _ = press(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	assert.Nil(t, m.execView)
}

func TestChat_FollowsItsNextTurn(t *testing.T) {
	m := openChat(t)
	chat := m.execView.Chat

	updated, _ := m.Update(chatpane.TurnMsg{Run: *chatRun("3"), After: "2"})
	m = updated.(Model)
	assert.Equal(t, "1", m.execView.RunID(), "an older turn stays open")

	updated, _ = m.Update(chatpane.TurnMsg{Run: *chatRun("3"), After: "1"})
	m = updated.(Model)
	assert.Equal(t, "3", m.execView.RunID())
	assert.Same(t, chat, m.execView.Chat, "what is typed and open survives")

	m.closeExecView()
	updated, _ = m.Update(chatpane.TurnMsg{Run: *chatRun("4")})
	assert.Nil(t, updated.(Model).execView, "a closed chat stays closed")
}

// A search hit is a line of the log, so the chat must not cover it.
func TestChat_SearchHitOpensTheLog(t *testing.T) {
	m := newTestModel(nil)
	m.pendingHighlight, m.pendingHighlightRun = 5, "1"
	m.openExecView(chatRun("1"))
	assert.NotNil(t, m.execView.Chat)
	assert.False(t, m.execView.ShowsChat())
}

// "Sent when Claude is done" holds wherever the operator goes meanwhile.
func TestChat_KeepsWhatIsNotSent(t *testing.T) {
	m := openChat(t)
	m.closeExecView()
	assert.Empty(t, m.unsentChats, "nothing was written")

	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(server.ChatBody{Turns: []server.ChatTurn{{Run: *chatRun("1")}}})
	}))
	defer daemon.Close()
	m.streams.client = apiclient.New(daemon.URL, "")
	load := m.openExecView(chatRun("1"))
	require.NotNil(t, load)
	chat := m.execView.Chat
	chat.Update(chat.Load()())
	chat.HandleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	chat.HandleKey(tea.KeyPressMsg{Code: 'q', Text: "q"})
	require.True(t, chat.Unsent())
	m.closeExecView()
	assert.Len(t, m.unsentChats, 1)

	m.openExecView(chatRun("3"))
	assert.Same(t, chat, m.execView.Chat)
	assert.Empty(t, m.unsentChats)
}
