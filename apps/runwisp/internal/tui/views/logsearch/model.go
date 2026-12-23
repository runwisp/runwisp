// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package logsearch is the TUI overlay that searches all logs of one task.
// Selecting a hit asks the parent model to open that run at that line.
package logsearch

import (
	"context"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

const (
	maxVisibleHits = 12
)

// SelectMsg fires on Enter on a hit. Line is the 1-based number the log gutter
// shows, while hits carry a 0-based index.
type SelectMsg struct {
	RunID string
	Line  int64
}

type resultsMsg struct {
	hits []server.LogSearchHit
	err  error
}

type Model struct {
	taskName      string
	input         textinput.Model
	regex         bool
	caseSensitive bool
	hits          []server.LogSearchHit
	cursor        int // selected hit index
	loading       bool
	errMsg        string
	client        *apiclient.Client

	// lastSearched is the last dispatched search. Enter searches again while the query
	// or a toggle differs from it, and otherwise selects the highlighted hit.
	lastSearched apiclient.SearchLogsOptions
}

func New(client *apiclient.Client, taskName string) Model {
	ti := textinput.New()
	ti.Placeholder = "Search…"
	ti.CharLimit = 1024
	ti.SetWidth(48)
	ti.SetStyles(uikit.InputStyles(uikit.ColorBg))
	ti.Focus()
	return Model{
		taskName: taskName,
		input:    ti,
		client:   client,
	}
}

func (m *Model) SelectedHit() *server.LogSearchHit {
	if len(m.hits) == 0 {
		return nil
	}
	h := m.hits[m.cursor]
	return &h
}

func (m Model) Update(msg tea.Msg) (Model, tea.Cmd) {
	switch msg := msg.(type) {
	case resultsMsg:
		return m.handleResults(msg), nil
	case tea.KeyPressMsg:
		if next, cmd, handled := m.handleKey(msg); handled {
			return next, cmd
		}
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return m, cmd
}

func (m Model) handleResults(msg resultsMsg) Model {
	m.loading = false
	if msg.err != nil {
		m.errMsg = msg.err.Error()
		m.hits = nil
		m.cursor = 0
		return m
	}
	m.errMsg = ""
	m.hits = msg.hits
	m.cursor = 0
	return m
}

// handleKey returns handled false for keys the text input should get.
func (m Model) handleKey(msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	switch msg.Keystroke() {
	case "enter":
		next, cmd := m.handleEnter()
		return next, cmd, true
	case "tab":
		m.regex = !m.regex
		return m, nil, true
	case "alt+c":
		m.caseSensitive = !m.caseSensitive
		return m, nil, true
	case "up":
		if m.cursor > 0 {
			m.cursor--
		}
		return m, nil, true
	case "down":
		if m.cursor < len(m.hits)-1 {
			m.cursor++
		}
		return m, nil, true
	}
	return m, nil, false
}

func (m Model) searchOptions() apiclient.SearchLogsOptions {
	return apiclient.SearchLogsOptions{Query: m.input.Value(), Regex: m.regex, CaseSensitive: m.caseSensitive}
}

// handleEnter goes by lastSearched rather than input focus, which never clears.
func (m Model) handleEnter() (Model, tea.Cmd) {
	if m.input.Value() == "" {
		return m, nil
	}
	if m.searchOptions() != m.lastSearched {
		return m.startSearch()
	}
	if h := m.SelectedHit(); h != nil {
		return m, func() tea.Msg {
			return SelectMsg{RunID: h.RunID, Line: h.N + 1}
		}
	}
	return m, nil
}

func (m Model) startSearch() (Model, tea.Cmd) {
	m.loading = true
	m.errMsg = ""
	m.lastSearched = m.searchOptions()
	return m, func() tea.Msg {
		body, err := m.client.SearchLogs(context.Background(), m.taskName, m.lastSearched)
		if err != nil {
			return resultsMsg{err: err}
		}
		return resultsMsg{hits: body.Items}
	}
}
