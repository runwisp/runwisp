// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package tui is the interactive terminal UI. It talks to the daemon over its
// API, whether the daemon runs in this process or another.
package tui

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

// The banner prints on the terminal's own background, so it takes the shades that
// are safe on light and dark.
var (
	brandStyle = lipgloss.NewStyle().Foreground(uikit.ColorTermAccent).Bold(true)
	dimStyle   = lipgloss.NewStyle().Foreground(uikit.ColorTermMuted)
	okMark     = lipgloss.NewStyle().Foreground(uikit.ColorTermSuccess)
	warnStyle  = lipgloss.NewStyle().Foreground(uikit.ColorTermWarning)
	urlStyle   = lipgloss.NewStyle().Foreground(uikit.ColorTermAccent).Bold(true)
	boldStyle  = lipgloss.NewStyle().Bold(true)
)

// StartTUI runs the TUI until the user quits. A nil debugWriter means the daemon
// runs in another process. The error is the TUI's own, or a failed daemon
// shutdown from the quit dialog.
func StartTUI(cfg TUIConfig, debugWriter *DebugLogWriter) error {
	if uikit.SetTheme(cmp.Or(cfg.Settings.Theme, uikit.Themes[0])) != nil {
		cfg.Settings.Theme = "" // saved by a newer version
	}
	m := NewModel(cfg)
	m.outOfProcess = debugWriter == nil

	p := tea.NewProgram(m)

	if debugWriter != nil {
		// Send blocks until p.Run starts below, so the flush can't run inline.
		go debugWriter.SetProgram(p)
	}

	// Kill the program on SIGTERM so main() returns normally and Go can flush
	// GOCOVERDIR data. That is a requested exit, not a TUI failure.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM)
	defer func() { signal.Stop(sigCh); close(sigCh) }()
	var terminated atomic.Bool
	go func() {
		if _, ok := <-sigCh; ok {
			terminated.Store(true)
			p.Kill()
		}
	}()

	finalModel, err := p.Run()
	if errors.Is(err, tea.ErrProgramKilled) && !errors.Is(err, tea.ErrProgramPanic) && terminated.Load() {
		return nil
	}
	if err != nil {
		return err
	}
	if fm, ok := finalModel.(Model); ok {
		return fm.ShutdownErr()
	}
	return nil
}

const (
	fieldPad = 14
	taskPad  = 36
)

func PrintStartup(info uikit.StartupInfo) {
	printStartupTo(os.Stderr, info)
}

// printStartupTo wraps w in a colorprofile.Writer, because lipgloss v2 always
// renders full ANSI. NO_COLOR and non-terminal output are downgraded there.
func printStartupTo(w io.Writer, info uikit.StartupInfo) {
	w = colorprofile.NewWriter(w, os.Environ())
	fmt.Fprintln(w)
	fmt.Fprintf(w, "  %s %s %s\n",
		brandStyle.Render("⟡"),
		brandStyle.Render("RunWisp"),
		dimStyle.Render("v"+info.Version),
	)
	fmt.Fprintf(w, "    %s\n", dimStyle.Render(runtime.GOOS+"/"+runtime.GOARCH))
	fmt.Fprintln(w)

	// The database and logs live under Data, so the banner names only that.
	printDotField(w, "Config", info.ConfigPath)
	printDotField(w, "Data", info.DataDir)
	if info.Name != "" {
		printDotField(w, "Name", info.Name)
	}
	if info.Fingerprint != "" {
		printDotField(w, "Fingerprint", info.Fingerprint)
	}
	if info.TLSFingerprint != "" {
		printDotField(w, "TLS cert", "sha256:"+info.TLSFingerprint)
	}
	if info.Timezone != "" {
		tz := info.Timezone
		if info.TimezoneSource != "" {
			tz = fmt.Sprintf("%s (%s)", info.Timezone, info.TimezoneSource)
		}
		printDotField(w, "Timezone", tz)
	}
	fmt.Fprintln(w)

	printCapabilitiesSection(w, info.Capabilities)
	printTasksSection(w, info.Tasks)

	if info.CrashedRuns > 0 {
		fmt.Fprintf(w, "  %s\n",
			warnStyle.Render(fmt.Sprintf("Marked %d crashed runs from previous session", info.CrashedRuns)),
		)
	}

	printPendingRunsSection(w, info.PendingRuns)

	if info.CatchUpTriggered > 0 {
		fmt.Fprintf(w, "  %s\n",
			warnStyle.Render(fmt.Sprintf("Triggered %d catch-up runs for missed cron ticks", info.CatchUpTriggered)),
		)
		fmt.Fprintln(w)
	}

	for _, warn := range info.InitWarnings {
		fmt.Fprintf(w, "  %s %s\n", warnStyle.Render("⚠"), warn)
	}
	for _, warn := range info.ScheduleWarnings {
		fmt.Fprintf(w, "  %s %s\n", warnStyle.Render("⚠"), warn)
	}
	if len(info.InitWarnings)+len(info.ScheduleWarnings) > 0 {
		fmt.Fprintln(w)
	}

	// Never print the plaintext password: whatever captures stderr (journald, log
	// shippers) would see it.
	if info.PasswordEphemeral && info.Port > 0 {
		fmt.Fprintf(w, "  %s\n", dimStyle.Render("🔑  Ephemeral password generated in memory."))
		fmt.Fprintf(w, "    %s\n", dimStyle.Render("Run `runwisp password` to retrieve it, or open Home in the TUI."))
		fmt.Fprintln(w)
	}

	if info.ListenURL != "" {
		fmt.Fprintf(w, "  Listening on %s\n", urlStyle.Render(info.ListenURL))
	}
	if info.Headless {
		fmt.Fprintf(w, "  %s\n", dimStyle.Render("Press Ctrl+C to stop."))
	}

	fmt.Fprintln(w)
}

