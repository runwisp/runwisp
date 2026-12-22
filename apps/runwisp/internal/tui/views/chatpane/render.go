// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package chatpane

import (
	"fmt"
	"image/color"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

const (
	// maxTextW keeps prose readable on a wide terminal.
	maxTextW = 100
	margin   = 2
	// askWait is how long the agent waits for an answer (the executor's
	// agentAskWait).
	askWait = 5 * time.Minute
)

// row is one drawn line of the chat.
type row struct {
	text string
	run  string     // on a turn's first line: its run
	item string     // what enter or a click opens, "" for nothing
	open bool       // item is open
	log  *model.Run // item opens this run's log instead
}

// changed has the rows drawn again.
func (m *Model) changed() {
	m.rowsW = 0
	var asked string
	if q := m.question(); q != nil {
		asked = q.ID
	}
	if asked == m.asked {
		return
	}
	m.asked, m.choice = asked, -1
	if asked != "" {
		m.Blur() // an Enter meant for the reply box or the last question must not answer it
	}
}

// SetSize gives the pane w by h cells.
func (m *Model) SetSize(w, h int) {
	m.w, m.h = w, h
	m.input.MaxHeight = min(maxInputH, max(h/3, 1))
	m.input.SetWidth(m.textW())
}

func (m *Model) textW() int { return max(min(m.w-2*margin, maxTextW), 10) }

// visible is how many rows of the chat show above the bar.
func (m *Model) visible() int { return max(m.h-len(m.bar()), 1) }

func (m *Model) maxScroll() int { return max(len(m.layout())-m.visible(), 0) }

// View draws the pane, h lines high.
func (m *Model) View() string {
	rows := m.layout()
	if m.reveal != "" && m.chat != nil {
		m.revealTurn(rows)
	}
	if m.follow {
		m.scroll = m.maxScroll()
	}
	m.scroll = min(m.scroll, m.maxScroll())
	lines := make([]string, 0, m.h)
	for i := range m.visible() {
		line := ""
		if at := m.scroll + i; at < len(rows) {
			line = rows[at].text
		}
		lines = append(lines, uikit.PadLine(line, m.w, uikit.ColorBg))
	}
	return strings.Join(append(lines, m.bar()...), "\n")
}

// revealTurn opens a finished turn at its start, where its answer can be read
// from the top, and one the agent still works on at its end.
func (m *Model) revealTurn(rows []row) {
	m.follow = m.working() && m.last().Run.ID == m.reveal
	if i := slices.IndexFunc(rows, func(r row) bool { return r.run == m.reveal }); i >= 0 {
		m.scroll = i
	}
	m.reveal = ""
}

// layout draws the turns, again only when something changed.
func (m *Model) layout() []row {
	if m.rowsW == m.w && m.w > 0 {
		return m.rows
	}
	p := painter{m: m, w: m.textW()}
	switch {
	case m.chat != nil:
		for i := range m.chat.Turns {
			p.turn(&m.chat.Turns[i], i == len(m.chat.Turns)-1)
		}
	case m.loadErr != "":
		p.text("Couldn't load the chat: "+m.loadErr, uikit.ColorError)
	default:
		p.text("Loading the chat…", uikit.ColorTextMuted)
	}
	m.rows, m.rowsW = p.rows, m.w
	return m.rows
}

// painter draws turns into rows.
type painter struct {
	m    *Model
	w    int
	rows []row
}

func (p *painter) add(r row, line string) {
	r.text = uikit.FillBg(margin, uikit.ColorBg) + line
	p.rows = append(p.rows, r)
}

func (p *painter) lines(indent int, lines []string) {
	for _, l := range lines {
		p.add(row{}, uikit.FillBg(indent, uikit.ColorBg)+l)
	}
}

// gap leaves one empty line before what comes next.
func (p *painter) gap() {
	if n := len(p.rows); n > 0 && p.rows[n-1].text != "" {
		p.rows = append(p.rows, row{})
	}
}

// text draws plain words as they are.
func (p *painter) text(text string, fg color.Color) { p.indented(0, text, fg) }

func (p *painter) indented(indent int, text string, fg color.Color) {
	for _, line := range plainLines(text) {
		p.lines(indent, wrap(uikit.OnBg(uikit.ColorBg, fg).Render(line), p.w-indent))
	}
}

// item draws one line that opens to more: its mark, a name, a summary cut to
// fit, and at the right what went wrong and a note.
func (p *painter) item(r row, indent int, mark, name, summary, failed, note string) {
	bg := uikit.ColorBg
	switch r.item {
	case p.m.cursor:
		bg = uikit.ColorSidebarActive
	case p.m.hover:
		bg = uikit.ColorBgRaised
	}
	on := func(fg color.Color, s string) string { return uikit.OnBg(bg, fg).Render(s) }
	markFg := uikit.ColorTextMuted
	switch {
	case mark == uikit.MarkRunning.Glyph:
		markFg = uikit.MarkRunning.Color
	case mark != "":
	case r.open:
		mark = "▾"
	default:
		mark = "▸"
	}
	right := on(uikit.ColorTextMuted, note)
	if failed != "" {
		right = on(uikit.ColorError, failed+"  ") + right
	}
	w := p.w - indent
	left := on(markFg, mark+" ")
	if name != "" {
		// A long MCP tool name leaves room for what is right of it.
		name = uikit.TruncateToWidth(name, max(w-lipgloss.Width(left)-lipgloss.Width(right)-4, 1))
		left += uikit.OnBg(bg, uikit.ColorTextDim).Bold(true).Render(name + "  ")
	}
	room := w - lipgloss.Width(left) - lipgloss.Width(right) - 2
	summary = uikit.TruncateToWidth(summary, room)
	line := uikit.PadLine(left+on(uikit.ColorTextDim, summary), w-lipgloss.Width(right), bg) + right
	p.add(r, uikit.FillBg(indent, uikit.ColorBg)+line)
}

// open is whether an item is open; def unless the operator changed it.
func (p *painter) open(id string, def bool) bool {
	if open, set := p.m.opened[id]; set {
		return open
	}
	return def
}

// endings are how a turn ended when its blocks don't say so themselves.
var endings = map[model.EndReason]string{
	model.ReasonStopped:       "Stopped.",
	model.ReasonTimeout:       "Ran out of time.",
	model.ReasonCrashed:       "Cut off: the daemon was killed while the agent worked.",
	model.ReasonDaemonStopped: "Cut off: the daemon was stopped while the agent worked.",
}

var answered = map[model.ChatAnswer]string{
	model.ChatAllow:       "Allowed it.",
	model.ChatAllowInChat: "Allowed it for this chat.",
	model.ChatDeny:        "Said no.",
}

// turn draws one turn the way it reads best: the answer first. While the agent
// works everything shows in order; once it's done, all before its last text
// folds into one line. A turn without an answer keeps its steps, since they are
// all there is.
func (p *painter) turn(t *server.ChatTurn, last bool) {
	p.gap()
	first := len(p.rows)
	var command, prompt *model.ChatBlock
	var body []model.ChatBlock
	for i := range t.Blocks {
		switch b := &t.Blocks[i]; b.Kind {
		case model.ChatCommand:
			command = b
		case model.ChatPrompt:
			prompt = b
		default:
			body = append(body, *b)
		}
	}
	if command != nil {
		p.command(t, command)
	}
	p.said(t, prompt)

	ended := t.Run.Status.IsTerminal()
	if cut := lastText(body); ended && cut > 0 {
		id := t.Run.ID + "/steps"
		open := p.open(id, false)
		p.item(row{item: id, open: open}, 0, "", "", foldLabel(body[:cut]), "", "")
		if open {
			p.blocks(t, 2, body[:cut])
		}
		body = body[cut:]
	}
	p.blocks(t, 0, body)

	if cmd := p.m.chat.SignInCommand; last && cmd != "" {
		p.signIn(cmd)
	}
	busy := slices.ContainsFunc(t.Blocks, func(b model.ChatBlock) bool {
		return b.Status == model.ChatRunning || b.Status == model.ChatWaiting
	})
	switch {
	case !ended && !busy:
		p.gap()
		p.add(row{}, uikit.OnBg(uikit.ColorBg, uikit.ColorRunning).Render("● ")+
			uikit.OnBg(uikit.ColorBg, uikit.ColorTextMuted).Render(p.m.agent()+" is working"))
	case t.Run.EndReason != nil && endings[*t.Run.EndReason] != "":
		p.gap()
		p.text(endings[*t.Run.EndReason], uikit.ColorTextMuted)
	}
	if len(p.rows) > first {
		p.rows[first].run = t.Run.ID
	}
}

func (p *painter) signIn(cmd string) {
	p.gap()
	hint := "Sign in on the machine RunWisp runs on, then reply here to go on:"
	if p.m.CanSignIn() {
		hint = "Press L to sign in here, or run this yourself, then reply to go on:"
	}
	p.text(hint, uikit.ColorText)
	p.lines(0, codeLines([]string{"$ " + cmd}, p.w, uikit.ColorBgLight, uikit.ColorText))
}

func (p *painter) command(t *server.ChatTurn, b *model.ChatBlock) {
	note, failed := blockDuration(b.StartedAt, b.EndedAt), ""
	if b.ExitCode != nil {
		exit := "exit " + strconv.Itoa(*b.ExitCode)
		if b.Status == model.ChatFailed {
			failed = exit
		} else {
			note = exit + "  " + note
		}
	}
	p.item(row{item: t.Run.ID + "/log", log: &t.Run}, 0, "$", "", firstLine(b.Input), failed, note)
}

// said draws what started the turn: the operator's reply, or the task's prompt.
func (p *painter) said(t *server.ChatTurn, prompt *model.ChatBlock) {
	var words string
	switch {
	case prompt != nil && prompt.Answer != "":
		words = answered[prompt.Answer]
	case t.Run.Message != nil:
		words = *t.Run.Message // from the run until its first block is in
	case prompt != nil:
		id := t.Run.ID + "/" + prompt.ID
		open := p.open(id, false)
		summary := firstLine(prompt.Text)
		if open {
			summary = ""
		}
		p.item(row{item: id, open: open}, 0, "", "Prompt", summary, "", "")
		if open {
			full := prompt.Text
			if prompt.Input != "" {
				full = prompt.Input
			}
			p.indented(2, full, uikit.ColorTextDim)
			p.gap()
		}
		return
	default:
		return
	}
	p.gap()
	bg := func(fg color.Color, s string) string {
		return uikit.PadLine(uikit.OnBg(uikit.ColorBgLight, fg).Render(" "+s), p.w, uikit.ColorBgLight)
	}
	p.add(row{}, bg(uikit.ColorTextMuted, "You · "+p.m.clock(t.Run.CreatedAt)))
	for _, line := range plainLines(words) {
		for _, l := range wrap(line, p.w-2) {
			p.add(row{}, bg(uikit.ColorTextBright, l))
		}
	}
	p.gap()
}

func (p *painter) blocks(t *server.ChatTurn, indent int, blocks []model.ChatBlock) {
	for i := range blocks {
		switch b := &blocks[i]; b.Kind {
		case model.ChatText:
			p.gap()
			p.lines(indent, markdown(b.Text, p.w-indent))
			p.gap()
		case model.ChatError:
			p.gap()
			p.indented(indent, "✗ "+b.Text, uikit.ColorError)
		default:
			p.step(t, indent, b)
		}
	}
}

// step draws one thing the agent did: a line that opens to what went in and
// what came out.
func (p *painter) step(t *server.ChatTurn, indent int, b *model.ChatBlock) {
	thinking := b.Kind == model.ChatThinking
	name, summary := b.Tool, firstLine(b.Input)
	if thinking {
		name, summary = "Thinking", firstLine(b.Text)
	}
	mark, failed, asks := "", "", false
	switch {
	case b.Answer == model.ChatDeny:
		failed = "denied"
	case b.Status == model.ChatRunning:
		mark = uikit.MarkRunning.Glyph
	case b.Status == model.ChatWaiting:
		question := p.m.question()
		if asks = question != nil && question.ID == b.ID && p.m.last().Run.ID == t.Run.ID; !asks {
			failed = "no answer"
		}
	case b.Status == model.ChatFailed && b.ExitCode != nil && *b.ExitCode != 0:
		failed = "exit " + strconv.Itoa(*b.ExitCode)
	case b.Status == model.ChatFailed:
		failed = "failed"
	}
	id := t.Run.ID + "/" + b.ID
	// What is being approved shows in full: the bar may have to cut it.
	open := p.open(id, asks)
	p.item(row{item: id, open: open}, indent, mark, name, summary, failed, blockDuration(b.StartedAt, b.EndedAt))
	if !open {
		return
	}
	indent += 2
	if thinking {
		p.indented(indent, b.Text, uikit.ColorTextDim)
		return
	}
	if b.Input != "" {
		p.lines(indent, codeLines(plainLines(b.Input), p.w-indent, uikit.ColorBgLight, uikit.ColorTextBright))
	}
	if b.Output != "" {
		p.lines(indent, codeLines(plainLines(b.Output), p.w-indent, uikit.ColorBgLight, uikit.ColorTextDim))
	}
}

// --- the bar under the chat ---

// bar draws the bar under the chat: the agent's question while it has one, else
// the reply box, else why there is none.
func (m *Model) bar() []string {
	if m.chat == nil {
		return nil
	}
	on := func(fg color.Color, s string) string { return uikit.OnBg(uikit.ColorBgLight, fg).Render(s) }
	var lines []string
	switch {
	case m.blocked() != "":
		lines = wrap(on(uikit.ColorTextMuted, m.blocked()), m.textW())
	case m.question() != nil:
		lines = m.questionLines(on)
	default:
		if m.held != "" {
			label := on(uikit.ColorTextMuted, "Sent when "+m.agent()+" is done:  ")
			lines = append(lines, label+on(uikit.ColorText, uikit.TruncateToWidth(firstLine(m.held), m.textW()-lipgloss.Width(label))))
		}
		m.input.Placeholder = "Reply to " + m.agent() + "…"
		lines = append(lines, strings.Split(m.input.View(), "\n")...)
	}
	if m.sendErr != "" {
		lines = append(wrap(on(uikit.ColorError, "Not sent: "+m.sendErr), m.textW()), lines...)
	}
	out := []string{uikit.FillBg(m.w, uikit.ColorBgLight)}
	for _, l := range lines {
		out = append(out, uikit.PadLine(uikit.FillBg(margin, uikit.ColorBgLight)+l, m.w, uikit.ColorBgLight))
	}
	return append(out, uikit.FillBg(m.w, uikit.ColorBgLight))
}

func (m *Model) questionLines(on func(color.Color, string) string) []string {
	q := m.question()
	wait := "it stopped waiting; your answer makes it go on"
	if since := m.last().Run.WaitingSince; since != nil {
		wait = "waits until " + m.clock(since.Add(askWait)) + ", then stops"
	}
	lines := wrap(on(uikit.ColorText, m.agent()+" asks to use ")+
		uikit.OnBg(uikit.ColorBgLight, uikit.ColorTextBright).Bold(true).Render(q.Tool)+
		on(uikit.ColorTextMuted, " · "+wait), m.textW())
	input := codeLines(plainLines(q.Input), m.textW(), uikit.ColorBg, uikit.ColorTextBright)
	if limit := max(m.h/4, 1); len(input) > limit {
		more := textutil.Count(len(input)-limit+1, "more line", "more lines")
		input = append(input[:limit-1:limit-1], on(uikit.ColorWarning, "… "+more+", all of it is above"))
	}
	return append(append(append(lines, input...), ""), m.buttons())
}

// buttons is the last line of the bar's question.
func (m *Model) buttons() string {
	var b strings.Builder
	for i, a := range answers {
		style := uikit.BtnBackStyle
		switch {
		case i != m.choice || m.sending:
		case a.answer == model.ChatDeny:
			style = uikit.BtnStopStyle
		default:
			style = uikit.BtnRunNowStyle
		}
		if i > 0 {
			b.WriteString(uikit.FillBg(1, uikit.ColorBgLight))
		}
		b.WriteString(style.Render(a.label))
	}
	return b.String()
}

// answerAt is the answer button at x, y of the pane, or -1.
func (m *Model) answerAt(x, y int) int {
	if y != m.h-2 { // under it is only the bar's empty last line
		return -1
	}
	x0 := margin
	for i, a := range answers {
		x1 := x0 + lipgloss.Width(uikit.BtnBackStyle.Render(a.label))
		if x >= x0 && x < x1 {
			return i
		}
		x0 = x1 + 1
	}
	return -1
}

// --- small helpers ---

// agent is the agent's name.
func (m *Model) agent() string {
	if m.chat != nil && m.chat.Agent == model.AgentCodex {
		return "Codex"
	}
	return "Claude"
}

func (m *Model) clock(t time.Time) string {
	loc := m.cfg.Loc
	if loc == nil {
		loc = time.Local
	}
	return t.In(loc).Format("15:04")
}

// lastText is the index of the last text block, or -1.
func lastText(blocks []model.ChatBlock) int {
	for i := len(blocks) - 1; i >= 0; i-- {
		if blocks[i].Kind == model.ChatText {
			return i
		}
	}
	return -1
}

// foldLabel reads "7 steps · 31s".
func foldLabel(blocks []model.ChatBlock) string {
	steps := 0
	for _, b := range blocks {
		if b.Kind == model.ChatTool {
			steps++
		}
	}
	label := "Thought"
	if steps > 0 {
		label = textutil.Count(steps, "step", "steps")
	}
	if took := blockDuration(blocks[0].StartedAt, blocks[len(blocks)-1].EndedAt); took != "" {
		label += " · " + took
	}
	return label
}

// blockDuration is how long a block took, "" while that isn't known.
func blockDuration(start time.Time, end *time.Time) string {
	if end == nil {
		return ""
	}
	d := max(end.Sub(start), 0)
	if d < 10*time.Second {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return textutil.FormatDuration(d)
}

func firstLine(s string) string { return plainLines(strings.TrimSpace(s))[0] }
