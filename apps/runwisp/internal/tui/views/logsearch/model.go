// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package logsearch is the TUI overlay for the task-wide log-search feature.
// It owns input state, kicks off REST calls through the supplied client, and
// renders a flat scrollable hit list. Selecting a hit fires a Bubble Tea
// message that the parent model translates into "open this run, scroll to
// that line".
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
	// maxVisibleHits caps the rendered result list. Hits beyond this are
	// still in the model; the user can scroll to them.
	maxVisibleHits = 12
)

// SelectMsg fires when the user presses Enter on a hit. The parent model
// opens the run and asks the pane to highlight the line. Line is the 1-based
// number the log gutter shows (hits carry the 0-based line index).
type SelectMsg struct {
	TaskName string
	RunID    string
	Line     int64
}

// resultsMsg carries the API response back into the Bubble Tea Update loop.
type resultsMsg struct {
	hits []server.LogSearchHit
	err  error
}

// Model is the search overlay's state. Owned by the root TUI Model; one
// instance per "search session" — destroyed on Esc.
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

	// lastSearched is the most recently dispatched search. Enter runs a new
	// search while the query or a toggle differs from it, and selects the
	// highlighted hit once they match, so the deep-link path is reachable
	// without blurring the (always-focused) input.
	lastSearched apiclient.SearchLogsOptions
}

// New creates a fresh overlay for the given task.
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

// SelectedHit returns the highlighted result, if any.
func (m *Model) SelectedHit() *server.LogSearchHit {
	if len(m.hits) == 0 {
		return nil
	}
	h := m.hits[m.cursor]
	return &h
}

// Update consumes one key event. Returns the new model and an optional
// command (an async search request, or a SelectMsg when the user picks a
// hit). It does NOT consume keys it cannot interpret (e.g. window resizes)
// — the parent's Update routes those.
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

// handleResults folds an async search response back into the model.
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

// handleKey processes the overlay's key bindings. The handled flag reports
// whether the key was consumed; when false the caller forwards the message to
// the text input.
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

// searchOptions is the search the overlay's input and toggles describe.
func (m Model) searchOptions() apiclient.SearchLogsOptions {
	return apiclient.SearchLogsOptions{Query: m.input.Value(), Regex: m.regex, CaseSensitive: m.caseSensitive}
}

// handleEnter fires a new search whenever the query or a toggle has changed
// since the last one dispatched, and otherwise selects the highlighted hit.
// Keying on them (rather than input focus, which never clears) keeps both the
// search and the deep-link select reachable from the same always-focused input.
func (m Model) handleEnter() (Model, tea.Cmd) {
	if m.input.Value() == "" {
		return m, nil
	}
	if m.searchOptions() != m.lastSearched {
		return m.startSearch()
	}
	if h := m.SelectedHit(); h != nil {
		return m, func() tea.Msg {
			return SelectMsg{TaskName: m.taskName, RunID: h.RunID, Line: h.N + 1}
		}
	}
	return m, nil
}

// startSearch fires off a search and returns the model with loading=true
// plus the async command.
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
