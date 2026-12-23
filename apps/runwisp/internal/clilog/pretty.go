// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package clilog

import (
	"context"
	"image/color"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
)

// LevelColors is passed in by the caller from the uikit palette, since clilog
// can't import internal/tui.
type LevelColors struct {
	Dim, Info, Warn, Error color.Color // Dim also paints the DEBUG label
}

type prettyStyles struct {
	dim, msg, info, warn, err lipgloss.Style
}

// prettyHandler renders a human-readable line, colored or plain:
//
//	2026-06-27 14:53:41 [INFO] ready, listening url=http://127.0.0.1:9477
type prettyHandler struct {
	w  io.Writer
	mu *sync.Mutex // shared across WithAttrs/WithGroup clones; serializes writes

	level       slog.Leveler
	includeTime bool
	color       bool
	st          prettyStyles

	groupPrefix  string // accumulated "a.b." prefix from WithGroup
	preformatted string // attrs accrued via WithAttrs, already rendered
}

// newPrettyHandler builds a pretty handler; nil colors means plain output.
func newPrettyHandler(w io.Writer, level slog.Leveler, includeTime bool, colors *LevelColors) *prettyHandler {
	h := &prettyHandler{w: w, mu: &sync.Mutex{}, level: level, includeTime: includeTime}
	if colors != nil {
		h.color = true
		h.st = prettyStyles{
			dim:  lipgloss.NewStyle().Foreground(colors.Dim),
			msg:  lipgloss.NewStyle().Bold(true),
			info: lipgloss.NewStyle().Foreground(colors.Info),
			warn: lipgloss.NewStyle().Foreground(colors.Warn),
			err:  lipgloss.NewStyle().Foreground(colors.Error),
		}
	}
	return h
}

func (h *prettyHandler) Enabled(_ context.Context, l slog.Level) bool {
	return l >= h.level.Level()
}

func (h *prettyHandler) Handle(_ context.Context, r slog.Record) error {
	var b strings.Builder

	if h.includeTime && !r.Time.IsZero() {
		b.WriteString(h.paint(h.st.dim, r.Time.Format("2006-01-02 15:04:05")))
		b.WriteByte(' ')
	}

	b.WriteString(h.levelLabel(r.Level))
	b.WriteByte(' ')
	b.WriteString(h.paint(h.st.msg, escapeControl(r.Message)))

	b.WriteString(h.preformatted)
	r.Attrs(func(a slog.Attr) bool {
		h.appendAttr(&b, h.groupPrefix, a)
		return true
	})
	b.WriteByte('\n')

	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := io.WriteString(h.w, b.String())
	return err
}

func (h *prettyHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	nh := h.clone()
	var b strings.Builder
	for _, a := range attrs {
		nh.appendAttr(&b, h.groupPrefix, a)
	}
	nh.preformatted = h.preformatted + b.String()
	return nh
}

func (h *prettyHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	nh := h.clone()
	nh.groupPrefix = h.groupPrefix + name + "."
	return nh
}

func (h *prettyHandler) clone() *prettyHandler {
	c := *h // shares w and mu by value (mu is a pointer)
	return &c
}

func (h *prettyHandler) levelLabel(l slog.Level) string {
	label, st := "[INFO]", h.st.info
	switch {
	case l < slog.LevelInfo:
		label, st = "[DEBUG]", h.st.dim
	case l >= slog.LevelError:
		label, st = "[ERROR]", h.st.err
	case l >= slog.LevelWarn:
		label, st = "[WARN]", h.st.warn
	}
	return h.paint(st, label)
}

// appendAttr writes " key=value", flattening groups into dotted keys.
func (h *prettyHandler) appendAttr(b *strings.Builder, prefix string, a slog.Attr) {
	a.Value = a.Value.Resolve()
	if a.Equal(slog.Attr{}) {
		return
	}
	if a.Value.Kind() == slog.KindGroup {
		group := a.Value.Group()
		if len(group) == 0 {
			return
		}
		np := prefix
		if a.Key != "" {
			np = prefix + a.Key + "."
		}
		for _, ga := range group {
			h.appendAttr(b, np, ga)
		}
		return
	}
	b.WriteByte(' ')
	b.WriteString(h.paint(h.st.dim, prefix+a.Key+"="))
	b.WriteString(quoteIfNeeded(a.Value.String()))
}

func (h *prettyHandler) paint(st lipgloss.Style, s string) string {
	if !h.color {
		return s
	}
	return st.Render(s)
}

// quoteIfNeeded quotes like slog's TextHandler. Quoting control runes is a
// security boundary: values come from untrusted input (a task name in an HTTP
// body), and a raw ESC would inject escape sequences into the terminal.
func quoteIfNeeded(s string) string {
	if s == "" {
		return `""`
	}
	if strings.ContainsAny(s, " =\"\n\t\r") || strings.ContainsFunc(s, isControlRune) {
		return strconv.Quote(s)
	}
	return s
}

// isControlRune reports whether r is a control rune (C0/C1, DEL) or invalid
// UTF-8, which a terminal may interpret as an escape sequence.
func isControlRune(r rune) bool {
	return r == utf8.RuneError || unicode.IsControl(r)
}

// escapeControl makes control runes visible as \xNN and invalid UTF-8 as U+FFFD.
// It is for the record message, which isn't quoted but can carry untrusted data
// too (see quoteIfNeeded).
func escapeControl(s string) string {
	if !strings.ContainsFunc(s, isControlRune) {
		return s
	}
	const hex = "0123456789abcdef"
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == utf8.RuneError:
			b.WriteRune('�')
		case unicode.IsControl(r):
			// unicode.IsControl only matches up to 0x9f, so two digits suffice.
			b.WriteString(`\x`)
			b.WriteByte(hex[r>>4])
			b.WriteByte(hex[r&0xf])
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