func printCapabilitiesSection(w io.Writer, capabilities []model.CapInfo) {
	var caps []string
	for _, c := range capabilities {
		if c.Available {
			caps = append(caps, okMark.Render("✓")+" "+c.Name)
		} else {
			caps = append(caps, dimStyle.Render("–")+" "+dimStyle.Render(c.Name))
		}
	}
	fmt.Fprintf(w, "  %s\n", strings.Join(caps, "   "))
	fmt.Fprintln(w)
}

func printTasksSection(w io.Writer, tasks []model.Task) {
	if len(tasks) == 0 {
		return
	}
	fmt.Fprintf(w, "  %s\n", boldStyle.Render("Tasks"))
	last := len(tasks) - 1
	for i, task := range tasks {
		prefix := "├─"
		if i == last {
			prefix = "└─"
		}
		schedule := uikit.ScheduleLabel(&task)
		dots := strings.Repeat("·", max(2, taskPad-len(task.Name)))
		fmt.Fprintf(w, "  %s %s %s %s\n",
			dimStyle.Render(prefix),
			boldStyle.Render(task.Name),
			dimStyle.Render(dots),
			dimStyle.Render(schedule),
		)
	}
	fmt.Fprintln(w)
}

func printPendingRunsSection(w io.Writer, pr uikit.PendingRunsSummary) {
	if pr.Total == 0 {
		return
	}
	var parts []string
	if pr.Resumed > 0 {
		parts = append(parts, fmt.Sprintf("%d resumed", pr.Resumed))
	}
	if pr.Queued > 0 {
		parts = append(parts, fmt.Sprintf("%d re-queued", pr.Queued))
	}
	if pr.Skipped > 0 {
		parts = append(parts, fmt.Sprintf("%d skipped", pr.Skipped))
	}
	if pr.Failed > 0 {
		parts = append(parts, fmt.Sprintf("%d failed", pr.Failed))
	}
	fmt.Fprintf(w, "  %s  %s\n",
		dimStyle.Render("Pending runs"),
		strings.Join(parts, dimStyle.Render(" · ")),
	)
	fmt.Fprintln(w)
}

func printDotField(w io.Writer, label, value string) {
	dots := strings.Repeat("·", max(1, fieldPad-len(label)))
	fmt.Fprintf(w, "  %s %s %s\n",
		dimStyle.Render(label),
		dimStyle.Render(dots),
		value,
	)
}

func PrintShutdownComplete() {
	w := os.Stderr
	fmt.Fprintf(w, "  %s Goodbye!\n\n", okMark.Render("✓"))
}
