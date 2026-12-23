// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"image/color"
	"slices"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

// paramField is one editable row. Its declared kind decides the input: flags
// toggle, strict choices cycle a fixed list, combos cycle a list plus a "custom"
// slot with a free-text input, everything else is free text.
type paramField struct {
	param  model.TaskParam
	input  textinput.Model // free text, and the combo "custom" value
	flagOn bool            // ParamFlag only
	strict bool            // choices set and allow_custom == false
	combo  bool            // choices set and allow_custom == true (choices + custom slot)
	opts   []string        // strict/combo choice options ("" = leave unset)
	selIdx int             // index into opts; for a combo, len(opts) is the custom slot
	// includeOverride is the operator's explicit ctrl+t choice for a free-text field.
	// Nil means auto: blank is omitted, filled is sent. Unused by flags and strict
	// selectors.
	includeOverride *bool
}

func (f *paramField) onCustom() bool { return f.combo && f.selIdx == len(f.opts) }

func (f *paramField) cycleSel(delta int) {
	n := len(f.opts)
	if f.combo {
		n++
	}
	f.selIdx = (f.selIdx + delta + n) % n
}

func (f *paramField) choiceLabel() string {
	if f.onCustom() {
		return "✎ custom…"
	}
	if v := f.opts[f.selIdx]; v != "" {
		return v
	}
	return "(unset)"
}

// focusPart tells apart the two focus stops of a combo on its custom slot: the
// selector, where ←/→ cycle, and the text input, where they move the cursor.
// Every other field has only focusMain.
type focusPart int

const (
	focusMain focusPart = iota
	focusCustom
)

// ParamFormDialog collects values for a task's declared parameters before a
// manual trigger. It mirrors the daemon's resolve rules, so mistakes surface
// before the request is sent.
type ParamFormDialog struct {
	taskName string
	fields   []paramField
	focus    int
	part     focusPart
	submit   func(map[string]*string) tea.Cmd
	errLine  string
	// zones is for mouse hit-testing, rebuilt every View(): one entry per field, in
	// absolute rows.
	zones []paramZone
}

// paramZone is a field's clickable region in absolute rows. top..bottom spans the
// whole field, valueY is the value row, customY the combo's custom-input row or
// -1.
type paramZone struct {
	field   int
	top     int
	bottom  int
	valueY  int
	customY int
}

// NewParamFormDialog calls submit with the collected values when the operator
// confirms a valid form.
func NewParamFormDialog(taskName string, params []model.TaskParam, submit func(map[string]*string) tea.Cmd) *ParamFormDialog {
	fields := make([]paramField, 0, len(params))
	for _, p := range params {
		fields = append(fields, newParamField(p))
	}
	d := &ParamFormDialog{taskName: taskName, fields: fields, submit: submit}
	d.syncFocus()
	return d
}

func newParamField(p model.TaskParam) paramField {
	f := paramField{param: p}
	switch {
	case p.Kind == model.ParamFlag:
		f.flagOn = p.Default != nil && *p.Default == "true"
	case len(p.Choices) > 0:
		// Optional choices get a leading "unset" slot; required ones must pick a member.
		if !p.Required {
			f.opts = append(f.opts, "")
		}
		f.opts = append(f.opts, p.Choices...)
		if !p.AllowCustom {
			f.strict = true
			f.selIdx = max(optionIndex(f.opts, p.Default), 0)
			break
		}
		f.combo = true
		f.input = newTextInput(nil)
		seedCombo(&f, p.Default)
	default:
		f.input = newTextInput(p.Default)
	}
	return f
}

// seedCombo positions a combo from its declared default: a listed choice is
// highlighted, any other value pre-fills the custom slot, and no default starts
// on the first slot.
func seedCombo(f *paramField, def *string) {
	if def == nil || *def == "" {
		f.selIdx = 0
		return
	}
	if i := optionIndex(f.opts, def); i >= 0 {
		f.selIdx = i
		return
	}
	f.selIdx = len(f.opts) // custom slot
	f.input.SetValue(*def)
	f.input.CursorEnd()
}

func optionIndex(opts []string, def *string) int {
	if def == nil {
		return -1
	}
	return slices.Index(opts, *def)
}

