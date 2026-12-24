// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package chatpane

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var t0 = time.Date(2026, 12, 17, 3, 0, 0, 0, time.UTC)

func block(id string, kind model.ChatBlockKind, text string) model.ChatBlock {
	return model.ChatBlock{ID: id, Kind: kind, Status: model.ChatDone, Text: text, StartedAt: t0, EndedAt: new(t0.Add(time.Second))}
}

func tool(id, input string, status model.ChatBlockStatus) model.ChatBlock {
	b := block(id, model.ChatTool, "")
	b.Tool, b.Input, b.Status = "Bash", input, status
	return b
}

func turn(id string, status model.RunPhase, blocks ...model.ChatBlock) server.ChatTurn {
	return server.ChatTurn{Run: model.Run{ID: id, ChatID: new("1"), Status: status, CreatedAt: t0}, Blocks: blocks}
}

// open returns a chat with turns loaded, talking to a daemon that records the
// calls it gets and answers each with a new run "9".
func open(t *testing.T, turns ...server.ChatTurn) (*Model, *[]string) {
	t.Helper()
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		calls = append(calls, r.URL.Path+" "+body["message"]+body["answer"])
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(model.Run{ID: "9", ChatID: new("1"), Status: model.PhasePending, Message: new(body["message"])})
	}))
	t.Cleanup(srv.Close)
	m := New(context.Background(), turns[len(turns)-1].Run, Config{Client: apiclient.New(srv.URL, ""), Loc: time.UTC})
	t.Cleanup(m.Close)
	m.SetSize(80, 30)
	m.Load()
	m.Update(loadedMsg{chatID: "1", seq: m.seq, chat: &server.ChatBody{Agent: model.AgentClaude, Turns: turns}})
	return m, &calls
}

func keyPress(m *Model, keys ...string) tea.Cmd {
	special := map[string]rune{"enter": tea.KeyEnter, "esc": tea.KeyEscape, "right": tea.KeyRight, "up": tea.KeyUp}
	var cmd tea.Cmd
	for _, k := range keys {
		msg := tea.KeyPressMsg{Code: special[k]}
		if msg.Code == 0 {
			msg = tea.KeyPressMsg{Code: rune(k[0]), Text: k}
		}
		cmd, _ = m.HandleKey(msg)
	}
	return cmd
}

func screen(m *Model) string { return ansi.Strip(m.View()) }

func TestChat_AnswerFirstStepsFolded(t *testing.T) {
	m, _ := open(t, turn("1", model.PhaseEnded,
		model.ChatBlock{ID: "c", Kind: model.ChatCommand, Status: model.ChatFailed, Input: "rustic backup", ExitCode: new(11), StartedAt: t0, EndedAt: new(t0.Add(time.Second))},
		block("p", model.ChatPrompt, "Why?"), tool("a", "rustic list locks", model.ChatDone), block("b", model.ChatText, "**Locked** since 03:00.")))

	s := screen(m)
	assert.Contains(t, s, "$ rustic backup")
	assert.Contains(t, s, "exit 11")
	assert.Contains(t, s, "1 step · 1.0s")
	assert.Contains(t, s, "Locked since 03:00.")
	assert.NotContains(t, s, "rustic list locks")

	keyPress(m, "]", "]", "]", "enter") // command, prompt, steps
	assert.Contains(t, screen(m), "rustic list locks")
}

func TestChat_HoldsAMessageUntilTheTurnEnds(t *testing.T) {
	m, calls := open(t, turn("1", model.PhaseRunning, tool("a", "sleep 5", model.ChatRunning)))
	keyPress(m, "enter", "q", "?", "enter")
	assert.Equal(t, "q?", m.held)
	assert.Contains(t, screen(m), "Sent when Claude is done:  q?")
	assert.Empty(t, *calls)

	ended := turn("1", model.PhaseEnded, block("b", model.ChatText, "Done."))
	cmd := m.Update(loadedMsg{chatID: "1", seq: m.seq, chat: &server.ChatBody{Turns: []server.ChatTurn{ended}}})
	require.NotNil(t, cmd)
	m.Update(cmd())
	assert.Equal(t, []string{"/api/runs/1/reply q?"}, *calls)
	assert.Equal(t, "9", m.last().Run.ID, "the reply is the chat's next turn")
	assert.Contains(t, screen(m), "q?")
	assert.True(t, m.Writing(), "the conversation goes on")
}

