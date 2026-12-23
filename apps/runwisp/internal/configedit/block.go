// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package configedit

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// Moving whole entries between config files as text. `runwisp promote` cuts a
// task's bytes out of the staging file and appends exactly those bytes to the
// operator's runwisp.toml, so comments and formatting survive.

// entryTables are the families an entry can live under. `import` never writes
// [compose.*], so those aren't promotable.
var entryTables = []string{"tasks", "services"}

// Block is one entry's TOML text, cut verbatim out of a document.
type Block struct {
	Name string
	// Table is "tasks" or "services".
	Table string
	// Text includes the lead comments and child tables such as
	// [tasks.backup.env], without trailing blank lines.
	Text string
}

type EntryNotFoundError struct{ Name string }

func (e *EntryNotFoundError) Error() string {
	return fmt.Sprintf("no [tasks.%s] or [services.%s] table found", e.Name, e.Name)
}

// AmbiguousEntryError reports a name declared as both a task and a service.
// Such a config doesn't load, so this only guards against picking one at random.
type AmbiguousEntryError struct{ Name string }

func (e *AmbiguousEntryError) Error() string {
	return fmt.Sprintf("%q is declared as both a task and a service", e.Name)
}

// ExtractBlocks cuts the named entries out of doc, in document order. Every
// range is located before anything is spliced, so the offsets stay valid.
//
// It collapses runs of blank lines in the remainder, so only use it on the
// machine-owned staging file.
func ExtractBlocks(doc []byte, names []string) (remaining []byte, blocks []Block, err error) {
	text := string(doc)
	lines := scanTOMLLines(text)

	spans := make([]blockSpan, 0, len(names))
	for _, name := range names {
		span, err := findBlock(lines, name)
		if err != nil {
			return nil, nil, err
		}
		spans = append(spans, span)
	}
	sortSpans(spans)

	var kept strings.Builder
	cursor := 0
	for _, span := range spans {
		if span.start < cursor {
			continue // a duplicate name in the request; already taken
		}
		kept.WriteString(text[cursor:span.start])
		blocks = append(blocks, Block{
			Name:  span.name,
			Table: span.table,
			Text:  strings.TrimRight(text[span.start:span.end], "\n"),
		})
		cursor = span.end
	}
	kept.WriteString(text[cursor:])

	return []byte(collapseBlankLines(kept.String())), blocks, nil
}

// AppendBlocks appends blocks byte for byte. The end of a document is always a
// safe place in TOML: it can't land inside another table's keys.
func AppendBlocks(doc []byte, blocks []Block) []byte {
	var sb strings.Builder
	sb.WriteString(ensureTrailingNewline(string(doc)))
	for _, b := range blocks {
		sb.WriteString("\n")
		sb.WriteString(strings.TrimRight(b.Text, "\n"))
		sb.WriteString("\n")
	}
	return []byte(sb.String())
}

// HasEntries reports whether doc still declares any task, service or compose
// table, i.e. whether the staging file is still needed.
func HasEntries(doc []byte) bool {
	for _, ln := range scanTOMLLines(string(doc)) {
		if !ln.Code {
			continue
		}
		name, _, ok := tableHeader(ln.Text)
		if !ok {
			continue
		}
		segs, ok := splitDottedKey(name)
		if !ok || len(segs) < 2 {
			continue
		}
		switch segs[0] {
		case "tasks", "services", "compose":
			return true
		}
	}
	return false
}

// EntryNames lists the names ExtractBlocks can cut, in document order.
func EntryNames(doc []byte) []string {
	var names []string
	for _, ln := range scanTOMLLines(string(doc)) {
		if _, name, ok := entryHeader(ln); ok && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

type blockSpan struct {
	name, table string
	start, end  int
}

func sortSpans(spans []blockSpan) {
	slices.SortFunc(spans, func(a, b blockSpan) int { return cmp.Compare(a.start, b.start) })
}

func findBlock(lines []tomlLine, name string) (blockSpan, error) {
	header := -1
	span := blockSpan{name: name}
	for i, ln := range lines {
		table, entry, ok := entryHeader(ln)
		if !ok || entry != name {
			continue
		}
		if header >= 0 {
			return blockSpan{}, &AmbiguousEntryError{Name: name}
		}
		header, span.table = i, table
	}
	if header < 0 {
		return blockSpan{}, &EntryNotFoundError{Name: name}
	}

	span.start = lines[leadStart(lines, header)].Start
	span.end = blockEnd(lines, header, span.table, name)
	return span, nil
}

// entryHeader returns the family and name when ln is an entry's top-level
// header. An array-of-tables header ([[…]]) never is.
func entryHeader(ln tomlLine) (table, name string, ok bool) {
	if !ln.Code {
		return "", "", false
	}
	raw, array, ok := tableHeader(ln.Text)
	if !ok || array {
		return "", "", false
	}
	segs, ok := splitDottedKey(raw)
	if !ok || len(segs) != 2 || !slices.Contains(entryTables, segs[0]) {
		return "", "", false
	}
	return segs[0], segs[1], true
}

// leadStart walks back over the comment lines attached to a header. It stops at
// the `#:schema` directive, so the first block doesn't take it along.
func leadStart(lines []tomlLine, header int) int {
	start := header
	for i := header - 1; i >= 0; i-- {
		trimmed := strings.TrimSpace(lines[i].Text)
		if !lines[i].Code || trimmed == "" || !strings.HasPrefix(trimmed, "#") {
			break
		}
		if isSchemaDirective(trimmed) {
			break
		}
		start = i
	}
	return start
}

// isSchemaDirective matches the `#:schema` editor directive, which belongs to
// the file rather than to a table.
func isSchemaDirective(trimmed string) bool {
	return strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(trimmed, "#")), ":schema")
}

// blockEnd returns the offset just past the block's last non-blank line. The
// lead comments of the next table belong to that table.
func blockEnd(lines []tomlLine, header int, table, name string) int {
	limit := len(lines)
	for i := header + 1; i < len(lines); i++ {
		if lines[i].Code && isForeignHeader(lines[i], table, name) {
			limit = leadStart(lines, i)
			break
		}
	}

	end := lines[header].End
	for i := header + 1; i < limit; i++ {
		if strings.TrimSpace(lines[i].Text) != "" {
			end = lines[i].End
		}
	}
	return end
}

// isForeignHeader reports whether a line opens a table other than [table.name]
// or one of its children.
func isForeignHeader(ln tomlLine, table, name string) bool {
	raw, _, ok := tableHeader(ln.Text)
	if !ok {
		return false
	}
	segs, ok := splitDottedKey(raw)
	if !ok {
		// A header we can't read is still a header: stop rather than swallow it.
		return true
	}
	return len(segs) < 2 || segs[0] != table || segs[1] != name
}

// collapseBlankLines squeezes runs of blank lines down to one. It uses the
// scanner because blank lines inside a multi-line string are part of a `run`
// script and must stay.
func collapseBlankLines(text string) string {
	var sb strings.Builder
	prevBlank := true // start-of-file counts as blank, so leading padding is dropped
	for _, ln := range scanTOMLLines(text) {
		blank := ln.Code && strings.TrimSpace(ln.Text) == ""
		if blank && prevBlank {
			continue
		}
		sb.WriteString(ln.Text)
		prevBlank = blank
	}
	return ensureTrailingNewline(strings.TrimRight(sb.String(), "\n"))
}