func newTextInput(def *string) textinput.Model {
	ti := textinput.New()
	ti.CharLimit = 1024
	ti.SetWidth(40)
	ti.SetStyles(uikit.InputStyles(uikit.ColorBgLight))
	if def != nil {
		ti.SetValue(*def)
	}
	return ti
}

// supplied gives every declared parameter a key, so a blank field is an explicit
// omit (nil). The daemon would fill an absent key from the default.
func (d *ParamFormDialog) supplied() map[string]*string {
	out := make(map[string]*string, len(d.fields))
	for i := range d.fields {
		out[d.fields[i].param.Key] = d.fields[i].suppliedValue()
	}
	return out
}

// suppliedValue is what to send for a field: nil omits the parameter, any other
// value, "" included, is sent as is.
func (f *paramField) suppliedValue() *string {
	switch {
	case f.param.Kind == model.ParamFlag:
		return new(strconv.FormatBool(f.flagOn))
	case f.strict, f.combo && !f.onCustom():
		if v := f.opts[f.selIdx]; v != "" {
			return &v
		}
		return nil
	default:
		v := f.input.Value()
		if f.included() {
			return &v
		}
		return nil
	}
}

// supportsInclude: only free-text fields offer ctrl+t, as a blank there could mean
// "omit" or "empty string".
func (f *paramField) supportsInclude() bool {
	return f.param.Kind != model.ParamFlag && !f.strict && (!f.combo || f.onCustom())
}

func (f *paramField) included() bool {
	if f.includeOverride != nil {
		return *f.includeOverride
	}
	return strings.TrimSpace(f.input.Value()) != ""
}

func (f *paramField) toggleInclude() {
	f.includeOverride = new(!f.included())
}

// includeMarker says what a free-text field will send: "(omitted)" when dropped,
// "(empty)" for an included empty string, else nothing.
func (f *paramField) includeMarker() string {
	if !f.supportsInclude() {
		return ""
	}
	if !f.included() {
		return "  (omitted)"
	}
	if f.input.Value() == "" {
		return "  (empty)"
	}
	return ""
}

// Update returns a command and whether the dialog should close.
func (d *ParamFormDialog) Update(msg tea.Msg) (tea.Cmd, bool) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		return d.handleKeyMsg(msg)
	case tea.MouseClickMsg:
		if msg.Button == tea.MouseLeft {
			d.handleClick(msg.X, msg.Y)
		}
		return nil, false
	case tea.MouseWheelMsg:
		switch msg.Button {
		case tea.MouseWheelUp:
			d.focusPrev()
		case tea.MouseWheelDown:
			d.focusNext()
		}
		return nil, false
	}
	return nil, false
}

func (d *ParamFormDialog) handleKeyMsg(keyMsg tea.KeyPressMsg) (tea.Cmd, bool) {
	switch keyMsg.String() {
	case "esc":
		return nil, true
	case "enter":
		return d.trySubmit()
	case "tab", "down":
		d.focusNext()
		return nil, false
	case "shift+tab", "up":
		d.focusPrev()
		return nil, false
	}
	return d.handleFieldKey(keyMsg)
}

func (d *ParamFormDialog) handleClick(_, y int) {
	for _, z := range d.zones {
		if y < z.top || y > z.bottom {
			continue
		}
		d.focus = z.field
		if z.customY >= 0 && y == z.customY {
			d.part = focusCustom
		} else {
			d.part = focusMain
		}
		d.syncFocus()
		if y == z.valueY {
			d.activateOnClick(z.field)
		}
		return
	}
}

// activateOnClick acts like the control's primary key. A combo's selector row
// stays clickable on the custom slot, as that is how a click leaves it.
// ponytail: selectors only cycle forward on click; the wheel and ←/→ go back.
func (d *ParamFormDialog) activateOnClick(i int) {
	f := &d.fields[i]
	switch {
	case f.param.Kind == model.ParamFlag:
		f.flagOn = !f.flagOn
	case f.strict, f.combo:
		f.cycleSel(1)
	}
}

