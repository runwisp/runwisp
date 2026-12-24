// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package render

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify"
)

func eventTime(t *testing.T) time.Time {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Bratislava")
	if err != nil {
		t.Skip("tz data unavailable")
	}
	return time.Date(2026, 5, 14, 17, 11, 0, 0, loc)
}

func makeLogTail(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "run.log")
	lines := []string{
		"Error: connection refused",
		"dial tcp 127.0.0.1:5432: connect:",
		"connection refused",
	}
	var buf strings.Builder
	for _, l := range lines {
		buf.WriteString(logutil.FormatLine(l, logutil.StreamStdout))
	}
	require.NoError(t, os.WriteFile(path, []byte(buf.String()), 0o600))
	return path
}

func renderTelegram(t *testing.T, ctx TemplateContext, ev *notify.Event) string {
	t.Helper()
	body, err := LoadDefaultTemplate("telegram")
	require.NoError(t, err)
	r, err := NewTemplateRenderer("telegram:test", body, DefaultTitle, ctx)
	require.NoError(t, err)
	out, err := r.Render(ev)
	require.NoError(t, err)
	return string(out.Body)
}

func renderSlack(t *testing.T, ctx TemplateContext, ev *notify.Event) string {
	t.Helper()
	body, err := LoadDefaultTemplate("slack")
	require.NoError(t, err)
	r, err := NewTemplateRenderer("slack:test", body, DefaultTitle, ctx)
	require.NoError(t, err)
	out, err := r.Render(ev)
	require.NoError(t, err)
	return string(out.Body)
}

func TestTelegram_RunFailed_WithURLAndTail(t *testing.T) {
	logPath := makeLogTail(t)
	start := eventTime(t)
	end := start.Add(300 * time.Millisecond)
	run := &model.Run{
		ID:          "01KRK9SS7MKEWN4F49R30ZM74N",
		TaskName:    "telegram-test-fail",
		Exit:        new(1),
		StartedAt:   &start,
		EndedAt:     &end,
		TriggeredBy: model.TriggeredByAPI,
	}
	ev := &notify.Event{
		Kind:      notify.KindRunFailed,
		Severity:  notify.SevError,
		Timestamp: start,
		TaskName:  "telegram-test-fail",
		Run:       run,
		LogPath:   logPath,
	}
	ctx := TemplateContext{
		ExternalURL: func() string { return "https://runwisp.example.com" },
		Fingerprint: "bright-falcon",
		OutputTail:  NewOutputTail(),
	}
	got := renderTelegram(t, ctx, ev)
	expected := "❌ <b>telegram-test-fail</b> failed\n" +
		"\n" +
		"Exited with code 1 after 0.3s.\n" +
		"Triggered via the REST API · 14 May, 17:11.\n" +
		"\n" +
		"<blockquote>Error: connection refused\ndial tcp 127.0.0.1:5432: connect:\nconnection refused</blockquote>\n" +
		"\n" +
		"🔗 <a href=\"https://runwisp.example.com/tasks/telegram-test-fail/01KRK9SS7MKEWN4F49R30ZM74N\">View full run</a>\n" +
		"\n" +
		"<i>from runwisp · bright-falcon</i>\n"
	assert.Equal(t, expected, got)
}

func TestTelegram_RunFailed_NoURL_NoTail(t *testing.T) {
	start := eventTime(t)
	end := start.Add(300 * time.Millisecond)
	run := &model.Run{
		ID:          "01KRK9SS7MKEWN4F49R30ZM74N",
		TaskName:    "telegram-test-fail",
		Exit:        new(1),
		StartedAt:   &start,
		EndedAt:     &end,
		TriggeredBy: model.TriggeredByAPI,
	}
	ev := &notify.Event{
		Kind:      notify.KindRunFailed,
		Severity:  notify.SevError,
		Timestamp: start,
		TaskName:  "telegram-test-fail",
		Run:       run,
	}
	ctx := TemplateContext{
		Fingerprint: "bright-falcon",
		OutputTail:  NewOutputTail(),
	}
	got := renderTelegram(t, ctx, ev)
	assert.NotContains(t, got, "🔗", "link line must be omitted when external_url is unset")
	assert.NotContains(t, got, "<blockquote>", "blockquote must be omitted when log tail is empty")
	assert.Contains(t, got, "<b>telegram-test-fail</b> failed")
	assert.Contains(t, got, "Exited with code 1 after 0.3s.")
	assert.Contains(t, got, "<i>from runwisp · bright-falcon</i>")
}

