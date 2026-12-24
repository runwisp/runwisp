// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package chatpane shows an agent chat in place of a run's log: its live turns
// and, under them, the reply box or the question the agent waits on.
package chatpane

import (
	"context"
	"os/exec"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/keys"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

const (
	retryDelay  = 2 * time.Second
	maxMessage  = 100_000
	maxInputH   = 8
	wheelOrStep = 3
)

// TurnMsg tells the parent the chat goes on in Run. After is the turn before it,
// or "" when the operator started this one here.
type TurnMsg struct {
	Run   model.Run
	After string
}

type OpenLogMsg struct{ Run model.Run }

// The pane's own messages name their chat, since they may arrive after the
// operator has opened another one.
type (
	loadedMsg struct {
		chatID string
		seq    int
		chat   *server.ChatBody
		err    error
	}
	loadMsg      struct{ chatID string }
	connectedMsg struct {
		chatID, runID string
		ch            <-chan model.ChatBlock
	}
	blockMsg struct {
		connectedMsg
		block model.ChatBlock
	}
	streamEndedMsg struct{ chatID string }
	sentMsg        struct {
		chatID, message string
		run             *model.Run
		err             error
	}
)

type Config struct {
	Client   *apiclient.Client
	ReadOnly bool
	Loc      *time.Location
	// Local: the daemon is on this machine, so its agent can be signed in here.
	Local bool
}

type Model struct {
	cfg    Config
	ctx    context.Context //NOSONAR: lifecycle ctx owned by the chat; cancelled via Close()
	cancel context.CancelFunc
	chatID string
	runID  string // the opened run

	chat     *server.ChatBody // nil while loading
	loadErr  string
	seq      int
	streamed string // the run whose blocks stream in
	dropped  string // the run whose stream ended last

	input   textarea.Model
	held    string // sent once the agent is done with its turn
	sending bool
	sendErr string
	asked   string // the open question
	askedAt time.Time
	choice  int // the picked answer to it, -1 for none

	w, h   int
	scroll int
	follow bool
	reveal string // the run to scroll to once it's drawn
	opened map[string]bool
	cursor string
	hover  string
	rows   []row
	rowsW  int // the width rows were drawn at; 0 when they are stale
}

func New(parent context.Context, run model.Run, cfg Config) *Model {
	ctx, cancel := context.WithCancel(parent)
	ta := textarea.New()
	ta.ShowLineNumbers = false
	ta.CharLimit = maxMessage
	ta.MaxHeight = maxInputH
	ta.MaxContentHeight = maxMessage
	ta.DynamicHeight = true
	ta.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("shift+enter", "alt+enter", "ctrl+j"))
	ta.SetStyles(inputStyles())
	ta.SetPromptFunc(2, func(p textarea.PromptInfo) string {
		if p.LineNumber == 0 {
			return "❯ "
		}
		return "  "
	})
	return &Model{
		cfg:    cfg,
		ctx:    ctx,
		cancel: cancel,
		chatID: *run.ChatID,
		runID:  run.ID,
		input:  ta,
		choice: -1,
		reveal: run.ID,
		opened: make(map[string]bool),
	}
}

func inputStyles() textarea.Styles {
	on := uikit.OnBg(uikit.ColorBgLight, uikit.ColorText).Style()
	muted := uikit.OnBg(uikit.ColorBgLight, uikit.ColorTextMuted).Style()
	state := textarea.StyleState{
		Base: on, Text: on, CursorLine: on, EndOfBuffer: muted, Placeholder: muted, Prompt: muted,
		Selection: uikit.OnBg(uikit.ColorPrimaryDim, uikit.ColorTextBright).Style(),
	}
	styles := textarea.DefaultStyles(true)
	styles.Blurred = state
	state.Prompt = uikit.OnBg(uikit.ColorBgLight, uikit.ColorPrimary).Bold(true).Style()
	styles.Focused = state
	styles.Cursor.Color = uikit.ColorPrimary
	return styles
}

func (m *Model) ID() string { return m.chatID }

func (m *Model) Close() { m.cancel() }

func (m *Model) Following() bool { return m.follow }

func (m *Model) Writing() bool { return m.input.Focused() }

func (m *Model) Blur() { m.input.Blur() }

func (m *Model) Unsent() bool {
	return m.held != "" || m.sending || strings.TrimSpace(m.input.Value()) != ""
}

func (m *Model) Reopen(run model.Run) tea.Cmd {
	m.runID, m.reveal = run.ID, run.ID
	return m.Load()
}

func (m *Model) Load() tea.Cmd {
	m.seq++
	seq, client, ctx, chatID, runID := m.seq, m.cfg.Client, m.ctx, m.chatID, m.runID
	if last := m.last(); last != nil {
		runID = last.Run.ID
	}
	return func() tea.Msg {
		// Any of its runs names the chat. The first one may be deleted already.
		chat, err := client.GetChat(ctx, runID)
		return loadedMsg{chatID: chatID, seq: seq, chat: chat, err: err}
	}
}

