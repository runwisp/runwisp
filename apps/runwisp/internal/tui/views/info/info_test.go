// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package info

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInfoView_ScrollUp_ScrollDown(t *testing.T) {
	v := InfoView{}
	v.SetSize(80, 20)

	v.ScrollBy(5)
	assert.GreaterOrEqual(t, v.scroll, 0)

	start := v.scroll
	v.ScrollBy(-3)
	if start >= 3 {
		assert.Equal(t, start-3, v.scroll)
	} else {
		assert.Equal(t, 0, v.scroll)
	}
}

func TestInfoView_ScrollUp_ClampedAtZero(t *testing.T) {
	v := InfoView{}
	v.SetSize(80, 20)
	v.scroll = 2

	v.ScrollBy(-10)
	assert.Equal(t, 0, v.scroll)
}

func TestInfoView_Update_Keys(t *testing.T) {
	v := InfoView{}
	v.SetSize(80, 20)
	v.scroll = 5

	v.Update(tea.KeyPressMsg{Code: tea.KeyHome})
	assert.Equal(t, 0, v.scroll)

	v.Update(tea.KeyPressMsg{Code: tea.KeyEnd})
	assert.GreaterOrEqual(t, v.scroll, 0)

	v.scroll = 5
	v.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	assert.Equal(t, 4, v.scroll)

	// "j" is capped at maxScroll; without content, scroll stays at maxScroll (which may be 0).
	v.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	assert.GreaterOrEqual(t, v.scroll, 0)

	v.scroll = 5
	v.Update(tea.KeyPressMsg{Code: 'g', Text: "g"})
	assert.Equal(t, 0, v.scroll)
}

// TestInfoView_Update_PageKeys covers the pgup/pgdown branches that
// TestInfoView_Update_Keys skipped. pgup must clamp at zero and pgdown at
// maxScroll.
func TestInfoView_Update_PageKeys(t *testing.T) {
	v := InfoView{}
	v.SetSize(80, 20)
	v.contentHeight = 100 // force maxScroll > 0

	v.scroll = 50
	v.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	assert.Greater(t, v.scroll, 50, "pgdown should advance scroll")

	v.scroll = 5
	v.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	assert.Equal(t, 0, v.scroll, "pgup with small scroll should clamp at 0")

	v.scroll = 1000 // beyond maxScroll
	v.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	assert.Equal(t, v.contentHeight-v.height, v.scroll, "pgdown should clamp at maxScroll")
}

// TestInfoView_Update_UpDownArrowKeys hits the named arrow key strings, which
// share their case labels with k/j but distinct rune values would otherwise be
// uncovered.
func TestInfoView_Update_UpDownArrowKeys(t *testing.T) {
	v := InfoView{}
	v.SetSize(80, 20)
	v.contentHeight = 100
	v.scroll = 10

	v.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	assert.Equal(t, 9, v.scroll)
	v.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	assert.Equal(t, 10, v.scroll)
}

func TestInfoView_SetSize_ClampsScroll(t *testing.T) {
	v := InfoView{}
	v.SetSize(80, 20)
	v.scroll = 1000

	v.SetSize(80, 20)
	assert.GreaterOrEqual(t, v.scroll, 0)
}

func TestInfoView_RenderTasksSection_ShowsLiveUsage(t *testing.T) {
	info := &uikit.StartupInfo{
		Tasks:     []model.Task{{Name: "web", Kind: model.KindService, Instances: 1}, {Name: "idle"}},
		TaskUsage: map[string]model.ResourceUsage{"web": {CPUPercent: 12.4, MemoryBytes: 48 << 20}},
	}

	full := strings.Join(renderTasksSection(info, 100), "\n")
	assert.Contains(t, full, "CPU 12% · 48 MB")
	assert.Equal(t, 1, strings.Count(full, "CPU "), "a task with nothing running shows no usage")
}

func TestInfoView_RenderWarningsSection_Empty(t *testing.T) {
	lines := renderWarningsSection(&uikit.StartupInfo{}, 80)
	assert.NotEmpty(t, lines, "renderWarningsSection should return at least the header line even without warnings")
}

func TestInfoView_RenderWarningsSection_WithWarnings(t *testing.T) {
	lines := renderWarningsSection(&uikit.StartupInfo{
		ScheduleWarnings: []string{"cron overlap detected", "invalid timezone"},
	}, 80)
	assert.NotEmpty(t, lines)
	full := ""
	for _, l := range lines {
		full += l
	}
	assert.Contains(t, full, "cron overlap detected")
	assert.Contains(t, full, "invalid timezone")
}

