// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package logsearch searches the log files of runs on demand, by substring,
// regex or word terms (log:search). It has no index and no background work, and
// no state outlives a request.
package logsearch

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

// Matcher decides whether a line matches. It serves one goroutine: each ScanRun
// gets its own.
type Matcher interface {
	Match(line []byte) bool
}

// NewMatcher returns a substring matcher, or an RE2 one when regex is true. An
// empty query or a bad regex is an error.
func NewMatcher(q string, regex, caseSensitive bool) (Matcher, error) {
	if q == "" {
		return nil, fmt.Errorf("logsearch: empty query")
	}
	if regex {
		pat := q
		if !caseSensitive {
			pat = "(?i)" + pat
		}
		re, err := regexp.Compile(pat)
		if err != nil {
			return nil, fmt.Errorf("logsearch: invalid regex: %w", err)
		}
		return re, nil
	}
	if caseSensitive {
		return &Substring{needle: []byte(q)}, nil
	}
	return &Substring{
		needle:          []byte(strings.ToLower(q)),
		caseFold:        true,
		caseFoldScratch: make([]byte, 0, 256),
	}, nil
}

// Substring matches by byte substring. Ignoring case, it reuses one scratch
// buffer for every line.
type Substring struct {
	needle          []byte
	caseFold        bool
	caseFoldScratch []byte
}

func (s *Substring) Match(line []byte) bool {
	if !s.caseFold {
		return bytes.Contains(line, s.needle)
	}
	s.caseFoldScratch = foldInto(s.caseFoldScratch, line)
	return bytes.Contains(s.caseFoldScratch, s.needle)
}

// foldInto writes line lowercased the way strings.ToLower does into scratch,
// growing it as needed, and returns the result.
func foldInto(scratch, line []byte) []byte {
	if cap(scratch) < len(line) {
		scratch = make([]byte, len(line))
	} else {
		scratch = scratch[:len(line)]
	}
	// ASCII fast path: most logs never leave it.
	for i, b := range line {
		if b < utf8MaxASCII {
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			scratch[i] = b
			continue
		}
		// Fold the whole rest by rune. It can grow (each invalid byte becomes a
		// 3-byte U+FFFD), so size the buffer before copying or a long line panics.
		lowered := strings.Map(unicode.ToLower, string(line[i:]))
		need := i + len(lowered)
		if cap(scratch) < need {
			grown := make([]byte, need)
			copy(grown, scratch[:i])
			scratch = grown
		} else {
			scratch = scratch[:need]
		}
		copy(scratch[i:], lowered)
		break
	}
	return scratch
}

// utf8MaxASCII is one past the last ASCII byte; from here on a byte belongs to
// a multi-byte sequence.
const utf8MaxASCII = 0x80