func (m *Model) last() *server.ChatTurn {
	if m.chat == nil || len(m.chat.Turns) == 0 {
		return nil
	}
	return &m.chat.Turns[len(m.chat.Turns)-1]
}

func (m *Model) working() bool {
	last := m.last()
	return last != nil && !last.Run.Status.IsTerminal()
}

// blocked is why no reply is possible, or "".
func (m *Model) blocked() string {
	if m.cfg.ReadOnly {
		return "You're signed in read-only, so you can't reply."
	}
	if m.chat == nil {
		return ""
	}
	return m.chat.ReplyBlocked
}

func (m *Model) question() *model.ChatBlock {
	last := m.last()
	if last == nil {
		return nil
	}
	i := slices.IndexFunc(last.Blocks, func(b model.ChatBlock) bool { return b.Status == model.ChatWaiting })
	if i < 0 {
		return nil
	}
	return &last.Blocks[i]
}

func (m *Model) Update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case loadedMsg:
		if msg.chatID == m.chatID && msg.seq == m.seq {
			return m.loaded(msg)
		}
	case loadMsg:
		if msg.chatID == m.chatID {
			return m.Load()
		}
	case connectedMsg:
		if msg.chatID == m.chatID {
			return m.listen(msg)
		}
	case blockMsg:
		if msg.chatID == m.chatID {
			m.putBlock(msg.runID, msg.block)
			return m.listen(msg.connectedMsg)
		}
	case streamEndedMsg:
		if msg.chatID == m.chatID {
			// Once more from the server: how the turn ended, and whether a reply
			// is possible now.
			m.streamed, m.dropped = "", m.streamed
			return m.Load()
		}
	case sentMsg:
		if msg.chatID == m.chatID {
			return m.sent(msg)
		}
	default:
		if m.Writing() {
			return m.updateInput(msg)
		}
	}
	return nil
}

func (m *Model) loaded(msg loadedMsg) tea.Cmd {
	if msg.err != nil {
		m.loadErr = msg.err.Error()
		if m.chat == nil || m.working() || m.held != "" {
			return m.retry()
		}
		return nil
	}
	m.chat, m.loadErr = msg.chat, ""
	m.changed()
	return tea.Batch(m.stream(), m.release())
}

func (m *Model) retry() tea.Cmd {
	chatID := m.chatID
	return tea.Tick(retryDelay, func(time.Time) tea.Msg { return loadMsg{chatID: chatID} })
}

func (m *Model) stream() tea.Cmd {
	if !m.working() || m.streamed == m.last().Run.ID {
		return nil
	}
	m.streamed = m.last().Run.ID
	// A stream that ended before its turn could end right away again.
	again := m.streamed == m.dropped
	runID, client, ctx, chatID := m.streamed, m.cfg.Client, m.ctx, m.chatID
	return func() tea.Msg {
		if again {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(retryDelay):
			}
		}
		ch, err := client.StreamChat(ctx, runID)
		if err != nil {
			return streamEndedMsg{chatID: chatID}
		}
		return connectedMsg{chatID: chatID, runID: runID, ch: ch}
	}
}

func (m *Model) listen(c connectedMsg) tea.Cmd {
	if c.runID != m.streamed {
		return nil // a newer turn took over
	}
	return func() tea.Msg {
		block, ok := <-c.ch
		if !ok {
			return streamEndedMsg{chatID: c.chatID}
		}
		return blockMsg{connectedMsg: c, block: block}
	}
}

func (m *Model) putBlock(runID string, block model.ChatBlock) {
	for i := range m.chat.Turns {
		if t := &m.chat.Turns[i]; t.Run.ID == runID {
			t.Blocks = model.PutChatBlock(t.Blocks, block)
			m.changed()
		}
	}
}

// ApplyRun also picks up a turn that was started elsewhere.
func (m *Model) ApplyRun(run model.Run) tea.Cmd {
	last := m.last()
	if last == nil || run.ChatID == nil || *run.ChatID != m.chatID {
		return nil
	}
	for i := range m.chat.Turns {
		t := &m.chat.Turns[i]
		if t.Run.ID != run.ID {
			continue
		}
		if !t.Run.Status.IsTerminal() || run.Status.IsTerminal() {
			t.Run = run
			m.changed()
		}
		return nil
	}
	if run.ID < last.Run.ID {
		return nil
	}
	return m.addTurn(run, last.Run.ID)
}

// addTurn keeps a reader who scrolled up in place, unless the turn is theirs.
func (m *Model) addTurn(run model.Run, after string) tea.Cmd {
	m.chat.Turns = append(m.chat.Turns, server.ChatTurn{Run: run})
	m.reveal = ""
	m.changed()
	return tea.Batch(m.stream(), func() tea.Msg { return TurnMsg{Run: run, After: after} })
}