func (d *ParamFormDialog) handleFieldKey(keyMsg tea.KeyPressMsg) (tea.Cmd, bool) {
	if len(d.fields) == 0 {
		return nil, false
	}
	f := &d.fields[d.focus]
	// Before the textinput sees the key, so it never collides with editing.
	if keyMsg.String() == "ctrl+t" && f.supportsInclude() {
		f.toggleInclude()
		return nil, false
	}
	if d.part == focusCustom {
		var cmd tea.Cmd
		f.input, cmd = f.input.Update(keyMsg)
		return cmd, false
	}
	return f.handleMainKey(keyMsg), false
}

// handleMainKey routes a key on a field's primary stop by kind. A combo only
// cycles here; its custom input is a separate stop.
func (f *paramField) handleMainKey(keyMsg tea.KeyPressMsg) tea.Cmd {
	key := keyMsg.String()
	switch {
	case f.param.Kind == model.ParamFlag:
		f.toggleFlag(key)
	case f.strict, f.combo:
		switch key {
		case "left", "h":
			f.cycleSel(-1)
		case "right", "l":
			f.cycleSel(1)
		}
	default:
		var cmd tea.Cmd
		f.input, cmd = f.input.Update(keyMsg)
		return cmd
	}
	return nil
}

// toggleFlag accepts space, x and the arrow keys that cycle selectors, so the
// footer's arrow hint holds for flags too.
func (f *paramField) toggleFlag(key string) {
	switch key {
	case "space", "x", "left", "right", "h", "l":
		f.flagOn = !f.flagOn
	}
}

// trySubmit validates like the daemon does. On failure it shows the error inline
// and keeps the form open.
func (d *ParamFormDialog) trySubmit() (tea.Cmd, bool) {
	supplied := d.supplied()
	if _, err := model.ResolveParamValues(d.paramList(), supplied); err != nil {
		d.errLine = err.Error()
		return nil, false
	}
	return d.submit(supplied), true
}

func (d *ParamFormDialog) paramList() []model.TaskParam {
	params := make([]model.TaskParam, len(d.fields))
	for i, f := range d.fields {
		params[i] = f.param
	}
	return params
}

func (d *ParamFormDialog) focusNext() {
	if len(d.fields) == 0 {
		return
	}
	if d.part == focusMain && d.fields[d.focus].onCustom() {
		d.part = focusCustom
	} else {
		d.focus = (d.focus + 1) % len(d.fields)
		d.part = focusMain
	}
	d.syncFocus()
}

func (d *ParamFormDialog) focusPrev() {
	if len(d.fields) == 0 {
		return
	}
	if d.part == focusCustom {
		d.part = focusMain
	} else {
		d.focus = (d.focus - 1 + len(d.fields)) % len(d.fields)
		if d.fields[d.focus].onCustom() {
			d.part = focusCustom
		}
	}
	d.syncFocus()
}

// syncFocus focuses only the text input of the active stop, so one cursor shows.
func (d *ParamFormDialog) syncFocus() {
	for i := range d.fields {
		f := &d.fields[i]
		if f.param.Kind == model.ParamFlag || f.strict {
			continue
		}
		host := focusMain
		if f.combo {
			host = focusCustom
		}
		if i == d.focus && d.part == host {
			f.input.Focus()
		} else {
			f.input.Blur()
		}
	}
}

func (d *ParamFormDialog) View(screenWidth, screenHeight int) string {
	dialogWidth, innerWidth := modalDimensions(screenWidth, 64, 48)

	lines := modalHeader("Run "+d.taskName, innerWidth, uikit.ColorTextBright)
	d.zones = d.zones[:0]
	// Track the visual row, not the slice index: a long value wraps into several
	// rows, which would shift every click zone below it.
	visual := visualRows(lines)
	for i := range d.fields {
		// The custom row's 6-cell indent, the "> " prompt and the cursor cell.
		d.fields[i].input.SetWidth(max(innerWidth-6-2-1, 8))
		fieldLines := d.renderField(i, innerWidth)
		top := visual
		valueY := top + lipgloss.Height(fieldLines[0]) // value sits below the label
		customY := -1
		if d.fields[i].onCustom() {
			customY = valueY + lipgloss.Height(fieldLines[1]) // custom sits below the value
		}
		lines = append(lines, fieldLines...)
		visual = visualRows(lines)
		// Card rows for now, shifted to screen rows once laid out.
		d.zones = append(d.zones, paramZone{
			field: i, top: top, bottom: visual - 1, valueY: valueY, customY: customY,
		})
	}
	if d.errLine != "" {
		lines = append(lines,
			modalLeftLine("⚠ "+d.errLine, innerWidth, uikit.ColorError),
		)
	}
	lines = append(lines, modalFooter(d.footerHint(), innerWidth)...)

	box := renderModalBox(screenWidth, screenHeight, dialogWidth, uikit.ColorPrimary, lines)
	// Row 0 of the card is the accent bar.
	off := box.top + 1
	for k := range d.zones {
		d.zones[k].top += off
		d.zones[k].bottom += off
		d.zones[k].valueY += off
		if d.zones[k].customY >= 0 {
			d.zones[k].customY += off
		}
	}
	return box.view
}