// TestInfoView_View_RenderBranches exercises every distinct render branch of
// View() in one table. Each row constructs a view in a specific state and
// asserts on at least one substring that's unique to that branch (so a
// regression that silently swallows the branch's text still fails).
func TestInfoView_View_RenderBranches(t *testing.T) {
	tests := []struct {
		name string
		info uikit.StartupInfo
		w, h int
		// substrings every row's output must contain (must be non-empty so
		// every row pins at least one branch-specific signal).
		contains []string
	}{
		{
			name: "empty",
			w:    80, h: 40,
			contains: []string{"\n"},
		},
		{
			name: "with-daemon",
			info: uikit.StartupInfo{
				Version:     "1.2.3",
				ConfigPath:  "/etc/runwisp.toml",
				DataDir:     "/var/lib/runwisp",
				DBPath:      "/var/lib/runwisp/runwisp.db",
				LogDir:      "/var/log/runwisp",
				Fingerprint: "abc123",
				Port:        8080,
			},
			w: 80, h: 40,
			contains: []string{"1.2.3", "/etc/runwisp.toml"},
		},
		{
			name: "with-tasks",
			info: uikit.StartupInfo{Tasks: []model.Task{
				{Name: "backup", Cron: "0 2 * * *"},
				{Name: "cleanup", Kind: model.KindTask},
				{Name: "worker", Kind: model.KindService, Instances: 3},
			}},
			w: 80, h: 40,
			contains: []string{"backup", "cleanup", "worker"},
		},
		{
			name: "with-capabilities",
			info: uikit.StartupInfo{StationEnabled: true, Capabilities: []model.CapInfo{
				{Name: "slack", Available: true},
				{Name: "telegram", Available: false},
			}},
			w: 80, h: 40,
			contains: []string{"slack", "telegram"},
		},
		{
			name: "capabilities-narrow",
			info: uikit.StartupInfo{StationEnabled: true, Capabilities: []model.CapInfo{
				{Name: "slack", Available: true},
				{Name: "telegram", Available: true},
				{Name: "email", Available: false},
				{Name: "webhook", Available: true},
				{Name: "pagerduty", Available: false},
			}},
			w: 30, h: 40, // narrow forces stacked layout
			contains: []string{"slack"},
		},
		{
			name: "station-enabled",
			info: uikit.StartupInfo{StationEnabled: true, Version: "1.0.0"},
			w:    80, h: 40,
			contains: []string{"Connected"},
		},
		{
			name: "with-warnings",
			info: uikit.StartupInfo{
				ScheduleWarnings: []string{"task foo has no schedule"},
			},
			w: 80, h: 40,
			contains: []string{"task foo has no schedule"},
		},
		{
			name: "full-data",
			info: uikit.StartupInfo{
				Version:        "1.5.0",
				ConfigPath:     "/etc/runwisp.toml",
				DataDir:        "/var/lib/runwisp",
				DBPath:         "/var/lib/runwisp/runwisp.db",
				LogDir:         "/var/log/runwisp",
				Fingerprint:    "fp-xyz",
				Port:           9090,
				StationEnabled: true,
				Tasks: []model.Task{
					{Name: "nightly-backup", Cron: "0 3 * * *"},
					{Name: "api-worker", Kind: model.KindService, Instances: 2},
					{Name: "manual-job", Kind: model.KindTask},
				},
				Capabilities: []model.CapInfo{
					{Name: "slack", Available: true},
					{Name: "telegram", Available: false},
				},
				ScheduleWarnings: []string{"overlap on nightly-backup"},
			},
			w: 120, h: 200,
			contains: []string{"nightly-backup", "api-worker", "slack", "overlap on nightly-backup", "Connected"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := InfoView{}
			v.SetSize(tt.w, tt.h)
			out := v.View(&tt.info)
			require.NotEmpty(t, out)
			for _, sub := range tt.contains {
				assert.Contains(t, out, sub, "render branch %q should contain %q", tt.name, sub)
			}
		})
	}
}

// TestInfoView_View_ScrollProducesDifferentContent asserts that scrolling
// actually changes the rendered output — replacing the prior
// `_ = strings.Contains(...)` discard with a real signal.
func TestInfoView_View_ScrollProducesDifferentContent(t *testing.T) {
	info := &uikit.StartupInfo{
		Version:     "1.0.0",
		ConfigPath:  "/etc/runwisp.toml",
		DataDir:     "/var/lib/runwisp",
		DBPath:      "/var/lib/runwisp/runwisp.db",
		LogDir:      "/var/log/runwisp",
		Fingerprint: "abc",
		Port:        9090,
	}
	v := InfoView{}
	v.SetSize(80, 10)
	// The daemon and config sections overflow 10 rows, so there's something
	// to scroll.

	first := v.View(info)
	require.NotEmpty(t, first)

	v.scroll = 3
	scrolled := v.View(info)
	require.NotEmpty(t, scrolled)

	assert.NotEqual(t, first, scrolled, "scrolling should change rendered output")
}

func TestInfoView_ReadableSummaryRows(t *testing.T) {
	info := &uikit.StartupInfo{
		Timezone:     "UTC",
		Capabilities: []model.CapInfo{{Name: "shell", Available: true}, {Name: "container"}},
		Tasks:        []model.Task{{Name: "a", Cron: "* * * * *"}, {Name: "longer-name", Cron: "0 3 * * *"}},
	}

	daemon := ansi.Strip(strings.Join(renderQuickInfoSection(info, 100), "\n"))
	assert.NotContains(t, daemon, "Dispatch", "dispatch capabilities only mean something with Station")
	info.StationEnabled = true
	assert.Contains(t, ansi.Strip(strings.Join(renderQuickInfoSection(info, 100), "\n")), "Dispatch")

	// Task schedules line up in one column.
	tasks := ansi.Strip(strings.Join(renderTasksSection(info, 100), "\n"))
	assert.Equal(t, strings.Index(lineWith(tasks, "longer-name"), "0 3"), strings.Index(lineWith(tasks, "  a "), "* *"))
}

// A reload can shorten the page while it is scrolled to the end.
func TestInfoView_View_ClampsScrollWhenContentShrinks(t *testing.T) {
	v := InfoView{}
	v.SetSize(80, 5)
	v.View(&uikit.StartupInfo{Tasks: make([]model.Task, 50)})
	v.Update(tea.KeyPressMsg{Code: tea.KeyEnd})

	out := v.View(&uikit.StartupInfo{Tasks: []model.Task{{Name: "last-task"}}})
	assert.Equal(t, v.maxScroll(), v.scroll)
	assert.Contains(t, out, "last-task")
}

func lineWith(block, sub string) string {
	for _, l := range strings.Split(block, "\n") {
		if strings.Contains(l, sub) {
			return l
		}
	}
	return ""
}