func TestTelegram_RunSucceeded(t *testing.T) {
	start := eventTime(t)
	end := start.Add(12*time.Second + 400*time.Millisecond)
	run := &model.Run{
		ID:          "01KRK9",
		TaskName:    "nightly-backup",
		StartedAt:   &start,
		EndedAt:     &end,
		TriggeredBy: model.TriggeredByCron,
	}
	ev := &notify.Event{
		Kind:      notify.KindRunSucceeded,
		Severity:  notify.SevInfo,
		Timestamp: start,
		TaskName:  "nightly-backup",
		Run:       run,
	}
	ctx := TemplateContext{
		ExternalURL: func() string { return "https://r.example.com" },
		Fingerprint: "bright-falcon",
		OutputTail:  NewOutputTail(),
	}
	got := renderTelegram(t, ctx, ev)
	assert.Contains(t, got, "✅ <b>nightly-backup</b> succeeded")
	assert.Contains(t, got, "Completed in 12s.")
	assert.Contains(t, got, "Scheduled run · 14 May, 17:11.")
	assert.Contains(t, got, "View run</a>")
	assert.NotContains(t, got, "<blockquote>", "no captured-output tail for successful runs")
}

func TestTelegram_RunTimeout_HasTail(t *testing.T) {
	logPath := makeLogTail(t)
	start := eventTime(t)
	end := start.Add(5 * time.Minute)
	run := &model.Run{
		ID:          "01KT",
		TaskName:    "long-task",
		StartedAt:   &start,
		EndedAt:     &end,
		TriggeredBy: model.TriggeredByCron,
	}
	ev := &notify.Event{
		Kind:      notify.KindRunTimeout,
		Severity:  notify.SevError,
		Timestamp: start,
		TaskName:  "long-task",
		Run:       run,
		LogPath:   logPath,
	}
	ctx := TemplateContext{
		ExternalURL: func() string { return "https://r.example.com" },
		Fingerprint: "bright-falcon",
		OutputTail:  NewOutputTail(),
	}
	got := renderTelegram(t, ctx, ev)
	assert.Contains(t, got, "⏱️ <b>long-task</b> timed out")
	assert.Contains(t, got, "The task was killed after the configured timeout (5m elapsed).")
	assert.Contains(t, got, "<blockquote>")
}

func TestTelegram_RunCrashed_NoRun(t *testing.T) {
	ev := &notify.Event{
		Kind:      notify.KindRunCrashed,
		Severity:  notify.SevError,
		Timestamp: eventTime(t),
		TaskName:  "doomed",
		Reason:    "exec format error",
	}
	ctx := TemplateContext{
		ExternalURL: func() string { return "https://r.example.com" },
		Fingerprint: "bright-falcon",
		OutputTail:  NewOutputTail(),
	}
	got := renderTelegram(t, ctx, ev)
	assert.Contains(t, got, "💥 <b>doomed</b> crashed")
	assert.Contains(t, got, "The process couldn't start: exec format error.")
	assert.NotContains(t, got, "🔗", "no run link without a Run")
	assert.Contains(t, got, "<i>from runwisp · bright-falcon</i>")
}