func (m *Model) send() tea.Cmd {
	message := strings.TrimSpace(m.input.Value())
	if message == "" || m.sending || m.chat == nil {
		return nil
	}
	m.input.Reset()
	if m.working() {
		m.held = join(m.held, message)
		return nil
	}
	return m.post(message)
}

func (m *Model) unhold() {
	m.input.SetValue(join(m.held, m.input.Value()))
	m.held = ""
}

// release sends the held message, unless the turn ended in something to sort out
// first.
func (m *Model) release() tea.Cmd {
	if m.held == "" || m.working() || m.sending {
		return nil
	}
	if m.question() != nil || m.blocked() != "" {
		m.unhold()
		return nil
	}
	message := m.held
	m.held = ""
	return m.post(message)
}

func (m *Model) post(message string) tea.Cmd {
	client, ctx := m.cfg.Client, m.ctx
	return m.start(message, func(runID string) (*model.Run, error) {
		return client.ReplyToChat(ctx, runID, message)
	})
}

// answerDelay keeps the second click of a double click from answering a question
// that has only just replaced another.
const answerDelay = 500 * time.Millisecond

func (m *Model) answer(answer model.ChatAnswer) tea.Cmd {
	question := m.question()
	if question == nil || m.sending || time.Since(m.askedAt) < answerDelay {
		return nil
	}
	client, ctx, block := m.cfg.Client, m.ctx, question.ID
	return m.start("", func(runID string) (*model.Run, error) {
		return client.AnswerChat(ctx, runID, block, answer)
	})
}

func (m *Model) start(message string, request func(runID string) (*model.Run, error)) tea.Cmd {
	m.sending, m.sendErr = true, ""
	runID, chatID := m.last().Run.ID, m.chatID
	return func() tea.Msg {
		run, err := request(runID)
		return sentMsg{chatID: chatID, message: message, run: run, err: err}
	}
}

func (m *Model) sent(msg sentMsg) tea.Cmd {
	m.sending = false
	if msg.err != nil {
		m.sendErr = msg.err.Error()
		m.input.SetValue(join(msg.message, m.input.Value()))
		return m.Load()
	}
	run := *msg.run
	if slices.ContainsFunc(m.chat.Turns, func(t server.ChatTurn) bool { return t.Run.ID == run.ID }) {
		// The event stream brought it in first, or the open agent took the answer.
		return func() tea.Msg { return TurnMsg{Run: run} }
	}
	m.follow = true
	return m.addTurn(run, "")
}

func join(first, second string) string {
	return strings.TrimSpace(first + "\n\n" + second)
}

func (m *Model) Hints() (actions, nav []string) {
	if m.Writing() {
		actions = []string{keys.SendReply.Bar, keys.NewLine.Bar}
		if m.held != "" && m.input.Value() == "" {
			actions = append(actions, "↑ edit")
		}
		return actions, []string{"esc stop writing", keys.Page.Bar}
	}
	switch {
	case m.cursor != "":
		actions = []string{keys.Open.Bar}
		nav = []string{"esc deselect"}
	case m.asks() && m.choice >= 0:
		actions = []string{keys.Approve.Bar, "enter confirm"}
	case m.asks():
		actions = []string{keys.Approve.Bar}
	case m.chat != nil && m.blocked() == "":
		actions = []string{keys.Reply.Bar}
	}
	if m.CanSignIn() {
		actions = append(actions, keys.SignIn.Bar)
	}
	return actions, append(nav, keys.Scroll.Bar, keys.Steps.Bar)
}

var answers = []struct {
	answer model.ChatAnswer
	label  string
}{
	{model.ChatAllow, "Allow"},
	{model.ChatAllowInChat, "Allow for this chat"},
	{model.ChatDeny, "Deny"},
}

// asks reports whether the bar shows a question that can be answered here.
func (m *Model) asks() bool { return m.question() != nil && m.blocked() == "" }

// HandleKey returns handled false for a key the surrounding TUI should take.
func (m *Model) HandleKey(msg tea.KeyPressMsg) (cmd tea.Cmd, handled bool) {
	if m.Writing() {
		return m.handleWritingKey(msg)
	}
	k := msg.String()
	if m.asks() && m.handleChoiceKey(k) {
		return nil, true
	}
	switch k {
	case "enter":
		return m.enter(), true
	case "space":
		if m.cursor != "" {
			return m.activate(m.cursor), true
		}
	case "esc":
		if m.cursor == "" {
			return nil, false
		}
		m.setCursor("")
	case "[":
		m.moveCursor(-1)
	case "]":
		m.moveCursor(1)
	case "up", "k":
		if m.scroll == 0 {
			return nil, false // on to the header
		}
		m.ScrollBy(-1)
	case "down", "j":
		m.ScrollBy(1)
	case "pgup", "ctrl+u":
		m.ScrollBy(-m.visible())
	case "pgdown", "ctrl+d":
		m.ScrollBy(m.visible())
	case "g", "home":
		m.ScrollBy(-len(m.rows))
	case "G", "end":
		m.ScrollBy(len(m.rows))
	case "L":
		return m.signIn(), true
	case "right", "l":
	default:
		return nil, false
	}
	return nil, true
}

