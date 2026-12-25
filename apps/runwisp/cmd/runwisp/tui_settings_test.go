// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/settings"
)

func TestTUISettings_RoundTrip(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	assert.Equal(t, settings.Values{}, loadTUISettings(), "nothing saved yet")

	want := settings.Values{Theme: "solarized-dark", LocalTime: true, TerminalMouse: true, Beep: true}
	require.NoError(t, saveTUISettings(want))
	assert.Equal(t, want, loadTUISettings())

	require.NoError(t, os.WriteFile(tuiSettingsFile(), []byte("theme = "), 0o600))
	assert.Equal(t, settings.Values{}, loadTUISettings(), "a broken file means the defaults")
}