func TestTelegram_LogDiskPressure_TaskLink(t *testing.T) {
	ev := &notify.Event{
		Kind:      notify.KindLogDiskPressure,
		Severity:  notify.SevWarn,
		Timestamp: eventTime(t),
		TaskName:  "noisy-task",
	}
	ctx := TemplateContext{
		ExternalURL: func() string { return "https://r.example.com" },
		Fingerprint: "bright-falcon",
		OutputTail:  NewOutputTail(),
	}
	got := renderTelegram(t, ctx, ev)
	assert.Contains(t, got, "💾 <b>noisy-task</b> log output paused")
	assert.Contains(t, got, "Disk pressure is high")
	assert.Contains(t, got, "🔗 <a href=\"https://r.example.com/tasks/noisy-task\">Open task</a>")
}

func TestTelegram_EscapesUntrustedFields(t *testing.T) {
	ev := &notify.Event{
		Kind:      notify.KindRunCrashed,
		Severity:  notify.SevError,
		Timestamp: eventTime(t),
		TaskName:  "evil<script>",
		Reason:    "boom & <b>bold</b>",
	}
	ctx := TemplateContext{Fingerprint: "fp&me"}
	got := renderTelegram(t, ctx, ev)
	assert.Contains(t, got, "&lt;script&gt;")
	assert.Contains(t, got, "&amp;")
	assert.Contains(t, got, "&lt;b&gt;bold&lt;/b&gt;")
	assert.Contains(t, got, "fp&amp;me")
}

func TestSlack_RunFailed_WithURLAndTail(t *testing.T) {
	logPath := makeLogTail(t)
	start := eventTime(t)
	end := start.Add(300 * time.Millisecond)
	run := &model.Run{
		ID:          "01KRK9",
		TaskName:    "tg-fail",
		Exit:        new(1),
		StartedAt:   &start,
		EndedAt:     &end,
		TriggeredBy: model.TriggeredByAPI,
	}
	ev := &notify.Event{
		Kind:      notify.KindRunFailed,
		Severity:  notify.SevError,
		Timestamp: start,
		TaskName:  "tg-fail",
		Run:       run,
		LogPath:   logPath,
	}
	ctx := TemplateContext{
		ExternalURL: func() string { return "https://r.example.com" },
		Fingerprint: "bright-falcon",
		OutputTail:  NewOutputTail(),
	}
	got := renderSlack(t, ctx, ev)

	var parsed map[string]any
	require.NoError(t, json.Unmarshal([]byte(got), &parsed), "rendered slack body must be valid JSON:\n%s", got)
	blocks, ok := parsed["blocks"].([]any)
	require.True(t, ok)
	require.NotEmpty(t, blocks)

	concatTexts := slackTexts(blocks)
	assert.Contains(t, concatTexts, "❌ tg-fail failed")
	assert.Contains(t, concatTexts, "Exited with code 1 after 0.3s.\nTriggered via the REST API · 14 May, 17:11.")
	assert.Contains(t, concatTexts, "```\nError: connection refused\ndial tcp 127.0.0.1:5432: connect:\nconnection refused\n```")
	assert.Contains(t, concatTexts, "View full run")
	assert.Contains(t, concatTexts, "from runwisp · bright-falcon")

	foundButton := false
	for _, b := range blocks {
		obj, _ := b.(map[string]any)
		if obj["type"] != "actions" {
			continue
		}
		elems, _ := obj["elements"].([]any)
		for _, e := range elems {
			el, _ := e.(map[string]any)
			if el["url"] == "https://r.example.com/tasks/tg-fail/01KRK9" {
				foundButton = true
			}
		}
	}
	assert.True(t, foundButton, "expected action button with run URL")
}

func TestFooter_NamePreferredOverFingerprint(t *testing.T) {
	ev := &notify.Event{Kind: notify.KindRunFailed, Severity: notify.SevError, Timestamp: eventTime(t), TaskName: "t"}
	got := renderTelegram(t, TemplateContext{Name: "storage-nas", Fingerprint: "bright-falcon"}, ev)
	assert.Contains(t, got, "from runwisp · storage-nas")
	assert.NotContains(t, got, "bright-falcon")
}

