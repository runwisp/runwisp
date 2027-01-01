// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package render

import (
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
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

// tailWindow is how many lines from the end are searched for ones with text, as
// many frameworks print blank lines after an error.
const tailWindow = 50

// NewOutputTail returns the template function that quotes the end of a run's
// log: the last maxLines that have text, without colour codes, cut from the front to maxBytes. It
// returns "" for a missing log. The template must escape the result.
func NewOutputTail() func(logPath string, maxLines, maxBytes int) string {
	return func(logPath string, maxLines, maxBytes int) string {
		if logPath == "" || maxLines <= 0 || maxBytes <= 0 {
			return ""
		}
		window := int64(max(maxLines, tailWindow))
		lines, _, _, err := logutil.ReadLineRange(logPath, -window, window)
		if err != nil || len(lines) == 0 {
			return ""
		}
		cleaned := cleanTailLines(lines)
		if len(cleaned) == 0 {
			return ""
		}
		cleaned = cleaned[max(len(cleaned)-maxLines, 0):]
		return truncateTail(strings.Join(cleaned, "\n"), maxBytes)
	}
}

func cleanTailLines(lines []logutil.LogLineRecord) []string {
	cleaned := make([]string, 0, len(lines))
	for _, rec := range lines {
		text := strings.TrimRight(ansi.Strip(rec.Text), " \t\r\n")
		if text == "" {
			continue
		}
		cleaned = append(cleaned, text)
	}
	return cleaned
}

// truncateTail keeps the end of joined within maxBytes, with a leading ellipsis
// when it cuts.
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
	// The cut may land inside a rune; drop its remaining bytes to keep valid UTF-8.
	for len(cut) > 0 && !utf8.RuneStart(cut[0]) {
		cut = cut[1:]
	}
	return ellipsis + cut
}