// An Enter on its way to the reply box when the agent asks must not allow
// anything.
func TestChat_AQuestionTakesAnAnswerOnlyOncePicked(t *testing.T) {
	m, calls := open(t, turn("1", model.PhaseRunning, block("p", model.ChatPrompt, "Clean up.")))
	keyPress(m, "enter", "h", "i")
	m.putBlock("1", tool("a", "rm -r old", model.ChatWaiting))
	assert.False(t, m.Writing())

	require.Nil(t, keyPress(m, "enter"), "the first enter only picks Allow")
	assert.Contains(t, screen(m), "Claude asks to use Bash")
	assert.Contains(t, screen(m), "rm -r old")
	assert.Equal(t, "hi", m.input.Value(), "what was typed is still there")

	m.askedAt = m.askedAt.Add(-answerDelay)
	cmd := keyPress(m, "right", "right", "enter")
	require.NotNil(t, cmd)
	m.Update(cmd())
	assert.Equal(t, []string{"/api/runs/1/answer deny"}, *calls)
}

// The answer picked for one question must not carry over to the next.
func TestChat_EachQuestionStartsUnanswered(t *testing.T) {
	m, _ := open(t, turn("1", model.PhaseRunning, tool("a", "ls", model.ChatWaiting), tool("b", "rm -r old", model.ChatWaiting)))
	keyPress(m, "right", "right")
	require.Equal(t, 1, m.choice)
	m.putBlock("1", tool("a", "ls", model.ChatRunning))
	assert.Contains(t, screen(m), "rm -r old")
	assert.Equal(t, -1, m.choice)
}

// The run that started a chat may be gone, deleted or by retention.
func TestChat_LoadsByARunThatExists(t *testing.T) {
	m, calls := open(t, turn("5", model.PhaseEnded))
	m.Load()()
	assert.Equal(t, []string{"/api/runs/5/chat "}, *calls)
}

func TestChat_HeldMessageSurvivesAFailedLoad(t *testing.T) {
	m, _ := open(t, turn("1", model.PhaseRunning))
	keyPress(m, "enter", "q", "enter")
	m.ApplyRun(model.Run{ID: "1", ChatID: new("1"), Status: model.PhaseEnded})
	m.Load()
	assert.NotNil(t, m.Update(loadedMsg{chatID: "1", seq: m.seq, err: errors.New("offline")}), "it tries again")
	assert.True(t, m.Unsent())
}

// A block too long for the stream ends it each time.
func TestChat_WaitsBeforeStreamingATurnAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := New(t.Context(), turn("1", model.PhaseRunning).Run, Config{Client: apiclient.New("http://127.0.0.1:0", ""), Loc: time.UTC})
		defer m.Close()
		load := func() tea.Cmd {
			m.Load()
			m.chat = &server.ChatBody{Turns: []server.ChatTurn{turn("1", model.PhaseRunning)}}
			return m.stream()
		}
		start := time.Now()
		ended := load()()
		assert.Zero(t, time.Since(start))
		m.Update(ended)
		load()()
		assert.Equal(t, retryDelay, time.Since(start))
	})
}

func TestChat_ClickAnswers(t *testing.T) {
	m, calls := open(t, turn("1", model.PhaseRunning, tool("a", "rm -r old", model.ChatWaiting)))
	lines := strings.Split(screen(m), "\n")
	require.Len(t, lines, 30)
	y := 28
	x := strings.Index(lines[y], "Allow for this chat")
	require.Positive(t, x)
	assert.Nil(t, m.Click(x, y), "a double click on the last question doesn't answer this one")
	m.askedAt = m.askedAt.Add(-answerDelay)
	cmd := m.Click(x, y)
	require.NotNil(t, cmd)
	cmd()
	assert.Equal(t, []string{"/api/runs/1/answer allow_in_chat"}, *calls)
	assert.Nil(t, m.Click(x, y), "one answer at a time")
}