func TestSlack_RunFailed_NoURL(t *testing.T) {
	start := eventTime(t)
	end := start.Add(300 * time.Millisecond)
	run := &model.Run{ID: "01KRK9", TaskName: "tg-fail", Exit: new(1), StartedAt: &start, EndedAt: &end, TriggeredBy: model.TriggeredByAPI}
	ev := &notify.Event{Kind: notify.KindRunFailed, Severity: notify.SevError, Timestamp: start, TaskName: "tg-fail", Run: run}
	got := renderSlack(t, TemplateContext{Fingerprint: "fp"}, ev)
	var parsed map[string]any
	require.NoError(t, json.Unmarshal([]byte(got), &parsed), got)
	blocks := parsed["blocks"].([]any)
	for _, b := range blocks {
		obj, _ := b.(map[string]any)
		assert.NotEqual(t, "actions", obj["type"], "no action block when external_url is unset")
	}
}

func renderDiscord(t *testing.T, ctx TemplateContext, ev *notify.Event) string {
	t.Helper()
	body, err := LoadDefaultTemplate("discord")
	require.NoError(t, err)
	r, err := NewTemplateRenderer("discord:test", body, DefaultTitle, ctx)
	require.NoError(t, err)
	out, err := r.Render(ev)
	require.NoError(t, err)
	return string(out.Body)
}

type discordPayload struct {
	Embeds []struct {
		Title       string `json:"title"`
		URL         string `json:"url"`
		Description string `json:"description"`
		Color       int    `json:"color"`
		Footer      struct {
			Text string `json:"text"`
		} `json:"footer"`
		Timestamp string `json:"timestamp"`
	} `json:"embeds"`
	AllowedMentions struct {
		Parse []string `json:"parse"`
	} `json:"allowed_mentions"`
}

func TestDiscord_RunFailed_WithURLAndTail(t *testing.T) {
	logPath := makeLogTail(t)
	start := eventTime(t)
	end := start.Add(300 * time.Millisecond)
	run := &model.Run{
		ID:          "01KRK9",
		TaskName:    "dc-fail",
		Exit:        new(1),
		StartedAt:   &start,
		EndedAt:     &end,
		TriggeredBy: model.TriggeredByAPI,
	}
	ev := &notify.Event{
		Kind:      notify.KindRunFailed,
		Severity:  notify.SevError,
		Timestamp: start,
		TaskName:  "dc-fail",
		Run:       run,
		LogPath:   logPath,
	}
	ctx := TemplateContext{
		ExternalURL: func() string { return "https://r.example.com" },
		Fingerprint: "bright-falcon",
		OutputTail:  NewOutputTail(),
	}
	got := renderDiscord(t, ctx, ev)

	var parsed discordPayload
	require.NoError(t, json.Unmarshal([]byte(got), &parsed), "rendered discord body must be valid JSON:\n%s", got)
	require.Len(t, parsed.Embeds, 1)
	embed := parsed.Embeds[0]
	assert.Equal(t, "❌ dc-fail failed", embed.Title)
	assert.Equal(t, "https://r.example.com/tasks/dc-fail/01KRK9", embed.URL)
	assert.Contains(t, embed.Description, "Exited with code 1 after 0.3s.\nTriggered via the REST API · 14 May, 17:11.")
	assert.Contains(t, embed.Description, "```\nError: connection refused\ndial tcp 127.0.0.1:5432: connect:\nconnection refused\n```")
	assert.Equal(t, 15548997, embed.Color, "error must render red")
	assert.Equal(t, "from runwisp · bright-falcon", embed.Footer.Text)
	assert.NotEmpty(t, embed.Timestamp)
	require.NotNil(t, parsed.AllowedMentions.Parse, "allowed_mentions.parse must be present to suppress pings")
	assert.Empty(t, parsed.AllowedMentions.Parse)
}

