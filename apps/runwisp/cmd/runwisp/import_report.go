// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/runwisp/runwisp/apps/runwisp/internal/importer"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
)

// This file lays out the import report with pure functions of the report and a
// width. It doesn't use text/tabwriter, which counts ANSI escapes as content and
// treats a tab in a `run` script as a column break.

const (
	itemMarkCol   = 2 // two leading spaces, then the mark
	itemNameStart = 4 // mark plus one space
	// Fixed indents, so a long name pushes only its own schedule right.
	itemCommandIndent  = 6
	itemCommandHanging = 8
	itemNoteIndent     = 6
	itemNoteHanging    = 8
	fileNoteIndent     = 2
	fileNoteHanging    = 4
	// maxItemNameWidth keeps one long name from pushing every schedule off the edge.
	maxItemNameWidth = 24
	itemNameGap      = 3
)

// width is the terminal's, 0 when unknown (don't wrap).
type itemLayout struct {
	nameCol int
	width   int
}

func newItemLayout(items []importer.Item, width int) itemLayout {
	longest := 0
	for _, it := range items {
		if w := ansi.StringWidth(rowLabel(it)); w > longest {
			longest = w
		}
	}
	longest = min(longest, maxItemNameWidth)
	return itemLayout{nameCol: longest + itemNameGap, width: width}
}

func rowLabel(it importer.Item) string {
	if it.Name != "" {
		return it.Name
	}
	return it.Source
}

// itemMark returns the one-cell mark for a status. `~` is cyan so that `!` stays
// the only alarm. The default is `?`, not `✓`: a status added later must not read
// as "nothing to look at".
func itemMark(s importer.ItemStatus, st importStyles) string {
	switch s {
	case importer.StatusClean:
		return st.ok.Render("✓")
	case importer.StatusChanged:
		return st.changed.Render("~")
	case importer.StatusBlocked:
		return st.attn.Render("!")
	case importer.StatusSkipped:
		return st.dim.Render("-")
	default:
		return st.attn.Render("?")
	}
}

// importItemLines never truncates the command: a trailing redirect changes what
// the job does with its output, which the operator is here to check.
func importItemLines(it importer.Item, lay itemLayout, st importStyles) []string {
	status := it.Status()
	mark := itemMark(status, st)
	label := rowLabel(it)

	// A skipped row shows its reason where the schedule would be and nests nothing.
	if status == importer.StatusSkipped {
		return []string{headLine(mark, padTo(label, lay.nameCol)+st.dim.Render(it.SkipReason()))}
	}

	var lines []string
	if it.Schedule == "" {
		// The label may be a whole crontab line the parser couldn't read, so it can use
		// the full width and wrap under itself.
		wrapped := wrapAfter(label, lay.width, 0, itemNameStart)
		wrapped[0] = headLine(mark, wrapped[0])
		lines = append(lines, wrapped...)
	} else {
		lines = append(lines, headLine(mark, padTo(label, lay.nameCol)+st.dim.Render(it.Schedule)))
	}

	// No row when there is no command: the nested note already says so.
	if it.Run != "" {
		lines = append(lines, wrapAfter(it.Run, lay.width, itemCommandIndent, itemCommandHanging)...)
	}
	for _, n := range it.Notes {
		lines = append(lines, noteLines(n, lay.width, st, itemNoteIndent, itemNoteHanging)...)
	}
	return lines
}

func headLine(mark, rest string) string {
	return strings.Repeat(" ", itemMarkCol) + mark + " " + rest
}

// importNoteLines renders the notes about the source file as a whole, or nil when
// there are none.
func importNoteLines(notes []importer.Note, width int, st importStyles) []string {
	if len(notes) == 0 {
		return nil
	}
	lines := []string{"", "Notes:"}
	for _, n := range notes {
		lines = append(lines, noteLines(n, width, st, fileNoteIndent, fileNoteHanging)...)
	}
	return lines
}

// noteLines styles only the bullet, so a line break can never land inside an
// escape sequence.
func noteLines(n importer.Note, width int, st importStyles, indent, hanging int) []string {
	bullet := st.dim.Render("•")
	if n.Blocking() {
		bullet = st.attn.Render("!")
	}
	lines := wrapAfter(n.Message, width, 0, hanging)
	lines[0] = strings.Repeat(" ", indent) + bullet + " " + lines[0]
	return lines
}

// importFooterLine is the one-line verdict, or "". It says "review", not "fix",
// because a blocking note doesn't always stop the config loading: an unresolved
// `%(ENV_x)s` loads fine and runs the wrong command. Rows that don't load are
// named.
func importFooterLine(res *importer.Result, unloadable []importer.Item) string {
	var parts []string
	if blocked := res.Tally().Blocked; blocked > 0 {
		// "item", not "task": a blocked row may be a crontab line that never became one.
		parts = append(parts, textutil.Count(blocked, "item", "items")+" "+textutil.Pluralize(blocked, "needs", "need")+" review")
	}
	if len(unloadable) > 0 {
		names := make([]string, len(unloadable))
		for i, it := range unloadable {
			names[i] = it.Name
		}
		parts = append(parts, strings.Join(names, ", ")+" can't load until fixed, so this config won't either")
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "; ") + "."
}

// onlyBlocking keeps the rows that need a human, which --quiet still shows.
func onlyBlocking(items []importer.Item) []importer.Item {
	out := make([]importer.Item, 0, len(items))
	for _, it := range items {
		if it.Status() == importer.StatusBlocked {
			out = append(out, it)
		}
	}
	return out
}