func (m *Model) CanSignIn() bool {
	return m.cfg.Local && m.chat != nil && m.chat.SignInCommand != ""
}

// signIn hands the terminal to the agent's own login. The command comes from the
// daemon, so this is only for the one on this machine's socket.
func (m *Model) signIn() tea.Cmd {
	if !m.CanSignIn() {
		return nil
	}
	return tea.ExecProcess(exec.Command("/bin/sh", "-c", m.chat.SignInCommand), nil)
}

// handleChoiceKey moves between the answers. Left of the first one no answer is
// picked, and keys mean what they do everywhere.
func (m *Model) handleChoiceKey(k string) bool {
	switch k {
	case "left", "h":
		if m.choice < 0 {
			return false
		}
		m.choice--
	case "right", "l", "tab":
		m.choice = min(m.choice+1, len(answers)-1)
	default:
		return false
	}
	return true
}

func (m *Model) enter() tea.Cmd {
	switch {
	case m.cursor != "":
		return m.activate(m.cursor)
	case !m.asks():
		return m.write()
	case m.choice < 0:
		m.choice = 0
		return nil
	default:
		return m.answer(answers[m.choice].answer)
	}
}

func (m *Model) write() tea.Cmd {
	if m.chat == nil || m.blocked() != "" || m.asks() {
		return nil
	}
	m.setCursor("")
	return m.input.Focus()
}

func (m *Model) handleWritingKey(msg tea.KeyPressMsg) (tea.Cmd, bool) {
	switch msg.String() {
	case "ctrl+c":
		return nil, false
	case "esc":
		m.Blur()
	case "enter":
		return m.send(), true
	case "pgup":
		m.ScrollBy(-m.visible())
	case "pgdown":
		m.ScrollBy(m.visible())
	case "up":
		if m.held != "" && m.input.Value() == "" {
			m.unhold()
			return nil, true
		}
		return m.updateInput(msg), true
	default:
		m.sendErr = ""
		return m.updateInput(msg), true
	}
	return nil, true
}

func (m *Model) updateInput(msg tea.Msg) tea.Cmd {
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return cmd
}

func (m *Model) Click(x, y int) tea.Cmd {
	if item := m.itemAt(y); item != "" {
		return m.activate(item)
	}
	if y < m.visible() {
		m.Blur()
		return nil
	}
	if !m.asks() {
		return m.write()
	}
	if i := m.answerAt(x, y); i >= 0 {
		return m.answer(answers[i].answer)
	}
	return nil
}

func (m *Model) Hover(y int) {
	if item := m.itemAt(y); item != m.hover {
		m.hover = item
		m.changed()
	}
}

func (m *Model) itemAt(y int) string {
	if i := m.scroll + y; y >= 0 && y < m.visible() && i < len(m.rows) {
		return m.rows[i].item
	}
	return ""
}

func (m *Model) activate(item string) tea.Cmd {
	for _, r := range m.rows {
		if r.item != item {
			continue
		}
		if r.log != nil {
			run := *r.log
			return func() tea.Msg { return OpenLogMsg{Run: run} }
		}
		m.opened[item] = !r.open
		m.follow = false
		m.changed()
		return nil
	}
	return nil
}

// moveCursor starts from what is on screen.
func (m *Model) moveCursor(dir int) {
	rows := m.layout()
	at := slices.IndexFunc(rows, func(r row) bool { return r.item != "" && r.item == m.cursor })
	if at < 0 {
		at = m.scroll - 1
		if dir < 0 {
			at = min(m.scroll+m.visible(), len(rows))
		}
	}
	for i := at + dir; i >= 0 && i < len(rows); i += dir {
		if rows[i].item == "" {
			continue
		}
		m.setCursor(rows[i].item)
		if i < m.scroll || i >= m.scroll+m.visible() {
			m.ScrollBy(i - m.visible()/2 - m.scroll)
		}
		return
	}
}

func (m *Model) setCursor(item string) {
	if m.cursor != item {
		m.cursor = item
		m.changed()
	}
}

func (m *Model) ScrollBy(n int) {
	end := m.maxScroll()
	m.scroll = min(max(m.scroll+n, 0), end)
	m.follow = m.scroll == end
}

func (m *Model) Wheel(dir int) { m.ScrollBy(dir * wheelOrStep) }
