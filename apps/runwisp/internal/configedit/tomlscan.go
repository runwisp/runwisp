// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package configedit

import (
	"strconv"
	"strings"
)

// The one piece of TOML awareness the text editors share. They must not parse
// and re-render, which would drop the operator's comments, but a `run = """…"""`
// body can hold a line that looks like a table header. scanTOMLLines tells the
// two apart.

type tomlLine struct {
	// Text includes the trailing newline, if there is one.
	Text string
	// Start and End are byte offsets; End is just past the newline.
	Start, End int
	// Code is true when the line begins outside any multi-line string.
	Code bool
}

// scanTOMLLines splits a document into lines and marks those that start inside a
// multi-line string.
//
// It is a lexer, not a parser. The known imprecision is a multi-line string
// whose content ends with a quote (`…""""`): the scanner closes at the first
// `"""`. At worst that refuses an edit, never corrupts one.
func scanTOMLLines(text string) []tomlLine {
	var lines []tomlLine
	inMulti := false
	delim := ""
	// A byte order mark is no part of the first line, or its header isn't seen.
	idx := 0
	if strings.HasPrefix(text, "\ufeff") {
		idx = len("\ufeff")
	}
	for idx < len(text) {
		end := len(text)
		if nl := strings.IndexByte(text[idx:], '\n'); nl >= 0 {
			end = idx + nl + 1
		}
		line := text[idx:end]
		lines = append(lines, tomlLine{Text: line, Start: idx, End: end, Code: !inMulti})
		inMulti, delim = scanLineStrings(line, inMulti, delim)
		idx = end
	}
	return lines
}

// scanLineStrings returns whether the next line starts inside a multi-line
// string, and which delimiter closes it.
func scanLineStrings(line string, inMulti bool, delim string) (bool, string) {
	i := 0
	for i < len(line) {
		if inMulti {
			closeIdx := strings.Index(line[i:], delim)
			if closeIdx < 0 {
				return true, delim
			}
			i += closeIdx + len(delim)
			inMulti, delim = false, ""
			continue
		}
		switch {
		case line[i] == '#':
			return false, "" // rest of the line is a comment
		case strings.HasPrefix(line[i:], `"""`):
			inMulti, delim = true, `"""`
			i += 3
		case strings.HasPrefix(line[i:], "'''"):
			inMulti, delim = true, "'''"
			i += 3
		case line[i] == '"':
			i += skipSingleLineString(line[i:], true)
		case line[i] == '\'':
			i += skipSingleLineString(line[i:], false)
		default:
			i++
		}
	}
	return inMulti, delim
}

// skipSingleLineString returns how many bytes the string at s[0] takes, quotes
// included. An unterminated one takes the rest of the line. basic honours
// backslash escapes.
func skipSingleLineString(s string, basic bool) int {
	quote := s[0]
	for i := 1; i < len(s); i++ {
		if basic && s[i] == '\\' {
			i++
			continue
		}
		if s[i] == quote {
			return i + 1
		}
	}
	return len(s)
}

// tableHeader parses "[daemon]" as ("daemon", false, true) and "[[route]]" as
// ("route", true, true). Callers must check tomlLine.Code first: one line can't
// tell that it sits inside a string.
func tableHeader(line string) (name string, array, ok bool) {
	t := strings.TrimSpace(line)
	if !strings.HasPrefix(t, "[") {
		return "", false, false
	}
	array = strings.HasPrefix(t, "[[")
	open, closeDelim := "[", "]"
	if array {
		open, closeDelim = "[[", "]]"
	}
	rest := t[len(open):]
	end := strings.Index(rest, closeDelim)
	if end < 0 {
		return "", false, false
	}
	name = strings.TrimSpace(rest[:end])
	if name == "" {
		return "", false, false
	}
	after := strings.TrimSpace(rest[end+len(closeDelim):])
	if after != "" && !strings.HasPrefix(after, "#") {
		return "", false, false
	}
	return name, array, true
}

// splitDottedKey splits a header name into unquoted segments, so
// `tasks."my.job"` is ["tasks", "my.job"]. ok is false for a malformed name;
// callers then refuse the edit rather than guess.
func splitDottedKey(name string) (segs []string, ok bool) {
	rest := strings.TrimSpace(name)
	for {
		seg, tail, ok := nextKeySegment(rest)
		if !ok {
			return nil, false
		}
		segs = append(segs, seg)
		if tail == "" {
			return segs, true
		}
		if tail[0] != '.' {
			return nil, false // junk between segments
		}
		if rest = strings.TrimSpace(tail[1:]); rest == "" {
			return nil, false // trailing dot
		}
	}
}

// nextKeySegment returns the first segment unquoted, and the rest with its
// leading dot.
func nextKeySegment(s string) (seg, rest string, ok bool) {
	if s == "" {
		return "", "", false
	}
	if s[0] == '"' || s[0] == '\'' {
		n := skipSingleLineString(s, s[0] == '"')
		if n < 2 || s[n-1] != s[0] {
			return "", "", false // unterminated quote
		}
		if seg, ok = unquoteSegment(s[:n]); !ok {
			return "", "", false
		}
		return seg, strings.TrimSpace(s[n:]), seg != ""
	}
	if end := strings.IndexByte(s, '.'); end >= 0 {
		seg = strings.TrimSpace(s[:end])
		return seg, s[end:], seg != ""
	}
	seg = strings.TrimSpace(s)
	return seg, "", seg != ""
}

// unquoteSegment strips a segment's quotes. A literal ('…') key has no escapes;
// strconv.Unquote covers those of a basic one. ok is false when they don't
// decode, since a wrong name would edit the wrong table.
func unquoteSegment(s string) (string, bool) {
	if s[0] == '\'' {
		return s[1 : len(s)-1], true
	}
	body, err := strconv.Unquote(s)
	if err != nil {
		return "", false
	}
	return body, true
}
