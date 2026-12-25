// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"slices"
	"strings"
)

const redactMask = "[redacted]"

const (
	// minSecretLine is the shortest line of a multi-line secret masked anywhere
	// in the output. Shorter ones, such as `},` in a JSON key file, would shred
	// ordinary output.
	minSecretLine = 8
	// minWholeLine is the shortest one masked where it is all of an output line,
	// such as the end of a PEM key's base64.
	minWholeLine = 3
	// minPartial is how much of a secret an unfinished line must end with to be
	// masked.
	minPartial = 4
)

// secretRedactor masks the task's secret values in captured output before it
// reaches the disk, the event bus or Station. Output is masked line by line, so
// each line of a multi-line secret counts as a secret of its own.
// ponytail: substring match only. A secret transformed (base64/url-encoded),
// coloured halfway or partially printed is not caught — this keeps a value that
// lands verbatim in stdout/stderr out of the log, it is not a guarantee against
// a program that deliberately mangles it.
type secretRedactor struct {
	values []string
	// wholeLines are the lines too short to mask inside other text.
	wholeLines []string
}

// newSecretRedactor returns nil when there is nothing to redact; all methods
// are no-ops on nil.
func newSecretRedactor(secrets map[string]string) *secretRedactor {
	s := &secretRedactor{}
	for _, v := range secrets {
		if v == "" { // matches everywhere and can't leak anyway
			continue
		}
		s.values = append(s.values, v)
		if !strings.ContainsAny(v, "\r\n") {
			continue
		}
		for line := range strings.FieldsFuncSeq(v, func(r rune) bool { return r == '\n' || r == '\r' }) {
			// Trimmed: the log drops trailing blanks, and a reindented copy still
			// matches.
			switch line = strings.TrimSpace(line); {
			case len(line) >= minSecretLine:
				s.values = append(s.values, line)
			case len(line) >= minWholeLine:
				s.wholeLines = append(s.wholeLines, line)
			}
		}
	}
	if len(s.values) == 0 {
		return nil
	}
	return s
}

// text masks every occurrence of every secret, also where they overlap. A
// left-to-right replacer would mask one and print the rest of the other.
func (s *secretRedactor) text(t string) string {
	if s == nil {
		return t
	}
	if len(s.wholeLines) > 0 && slices.Contains(s.wholeLines, strings.TrimSpace(t)) {
		return redactMask
	}
	var spans [][2]int
	for _, v := range s.values {
		for off := 0; ; {
			i := strings.Index(t[off:], v)
			if i < 0 {
				break
			}
			spans = append(spans, [2]int{off + i, off + i + len(v)})
			off += i + 1
		}
	}
	if len(spans) == 0 {
		return t
	}
	slices.SortFunc(spans, func(a, b [2]int) int { return a[0] - b[0] })
	var out strings.Builder
	last := 0 // end of the text already written or masked
	for i := 0; i < len(spans); {
		start, end := spans[i][0], spans[i][1]
		for i++; i < len(spans) && spans[i][0] < end; i++ {
			end = max(end, spans[i][1])
		}
		out.WriteString(t[last:start])
		out.WriteString(redactMask)
		last = end
	}
	out.WriteString(t[last:])
	return out.String()
}

// row is text that also masks a secret t was cut off in: the row may still be
// printing.
func (s *secretRedactor) row(t string) string {
	t = s.text(t)
	longest := 0
	for _, v := range s.values {
		for n := min(len(v)-1, len(t)); n >= minPartial && n > longest; n-- {
			if strings.HasSuffix(t, v[:n]) {
				longest = n
			}
		}
	}
	if longest == 0 {
		return t
	}
	return t[:len(t)-longest] + redactMask
}

// rows returns a redacted copy: the terminal renderer still owns in.
func (s *secretRedactor) rows(in []string) []string {
	if s == nil {
		return in
	}
	out := make([]string, len(in))
	for i, row := range in {
		out[i] = s.row(row)
	}
	return out
}

func (s *secretRedactor) frames(in [][]string) [][]string {
	if s == nil {
		return in
	}
	out := make([][]string, len(in))
	for i, row := range in {
		out[i] = s.rows(row)
	}
	return out
}