func TestDiscord_RunFailed_NoURL_NoTail(t *testing.T) {
	start := eventTime(t)
	end := start.Add(300 * time.Millisecond)
	run := &model.Run{ID: "01KRK9", TaskName: "dc-fail", Exit: new(1), StartedAt: &start, EndedAt: &end, TriggeredBy: model.TriggeredByAPI}
	ev := &notify.Event{Kind: notify.KindRunFailed, Severity: notify.SevError, Timestamp: start, TaskName: "dc-fail", Run: run}
	got := renderDiscord(t, TemplateContext{Fingerprint: "fp"}, ev)
	var parsed discordPayload
	require.NoError(t, json.Unmarshal([]byte(got), &parsed), got)
	require.Len(t, parsed.Embeds, 1)
	assert.Empty(t, parsed.Embeds[0].URL, "embed url must be omitted when external_url is unset")
	assert.NotContains(t, parsed.Embeds[0].Description, "```", "no code block when log tail is empty")
}

func TestDiscord_RunSucceeded_Green(t *testing.T) {
	start := eventTime(t)
	end := start.Add(12 * time.Second)
	run := &model.Run{ID: "01KRK9", TaskName: "nightly-backup", StartedAt: &start, EndedAt: &end, TriggeredBy: model.TriggeredByCron}
	ev := &notify.Event{Kind: notify.KindRunSucceeded, Severity: notify.SevInfo, Timestamp: start, TaskName: "nightly-backup", Run: run}
	got := renderDiscord(t, TemplateContext{Fingerprint: "fp"}, ev)
	var parsed discordPayload
	require.NoError(t, json.Unmarshal([]byte(got), &parsed), got)
	require.Len(t, parsed.Embeds, 1)
	assert.Equal(t, "✅ nightly-backup succeeded", parsed.Embeds[0].Title)
	assert.Equal(t, 5763719, parsed.Embeds[0].Color, "success must render green")

	ev.Kind = notify.KindRunRecovered
	parsed = discordPayload{}
	require.NoError(t, json.Unmarshal([]byte(renderDiscord(t, TemplateContext{Fingerprint: "fp"}, ev)), &parsed))
	require.Len(t, parsed.Embeds, 1)
	assert.Equal(t, "💚 nightly-backup recovered", parsed.Embeds[0].Title)
	assert.Equal(t, 5763719, parsed.Embeds[0].Color, "a recovery renders green too")
}

func TestDiscord_LogDiskPressure_TaskLinkAndYellow(t *testing.T) {
	ev := &notify.Event{
		Kind:      notify.KindLogDiskPressure,
		Severity:  notify.SevWarn,
		Timestamp: eventTime(t),
		TaskName:  "noisy-task",
	}
	ctx := TemplateContext{ExternalURL: func() string { return "https://r.example.com" }, Fingerprint: "fp"}
	got := renderDiscord(t, ctx, ev)
	var parsed discordPayload
	require.NoError(t, json.Unmarshal([]byte(got), &parsed), got)
	require.Len(t, parsed.Embeds, 1)
	assert.Equal(t, "https://r.example.com/tasks/noisy-task", parsed.Embeds[0].URL)
	assert.Equal(t, 16705372, parsed.Embeds[0].Color, "warn must render yellow")
}

func TestDiscord_EscapesUntrustedFields(t *testing.T) {
	ev := &notify.Event{
		Kind:      notify.KindRunCrashed,
		Severity:  notify.SevError,
		Timestamp: eventTime(t),
		TaskName:  `evil"task\name`,
		Reason:    "boom \"quoted\"",
	}
	got := renderDiscord(t, TemplateContext{Fingerprint: "fp"}, ev)
	var parsed discordPayload
	require.NoError(t, json.Unmarshal([]byte(got), &parsed), "untrusted fields must not break JSON:\n%s", got)
	require.Len(t, parsed.Embeds, 1)
	assert.Contains(t, parsed.Embeds[0].Title, `evil"task\name`)
}

