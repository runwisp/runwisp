// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/settings"
)

// settingsModel is on the Settings page at w x h and records what gets saved.
func settingsModel(t *testing.T, w, h int) (Model, *settings.Values) {
	t.Helper()
	t.Cleanup(func() { require.NoError(t, uikit.SetTheme(uikit.Themes[0])) })
	m := newTestModel(nil)
	m.info.Timezone = "Asia/Tokyo"
	m.applyLocation()
	var saved settings.Values
	m.saveSettings = func(v settings.Values) error { saved = v; return nil }
	m = step(m, tea.WindowSizeMsg{Width: w, Height: h})
	m.selectPage(uikit.PageSettings, "")
	m.View()
	return m, &saved
}

func step(m Model, msg tea.Msg) Model {
	next, _ := m.update(msg)
	return next.(Model)
}

// clickOn clicks the first line of the screen that has text.
func clickOn(t *testing.T, m Model, text string) Model {
	t.Helper()
	for y, line := range strings.Split(ansi.Strip(m.View().Content), "\n") {
		if strings.Contains(line, text) {
			return step(m, tea.MouseClickMsg{X: uikit.SidebarWidth + 8, Y: y, Button: tea.MouseLeft})
		}
	}
	require.Fail(t, "not on screen", text)
	return m
}

func TestSettings_KeysPickAndSave(t *testing.T) {
	m, saved := settingsModel(t, 120, 40)
	before := uikit.FillBg(1, uikit.ColorBg)

	m = step(m, keyMsgSpecial(tea.KeyDown))
	m = step(m, keyMsgSpecial(tea.KeyEnter))
	assert.Equal(t, "runwisp-light", saved.Theme)
	assert.NotEqual(t, before, uikit.FillBg(1, uikit.ColorBg), "repainted at once")

	for range 20 {
		m = step(m, keyMsgSpecial(tea.KeyDown))
	}
	step(m, keyMsgSpecial(tea.KeyEnter))
	assert.True(t, saved.Beep, "the last option")
}

func TestSettings_ClickPicks(t *testing.T) {
	// Short enough that the last options are below the fold until scrolled to.
	m, saved := settingsModel(t, 100, 16)
	m = clickOn(t, m, "High contrast light")
	assert.Equal(t, "high-contrast-light", saved.Theme)

	for range 10 {
		m = step(m, tea.MouseWheelMsg{X: 60, Y: 8, Button: tea.MouseWheelDown})
	}
	assert.Equal(t, tea.MouseModeAllMotion, m.View().MouseMode)
	m = clickOn(t, m, "select and copy text")
	assert.True(t, saved.TerminalMouse)
	assert.Equal(t, tea.MouseModeNone, m.View().MouseMode)
}

func TestSettings_TimeZone(t *testing.T) {
	m, saved := settingsModel(t, 120, 40)
	task := &model.Task{Timezone: "America/New_York"}
	assert.Equal(t, "Asia/Tokyo", m.loc.String())
	assert.Equal(t, "America/New_York", m.taskLoc(task).String())

	m = clickOn(t, m, "This computer")
	assert.True(t, saved.LocalTime)
	assert.Equal(t, time.Local, m.loc)
	assert.Equal(t, time.Local, m.taskLoc(task))
	assert.Equal(t, time.Local, m.execWindow.Location())
}

func TestSettings_SaveFailureShows(t *testing.T) {
	m, _ := settingsModel(t, 120, 40)
	m.saveSettings = func(settings.Values) error { return errors.New("read-only disk") }
	m = clickOn(t, m, "Solarized light")
	toast, _ := m.dialogs.FlashActive()
	assert.Contains(t, toast, "read-only disk")
}

func TestSettings_BeepsOncePerFailure(t *testing.T) {
	m, _ := settingsModel(t, 120, 40)
	event := func(kind string, n server.NotificationDTO) bool {
		data, err := json.Marshal(server.NotificationCreatedEvent{Notification: n, UnreadCount: 1})
		require.NoError(t, err)
		cmd := m.handleSSEEvent(apiclient.RunStreamEvent{Type: kind, Data: data})
		return cmd != nil && assert.IsType(t, tea.RawMsg{}, cmd())
	}
	failure := server.NotificationDTO{ID: "01A", Severity: "error", Count: 1}
	assert.False(t, event("notification.created", failure), "quiet by default")

	m.settings.Values.Beep = true
	failure.ID = "01B"
	assert.True(t, event("notification.created", failure))
	assert.False(t, event("notification.updated", failure), "the same failure again")
	failure.Count = 2
	assert.True(t, event("notification.updated", failure), "it failed once more")
	assert.False(t, event("notification.created", server.NotificationDTO{ID: "01C", Severity: "warn", Count: 1}))
}
