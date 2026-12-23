// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package logsearch

import (
	"bytes"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Term is one compiled log:search term: the literal parts between `*`
// wildcards, in order, and whether its ends must sit on word edges. A `*`
// matches any run of characters on the line, including none.
type Term struct {
	Parts     []string
	WordStart bool
	WordEnd   bool
}

// Terms matches a line that has every term. It reuses a buffer, so it serves one
// goroutine.
type Terms struct {
	terms   []term
	fold    bool
	scratch []byte
}

type term struct {
	parts     [][]byte
	wordStart bool
	wordEnd   bool
}

func NewTerms(terms []Term, caseSensitive bool) (*Terms, error) {
	if len(terms) == 0 {
		return nil, errors.New("logsearch: no terms")
	}
	compiled := make([]term, len(terms))
	for i, t := range terms {
		if len(t.Parts) == 0 {
			return nil, errors.New("logsearch: a term has no parts")
		}
		compiled[i] = term{parts: make([][]byte, len(t.Parts)), wordStart: t.WordStart, wordEnd: t.WordEnd}
		for j, p := range t.Parts {
			if p == "" {
				return nil, errors.New("logsearch: a term has an empty part")
			}
			if !caseSensitive {
				p = strings.ToLower(p)
			}
			compiled[i].parts[j] = []byte(p)
		}
	}
	return &Terms{terms: compiled, fold: !caseSensitive}, nil
}

// Match takes the visible text (VisibleBytes), as log:search does.
func (t *Terms) Match(line []byte) bool {
	if t.fold {
		t.scratch = foldInto(t.scratch, line)
		line = t.scratch
	}
	for _, term := range t.terms {
		if !term.match(line) {
			return false
		}
	}
	return true
}

// match takes the leftmost place for every part but the last, which leaves the
// most room for what follows. Only the last part, which carries WordEnd, has to
// try every occurrence.
func (t term) match(s []byte) bool {
	parts := t.parts
	first, last := parts[0], parts[len(parts)-1]
	startOK := func(i int) bool { return !t.wordStart || wordStartAt(s, i) }
	endOK := func(i int) bool { return !t.wordEnd || wordEndAt(s, i+len(last)) }
	if len(parts) == 1 {
		return find(s, 0, first, func(i int) bool { return startOK(i) && endOK(i) }) >= 0
	}
	i := find(s, 0, first, startOK)
	if i < 0 {
		return false
	}
	pos := i + len(first)
	for _, p := range parts[1 : len(parts)-1] {
		i := bytes.Index(s[pos:], p)
		if i < 0 {
			return false
		}
		pos += i + len(p)
	}
	return find(s, pos, last, endOK) >= 0
}

func find(s []byte, from int, p []byte, ok func(i int) bool) int {
	for from <= len(s) {
		i := bytes.Index(s[from:], p)
		if i < 0 {
			return -1
		}
		if ok(from + i) {
			return from + i
		}
		from += i + 1
	}
	return -1
}

// isWordRune: a word is a run of Unicode letters or digits; everything else,
// `_ - . / :` included, separates words.
func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func wordStartAt(s []byte, i int) bool {
	if i == 0 {
		return true
	}
	r, _ := utf8.DecodeLastRune(s[:i])
	return !isWordRune(r)
}

func wordEndAt(s []byte, j int) bool {
	if j == len(s) {
		return true
	}
	r, _ := utf8.DecodeRune(s[j:])
	return !isWordRune(r)
}