func TestDiscord_ShowsAgentTextAsItIs(t *testing.T) {
	ev := &notify.Event{Kind: notify.KindRunNeedsInput, Severity: notify.SevWarn, Timestamp: eventTime(t), TaskName: "fix", Reason: "Shell: rm *_a* *_b*"}
	var parsed discordPayload
	require.NoError(t, json.Unmarshal([]byte(renderDiscord(t, TemplateContext{Fingerprint: "fp"}, ev)), &parsed))
	assert.Contains(t, parsed.Embeds[0].Description, `Shell: rm \*\_a\* \*\_b\*`)

	ev = &notify.Event{Kind: notify.KindRunFailed, Severity: notify.SevError, Timestamp: eventTime(t), TaskName: "fix", Run: &model.Run{ID: "r"}, LogPath: "x"}
	ctx := TemplateContext{Fingerprint: "fp", OutputTail: func(string, int, int) string { return "```sh\nls\n```" }}
	require.NoError(t, json.Unmarshal([]byte(renderDiscord(t, ctx, ev)), &parsed))
	assert.Equal(t, 2, strings.Count(parsed.Embeds[0].Description, "```"), "only the message's own fences")
}

func slackTexts(blocks []any) string {
	var b strings.Builder
	for _, blk := range blocks {
		obj, _ := blk.(map[string]any)
		if text, ok := obj["text"].(map[string]any); ok {
			if s, ok := text["text"].(string); ok {
				b.WriteString(s)
				b.WriteString("\n")
			}
		}
		if elems, ok := obj["elements"].([]any); ok {
			for _, e := range elems {
				el, _ := e.(map[string]any)
				if text, ok := el["text"].(map[string]any); ok {
					if s, ok := text["text"].(string); ok {
						b.WriteString(s)
						b.WriteString("\n")
					}
				}
				if s, ok := el["text"].(string); ok {
					b.WriteString(s)
					b.WriteString("\n")
				}
			}
		}
	}
	return b.String()
}

// Task output goes into a Slack code block: a triple backtick must not close it
// and <!channel> must not survive as a mention.
func TestSlack_EscapesTailAndCannotBreakCodeBlock(t *testing.T) {
	start := eventTime(t)
	ev := &notify.Event{
		Kind:      notify.KindRunFailed,
		Severity:  notify.SevError,
		Timestamp: start,
		TaskName:  "t",
		Run:       &model.Run{ID: "R", TaskName: "t", Exit: new(1), StartedAt: &start, TriggeredBy: model.TriggeredByAPI},
	}
	ctx := TemplateContext{OutputTail: func(string, int, int) string { return "``` <!channel> a&b ````" }}
	got := renderSlack(t, ctx, ev)

	var parsed map[string]any
	require.NoError(t, json.Unmarshal([]byte(got), &parsed), got)
	blocks, ok := parsed["blocks"].([]any)
	require.True(t, ok)
	texts := slackTexts(blocks)

	assert.NotContains(t, texts, "<!channel>")
	assert.Contains(t, texts, "&lt;!channel&gt; a&amp;b")
	_, afterOpen, ok := strings.Cut(texts, "```\n")
	require.True(t, ok)
	inner, _, ok := strings.Cut(afterOpen, "\n```")
	require.True(t, ok, "code block must still close")
	assert.NotContains(t, inner, "```", "tail must not close the code block")
}

func TestSlackEscape(t *testing.T) {
	assert.Equal(t, "&lt;!here&gt; &amp;", slackEscape("<!here> &"))
}

