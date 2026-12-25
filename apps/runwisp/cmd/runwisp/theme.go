// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	lipglossv2 "charm.land/lipgloss/v2"
	"github.com/charmbracelet/fang"
	"github.com/runwisp/runwisp/apps/runwisp/internal/clilog"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

// This file maps uikit's palette onto the CLI surfaces that can't reach it.
// Never declare a colour here; pick one from internal/tui/uikit/theme.go.

// brandColorScheme overrides only the accents of fang's default scheme. Titles
// get a light/dark pair because the TUI's bright teal washes out on a white
// terminal. ErrorHeader stays default, as handleCLIError renders errors.
func brandColorScheme(c lipglossv2.LightDarkFunc) fang.ColorScheme {
	cs := fang.DefaultColorScheme(c)
	cs.Title = c(uikit.ColorPrimaryDim, uikit.ColorPrimary)
	cs.Command = cs.Title
	cs.Program = uikit.ColorTermAccent
	cs.Flag = uikit.ColorTermAccent
	return cs
}

var logColors = clilog.LevelColors{
	Dim:   uikit.ColorTermMuted,
	Info:  uikit.ColorTermAccent,
	Warn:  uikit.ColorTermWarning,
	Error: uikit.ColorTermDanger,
}

// configureLogs is clilog.Configure with uikit's colours. Every caller goes
// through here so no log setup ends up uncoloured.
func configureLogs(opts clilog.Options) {
	opts.Colors = logColors
	clilog.Configure(opts)
}