func TestChat_TurnStartedElsewhere(t *testing.T) {
	m, _ := open(t, turn("1", model.PhaseEnded, block("b", model.ChatText, "Done.")))
	require.Nil(t, m.ApplyRun(model.Run{ID: "2", ChatID: new("other")}))
	require.NotNil(t, m.ApplyRun(model.Run{ID: "2", ChatID: new("1"), Status: model.PhaseRunning, Message: new("from the web")}))
	assert.Contains(t, screen(m), "from the web")
	assert.Contains(t, screen(m), "Claude is working")

	m.ApplyRun(model.Run{ID: "2", ChatID: new("1"), Status: model.PhaseEnded, EndReason: new(model.ReasonStopped)})
	m.ApplyRun(model.Run{ID: "2", ChatID: new("1"), Status: model.PhaseRunning})
	assert.Contains(t, screen(m), "Stopped.", "a late event doesn't bring it back")
}

// Someone replying from the web UI doesn't pull a TUI reader away from what
// they scrolled up to.
func TestChat_TurnStartedElsewhereLeavesTheReaderBe(t *testing.T) {
	m, _ := open(t, turn("1", model.PhaseEnded, block("b", model.ChatText, strings.Repeat("A long answer.\n\n", 40))))
	m.ScrollBy(-1000)
	require.Zero(t, m.scroll)
	m.ApplyRun(model.Run{ID: "2", ChatID: new("1"), Status: model.PhaseRunning, Message: new("from the web")})
	assert.Zero(t, m.scroll)
	assert.False(t, m.follow)
}

// A long MCP tool name is cut, so what went wrong still shows at the right.
func TestChat_LongToolNameFits(t *testing.T) {
	long := tool("a", "https://example.com", model.ChatFailed)
	long.Tool, long.ExitCode = "mcp__plugin_playwright_playwright__browser_navigate_and_wait_for_load", new(2)
	m, _ := open(t, turn("1", model.PhaseEnded, block("p", model.ChatPrompt, "Look."), long, block("b", model.ChatText, "Done.")))
	keyPress(m, "]", "]", "enter") // prompt, steps
	require.Contains(t, screen(m), "exit 2")
	for _, line := range strings.Split(screen(m), "\n") {
		assert.LessOrEqual(t, ansi.StringWidth(line), 80, line)
	}
}

func TestChat_ReadOnlyCantReply(t *testing.T) {
	m, _ := open(t, turn("1", model.PhaseEnded, tool("a", "rm -r old", model.ChatWaiting)))
	m.cfg.ReadOnly = true
	assert.Contains(t, screen(m), "read-only")
	assert.Nil(t, keyPress(m, "right", "enter", "enter"))
	assert.False(t, m.Writing())
}

func TestChat_FitsItsSize(t *testing.T) {
	long := strings.Repeat("word ", 60)
	m, _ := open(t, turn("1", model.PhaseEnded, block("p", model.ChatPrompt, long),
		block("b", model.ChatText, long+"\n\n- "+long+"\n\n```\n"+strings.Repeat("x", 300)+"\n```\n\n| a | b |\n|---|---|\n| "+long+" | 日本語 |")))
	for _, size := range [][2]int{{24, 8}, {52, 19}, {200, 50}} {
		m.SetSize(size[0], size[1])
		m.changed()
		lines := strings.Split(m.View(), "\n")
		assert.Len(t, lines, size[1])
		for _, l := range lines {
			assert.Equal(t, size[0], ansi.StringWidth(l), "%q", ansi.Strip(l))
		}
	}
}

func TestMarkdown(t *testing.T) {
	plain := func(md string) string { return ansi.Strip(strings.Join(markdown(md, 40), "\n")) }
	assert.Equal(t, "Fix", plain("## Fix"))
	assert.Equal(t, "• run rustic unlock\n• read on (https://x.y)", plain("- run `rustic unlock`\n* [read on](https://x.y)"))
	assert.Equal(t, "1. a **b** c", plain("1. `a **b** c`"), "code stays as written")
	assert.Equal(t, "2 * 3 * 4", plain("2 * 3 * 4"))
	assert.Contains(t, plain("| a | b |\n|--|--|\n| 1 | 2 |"), "│ 1 │ 2 │")
	// Nothing an agent says may drive the terminal.
	assert.NotContains(t, strings.Join(markdown("hi \x1b]52;c;cm0=\x07\x1b[2Jthere", 40), ""), "\x1b]52")
}
