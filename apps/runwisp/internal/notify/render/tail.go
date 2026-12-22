// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package render

import (
	"strings"
	"unicode/utf8"

	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// maxAnswer caps an agent's answer in a notification. The tightest channel is
// Pushover, with 1024 characters for the whole message.
const maxAnswer = 800

// agentAnswer is what the run's agent said last, from the start of it: that is
// where an answer is, unlike the end of a log. "" when the agent didn't get to
// one, so the log's tail says why.
func agentAnswer(logPath string) string {
	blocks := logutil.ReadChat(logPath)
	if len(blocks) == 0 {
		return ""
	}
	last := blocks[len(blocks)-1]
	if last.Kind != model.ChatText || last.Status != model.ChatDone {
		return ""
	}
	text := strings.TrimSpace(last.Text)
	if len(text) <= maxAnswer {
		return text
	}
	return strings.TrimSpace(strings.ToValidUTF8(text[:maxAnswer], "")) + "…"
}

// NewOutputTail returns the captured-output tail closure consumed by the
// notify renderer. It reads the last maxLines from the on-disk log file at
// logPath and caps the joined result at maxBytes. Empty/missing logs yield
// "" so the template branch that wraps the tail in <blockquote> / Slack
// code-fence collapses cleanly.
//
// Truncation rules:
//   - empty/whitespace-only lines are skipped (they add no signal but eat
//     budget),
//   - bytes are counted across joined "\n"-separated lines,
//   - when the budget is exceeded mid-line, the cut is taken from the front
//     (keeping the tail of the tail) and prefixed with an ellipsis so the
//     reader knows there's more.
//
// The closure does not HTML-escape its output — the consuming template
// applies tgEscape / jsonEscape before placing the body inside a blockquote
// or code block.
func NewOutputTail() func(logPath string, maxLines, maxBytes int) string {
	return func(logPath string, maxLines, maxBytes int) string {
		if logPath == "" || maxLines <= 0 || maxBytes <= 0 {
			return ""
		}
		lines, _, _, err := logutil.ReadLineRange(logPath, -int64(maxLines), int64(maxLines))
		if err != nil || len(lines) == 0 {
			return ""
		}
		cleaned := cleanTailLines(lines)
		if len(cleaned) == 0 {
			return ""
		}
		return truncateTail(strings.Join(cleaned, "\n"), maxBytes)
	}
}

// cleanTailLines trims trailing whitespace from each record and drops the
// empty/whitespace-only lines (they add no signal but eat budget).
func cleanTailLines(lines []logutil.LogLineRecord) []string {
	cleaned := make([]string, 0, len(lines))
	for _, rec := range lines {
		text := strings.TrimRight(rec.Text, " \t\r\n")
		if text == "" {
			continue
		}
		cleaned = append(cleaned, text)
	}
	return cleaned
}

// truncateTail caps joined at maxBytes. When the budget is exceeded it keeps the
// tail of the tail (the *last* maxBytes-len(ellipsis) bytes) and prefixes an
// ellipsis so the reader sees the truncation marker. A budget too small to fit
// anything after the ellipsis collapses to the ellipsis alone.
func truncateTail(joined string, maxBytes int) string {
	if len(joined) <= maxBytes {
		return joined
	}
	const ellipsis = "…"
	budget := maxBytes - len(ellipsis)
	if budget <= 0 {
		return ellipsis
	}
	cut := joined[len(joined)-budget:]
	// The byte cut may land mid-rune; drop leading continuation bytes so we never
	// emit invalid UTF-8 (which renders as � in Slack/Telegram/email bodies).
	for len(cut) > 0 && !utf8.RuneStart(cut[0]) {
		cut = cut[1:]
	}
	return ellipsis + cut
}
