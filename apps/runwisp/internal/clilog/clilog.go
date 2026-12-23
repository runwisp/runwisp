// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package clilog decides how the CLI and daemon write logs: slog handler, level,
// timestamps and when to use color. It must not depend on internal/tui.
package clilog

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"

	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
	"golang.org/x/term"
)

type Format string

const (
	FormatAuto Format = "auto"
	FormatText Format = "text"
	FormatJSON Format = "json"
)

type Options struct {
	Level  slog.Level
	Format Format
	// Output defaults to os.Stderr when nil.
	Output io.Writer
	// DaemonMode puts a timestamp on every line and allows color on a terminal.
	// Under systemd the timestamp is left out, since the journal adds its own.
	// JSON always has one.
	DaemonMode bool
	// TUIMode is output for the TUI debug panel: no timestamps, and no color,
	// since the TUI renders its own.
	TUIMode bool
	// Colors comes from the caller; see LevelColors.
	Colors LevelColors
}

var (
	mu   sync.Mutex
	base Options

	// Detected once: the process's stderr never changes.
	stderrTTY = term.IsTerminal(int(os.Stderr.Fd()))
	noColor   = os.Getenv("NO_COLOR") != ""
)

// Configure installs the slog default logger. The last call wins.
func Configure(opts Options) {
	mu.Lock()
	defer mu.Unlock()
	base = opts
	applyHandler(opts)
}

// SetOutput redirects log output to w and keeps the last Configure's options.
func SetOutput(w io.Writer) {
	mu.Lock()
	defer mu.Unlock()
	base.Output = w
	applyHandler(base)
}

// FancyBanner reports whether to render the startup banner. Non-terminal and
// JSON output get plain summary lines, which keep Docker and journald logs clean.
func FancyBanner(f Format) bool {
	return f != FormatJSON && stderrTTY
}

// ParseLevel defaults to info when empty and rejects unknown values.
func ParseLevel(s string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return 0, fmt.Errorf("unknown log level %q (valid: debug, info, warn, error)", s)
}

// ParseFormat defaults to auto when empty and rejects unknown values.
func ParseFormat(s string) (Format, error) {
	switch Format(strings.ToLower(strings.TrimSpace(s))) {
	case "", FormatAuto:
		return FormatAuto, nil
	case FormatText:
		return FormatText, nil
	case FormatJSON:
		return FormatJSON, nil
	}
	return "", fmt.Errorf("unknown log format %q (valid: auto, text, json)", s)
}

func applyHandler(opts Options) {
	out := opts.Output
	if out == nil {
		out = os.Stderr
	}
	var h slog.Handler
	if opts.Format == FormatJSON {
		h = slog.NewJSONHandler(out, &slog.HandlerOptions{Level: opts.Level})
	} else {
		// lipgloss v2 always renders full ANSI, so the colorprofile.Writer is what
		// downsamples it for the real terminal.
		var colors *LevelColors
		if useColor(opts) {
			colors = &opts.Colors
		}
		h = newPrettyHandler(colorprofile.NewWriter(out, os.Environ()), opts.Level, includeTime(opts), colors)
	}
	slog.SetDefault(slog.New(h))
}

// useColor reports whether to emit color: only on an interactive terminal, and
// never with --log-format=text, NO_COLOR or in the TUI.
func useColor(opts Options) bool {
	return opts.Format == FormatAuto && stderrTTY && !noColor && !opts.TUIMode
}

// NewPlainWriter strips ANSI escapes before writing to w, so the colored daemon
// log can be mirrored into the ring buffer that remote TUI clients stream.
func NewPlainWriter(w io.Writer) io.Writer {
	return &plainWriter{w: w}
}

type plainWriter struct{ w io.Writer }

func (p *plainWriter) Write(b []byte) (int, error) {
	if !bytes.ContainsRune(b, 0x1b) {
		return p.w.Write(b)
	}
	if _, err := io.WriteString(p.w, ansi.Strip(string(b))); err != nil {
		return 0, err
	}
	return len(b), nil
}

func includeTime(opts Options) bool {
	if opts.Format == FormatJSON {
		return true
	}
	if opts.TUIMode || !opts.DaemonMode {
		return false
	}
	// systemd journal prepends its own timestamps; ours would be redundant.
	return os.Getenv("JOURNAL_STREAM") == ""
}
