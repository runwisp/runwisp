// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package render

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify"
)

func writeLog(t *testing.T, lines ...string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "run.log")
	var buf strings.Builder
	for _, l := range lines {
		buf.WriteString(logutil.FormatLine(l, logutil.StreamStdout))
	}
	require.NoError(t, os.WriteFile(path, []byte(buf.String()), 0o600))
	return path
}

func TestOutputTail_NilOrMissing(t *testing.T) {
	tail := NewOutputTail()
	assert.Equal(t, "", tail("", 3, 300))

	// Non-existent file produces "" (not an error).
	assert.Equal(t, "", tail(filepath.Join(t.TempDir(), "missing.log"), 3, 300))
}

func TestOutputTail_ShortOutputUnchanged(t *testing.T) {
	path := writeLog(t, "first", "second", "third")
	tail := NewOutputTail()
	got := tail(path, 3, 300)
	assert.Equal(t, "first\nsecond\nthird", got)
}

func TestOutputTail_LimitsToLastNLines(t *testing.T) {
	path := writeLog(t, "a", "b", "c", "d", "e")
	tail := NewOutputTail()
	got := tail(path, 3, 300)
	assert.Equal(t, "c\nd\ne", got)
}

func TestOutputTail_SkipsEmptyLines(t *testing.T) {
	path := writeLog(t, "real", "", "    ", "tail")
	tail := NewOutputTail()
	got := tail(path, 4, 300)
	assert.Equal(t, "real\ntail", got)
}

func TestOutputTail_FindsTextBeforeTrailingBlankLines(t *testing.T) {
	path := writeLog(t, "start", "boom", "", "\x1b[0m", "", "", "")
	assert.Equal(t, "start\nboom", NewOutputTail()(path, 3, 300))
}

func TestOutputTail_DropsColourCodes(t *testing.T) {
	path := writeLog(t, "\x1b[31mred\x1b[0m", "\x1b[1;32mgreen\x1b[0m text")
	assert.Equal(t, "red\ngreen text", NewOutputTail()(path, 3, 300))
}

func TestOutputTail_TruncatesToMaxBytesWithEllipsis(t *testing.T) {
	long := strings.Repeat("X", 200)
	path := writeLog(t, long, long)
	tail := NewOutputTail()
	got := tail(path, 3, 50)
	assert.True(t, strings.HasPrefix(got, "…"), "expected ellipsis prefix, got %q", got)
	// budget is 50-len("…")=47 (since "…" is 3 bytes in UTF-8)
	assert.Equal(t, 50, len(got))
}

// TestOutputTail_ByteCutDoesNotSplitRune guards against the byte-offset
// truncation slicing through a multi-byte UTF-8 rune, which would emit invalid
// UTF-8 (rendered as � in Slack/Telegram/email). Using 3-byte runes (毎) makes
// the cut land mid-rune for most budgets.
func TestOutputTail_ByteCutDoesNotSplitRune(t *testing.T) {
	line := strings.Repeat("毎", 100) // 300 bytes of 3-byte runes
	path := writeLog(t, line)
	tail := NewOutputTail()
	for budget := 5; budget <= 40; budget++ {
		got := tail(path, 1, budget)
		assert.True(t, utf8.ValidString(got),
			"tail must be valid UTF-8 at maxBytes=%d, got %q", budget, got)
	}
}

// An agent's notification quotes its answer from the start, also when the run
// succeeded. Without an answer the log's tail says what went wrong.
func TestAgentAnswerInNotification(t *testing.T) {
	chat := "chat"
	message := func(t *testing.T, kind notify.Kind, run *model.Run, blocks ...model.ChatBlock) any {
		logPath := makeLogTail(t)
		var rec []byte
		for _, b := range blocks {
			r, err := logutil.ChatRecord(b)
			require.NoError(t, err)
			rec = append(rec, r...)
		}
		require.NoError(t, os.WriteFile(logutil.MetaPath(logPath), rec, 0o600))
		ev := &notify.Event{Kind: kind, Timestamp: eventTime(t), TaskName: "t", Run: run, LogPath: logPath}
		return renderPush(t, "ntfy", TemplateContext{OutputTail: NewOutputTail()}, ev)["message"]
	}
	agentRun := &model.Run{ID: "01", TaskName: "t", ChatID: &chat}
	step := model.ChatBlock{ID: "1", Kind: model.ChatTool, Status: model.ChatDone}
	answer := model.ChatBlock{ID: "2", Kind: model.ChatText, Status: model.ChatDone, Text: "The disk is full." + strings.Repeat("é", 800)}

	for _, kind := range []notify.Kind{notify.KindRunFailed, notify.KindRunSucceeded} {
		got := message(t, kind, agentRun, step, answer)
		assert.Contains(t, got, "The disk is full.é")
		assert.Contains(t, got, "é…\n")
		assert.NotContains(t, got, "connection refused")
	}
	assert.Contains(t, message(t, notify.KindRunFailed, agentRun, step), "connection refused")
	assert.NotContains(t, message(t, notify.KindRunSucceeded, &model.Run{ID: "01", TaskName: "t"}), "connection refused")
}