// TestHTMLTemplates_EscapeLinkURL: the link base can come from a request
// header (the detected Web UI address), so the HTML templates escape it inside
// the href attribute instead of trusting it.
func TestHTMLTemplates_EscapeLinkURL(t *testing.T) {
	ev := &notify.Event{
		Kind:     notify.KindRunSucceeded,
		Severity: notify.SevInfo,
		TaskName: "t",
		Run:      &model.Run{ID: "01KRK9SS7MKEWN4F49R30ZM74N", TaskName: "t"},
	}
	ctx := TemplateContext{ExternalURL: func() string { return `https://e.example/?a=1&b="><img src=x>` }}
	for name, want := range map[string]string{
		"telegram": `href="https://e.example/?a=1&amp;b=&quot;&gt;&lt;img src=x&gt;/tasks/t/`,
		"smtp":     `href="https://e.example/?a=1&amp;b=&#34;&gt;&lt;img src=x&gt;/tasks/t/`,
	} {
		body, err := LoadDefaultTemplate(name)
		require.NoError(t, err)
		r, err := NewTemplateRenderer(name+":test", body, DefaultTitle, ctx)
		require.NoError(t, err)
		out, err := r.Render(ev)
		require.NoError(t, err)
		assert.Contains(t, string(out.Body), want, name)
		assert.NotContains(t, string(out.Body), "<img", name)
	}
}

// TestHTMLTemplates_EscapeLinkURL_RunFailed covers the failure notification an
// operator actually receives: same escaping of a hostile link base, with an
// exit code present.
func TestHTMLTemplates_EscapeLinkURL_RunFailed(t *testing.T) {
	start := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
	ev := &notify.Event{
		Kind:      notify.KindRunFailed,
		Severity:  notify.SevError,
		Timestamp: start,
		TaskName:  "t",
		Run:       &model.Run{ID: "01KRK9SS7MKEWN4F49R30ZM74N", TaskName: "t", Exit: new(1), StartedAt: &start},
	}
	ctx := TemplateContext{ExternalURL: func() string { return `https://e.example/?a=1&b="><img src=x>` }}
	for _, name := range []string{"telegram", "smtp"} {
		body, err := LoadDefaultTemplate(name)
		require.NoError(t, err)
		r, err := NewTemplateRenderer(name+":failed", body, DefaultTitle, ctx)
		require.NoError(t, err)
		out, err := r.Render(ev)
		require.NoError(t, err)
		assert.Contains(t, string(out.Body), `href="https://e.example/?a=1&amp;b=&`, name)
		assert.NotContains(t, string(out.Body), "<img", name)
		assert.NotContains(t, string(out.Body), `b="`, name)
	}
}

// TestInAppTemplate_LeavesTheRunIDOut: the in-app card already links its run,
// so the body doesn't repeat the full run ID.
func TestInAppTemplate_LeavesTheRunIDOut(t *testing.T) {
	body, err := LoadDefaultTemplate("inapp")
	require.NoError(t, err)
	r, err := NewTemplateRenderer("inapp:test", body, DefaultTitle, TemplateContext{})
	require.NoError(t, err)
	out, err := r.Render(&notify.Event{
		Kind:     notify.KindRunFailed,
		Severity: notify.SevError,
		TaskName: "t",
		Reason:   "exit code 1",
		Run:      &model.Run{ID: "01KRK9SS7MKEWN4F49R30ZM74N", TaskName: "t"},
	})
	require.NoError(t, err)
	assert.Equal(t, "exit code 1", string(out.Body))
}

func TestTemplate_CanCompareTheExitCode(t *testing.T) {
	r, err := NewTemplateRenderer("custom", `{{if eq .Run.ExitCode 3}}bad disk{{else}}exit {{.Run.ExitCode}}{{end}}`,
		func(*notify.Event) string { return "" }, TemplateContext{})
	require.NoError(t, err)
	for exit, want := range map[int]string{3: "bad disk", 0: "exit 0"} {
		msg, err := r.Render(&notify.Event{Kind: notify.KindRunFailed, Run: &model.Run{Exit: new(exit)}})
		require.NoError(t, err)
		assert.Contains(t, string(msg.Body), want)
	}
}