// footerHint leads with the action of the focused stop, so it never advertises a
// key that does nothing there.
func (d *ParamFormDialog) footerHint() string {
	const tail = "↑/↓ move · enter run · esc cancel"
	lead := ""
	if len(d.fields) > 0 {
		f := d.fields[d.focus]
		switch {
		case f.param.Kind == model.ParamFlag:
			lead = "space toggle"
		case d.part == focusCustom, !f.strict && !f.combo:
			lead = "type to edit · ctrl+t omit/empty"
		default: // strict or combo selector on its main stop
			lead = "←/→ choose"
		}
	}
	if lead == "" {
		return tail
	}
	return lead + " · " + tail
}

func (d *ParamFormDialog) renderField(i, innerWidth int) []string {
	f := d.fields[i]
	focused := i == d.focus

	label := f.param.Key
	if f.param.Required {
		label += " *"
	}
	labelFg := uikit.ColorText
	prefix := "  "
	if focused {
		labelFg = uikit.ColorTextBright
		prefix = "▶ "
	}

	// On the value row the marker would sit past the input's padded width.
	out := []string{modalLeftLineRich(innerWidth,
		modalSeg(prefix+label, labelFg),
		modalSeg(f.includeMarker(), uikit.ColorTextMuted),
	)}

	var value string
	switch {
	case f.param.Kind == model.ParamFlag:
		box := "[ ]"
		state := "off"
		if f.flagOn {
			box = "[x]"
			state = "on"
		}
		value = box + " " + state
	case f.strict, f.combo:
		value = "‹ " + f.choiceLabel() + " ›"
	default:
		value = f.input.View()
	}
	if focused && f.param.Kind == model.ParamFlag {
		// Only the focused flag shows its toggle keys.
		out = append(out, modalLeftLineRich(innerWidth,
			modalSeg("    "+value, uikit.ColorText),
			modalSeg("      space / ←→ toggle", uikit.ColorTextMuted),
		))
	} else {
		out = append(out, modalIndentedLine(4, value, innerWidth, uikit.ColorText))
	}

	if f.onCustom() {
		rowPrefix := "      "
		if focused && d.part == focusCustom {
			rowPrefix = "    ▸ "
		}
		out = append(out, modalLeftLine(rowPrefix+f.input.View(), innerWidth, uikit.ColorText))
	}
	if f.param.Description != "" {
		out = append(out, modalIndentedLine(4, f.param.Description, innerWidth, uikit.ColorTextMuted))
	}
	return out
}

// visualRows counts the terminal rows the lines occupy once wrapped.
func visualRows(lines []string) int {
	n := 0
	for _, ln := range lines {
		n += lipgloss.Height(ln)
	}
	return n
}

func modalLeftLine(text string, innerWidth int, fg color.Color) string {
	return uikit.OnBg(uikit.ColorBgLight, fg).
		Style().Width(innerWidth).
		Align(lipgloss.Left).
		Render(text)
}

// modalIndentedLine is modalLeftLine with a hanging indent for wrapped text.
func modalIndentedLine(indent int, text string, innerWidth int, fg color.Color) string {
	return uikit.OnBg(uikit.ColorBgLight, fg).
		Style().Width(innerWidth).
		PaddingLeft(indent).
		Render(text)
}

// modalLeftLineRich is modalLeftLine built from separately coloured segments.
func modalLeftLineRich(innerWidth int, segments ...string) string {
	return lipgloss.NewStyle().
		Background(uikit.ColorBgLight).
		Width(innerWidth).
		Align(lipgloss.Left).
		Render(strings.Join(segments, ""))
}
