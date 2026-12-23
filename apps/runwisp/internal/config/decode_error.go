// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
)

// LocatedError is a config error with a source location, for `runwisp validate
// --json`. Line and Column are 1-based (0 = unknown); Key is the dotted key
// path when known. Only parse-time errors carry one; semantic validation errors
// are message-only.
type LocatedError struct {
	Msg    string
	Key    string
	Line   int
	Column int
}

func (e *LocatedError) Error() string { return e.Msg }

func keyPath(key toml.Key) string {
	return strings.Join([]string(key), ".")
}

// formatDecodeError turns go-toml's errors into errors an operator can
// read. The library's strict-mode message doesn't name the field, so it is
// pulled out of the wrapped error list.
func formatDecodeError(err error, located bool) error {
	if strict, ok := errors.AsType[*toml.StrictMissingError](err); ok {
		// One located error per unknown key, so `validate --json` reports them all.
		if len(strict.Errors) > 0 {
			errs := make([]error, 0, len(strict.Errors))
			for i := range strict.Errors {
				de := strict.Errors[i]
				row, col := position(de, located)
				errs = append(errs, &LocatedError{
					Msg:    fmt.Sprintf("failed to parse config file:%s", formatOneStrictMissing(de, located)),
					Key:    keyPath(de.Key()),
					Line:   row,
					Column: col,
				})
			}
			return errors.Join(errs...)
		}
		return &LocatedError{Msg: "failed to parse config file:"}
	}
	if decode, ok := errors.AsType[*toml.DecodeError](err); ok {
		row, col := position(*decode, located)
		msg, ok := typeMismatch(decode)
		if !ok {
			msg = strings.TrimPrefix(decode.Error(), "toml: ")
			if !located && len(decode.Key()) > 0 {
				msg += " at " + keyPath(decode.Key())
			}
		}
		if located {
			msg += fmt.Sprintf(" at line %d:%d", row, col)
		}
		return &LocatedError{
			Msg:    "failed to parse config file: " + msg,
			Key:    keyPath(decode.Key()),
			Line:   row,
			Column: col,
		}
	}
	return fmt.Errorf("failed to parse config file: %w", err)
}

// go-toml words a type mismatch in terms of Go structs and exposes the types
// nowhere else.
var typeMismatchText = regexp.MustCompile(`cannot decode TOML (.+) into (?:struct field \S+ of type )?(\S+)$`)

// typeMismatch says which TOML type a key needs and which it got.
func typeMismatch(de *toml.DecodeError) (msg string, ok bool) {
	m := typeMismatchText.FindStringSubmatch(de.Error())
	want := typeAt(de.Key())
	if m == nil || want == nil {
		return "", false
	}
	subject, got := keyPath(de.Key()), m[1]
	// The path stops at the list or table when one of its values is what's wrong.
	if (want.Kind() == reflect.Map || want.Kind() == reflect.Slice) && want.String() != m[2] {
		subject, want = "every value in "+subject, want.Elem()
	}
	article := "a "
	if strings.ContainsAny(got[:1], "aeiou") {
		article = "an "
	}
	return fmt.Sprintf("%s must be %s, not %s%s", subject, tomlTypeName(want, keyTail(de.Key()), got), article, got), true
}

func tomlTypeName(t reflect.Type, key, got string) string {
	switch t.Kind() {
	case reflect.String:
		if got == "integer" && durationKey.MatchString(key) {
			return `a string with a unit, like "30s"`
		}
		return "a string"
	case reflect.Bool:
		return "true or false"
	case reflect.Int, reflect.Int64:
		return "a whole number"
	case reflect.Slice:
		return "a list"
	default:
		return "a table"
	}
}

// durationKey matches the keys that take a duration, where a bare number of
// seconds is the usual mistake.
var durationKey = regexp.MustCompile(`(^|_)(timeout|delay|after|jitter|for|graceful_stop|coalesce_window|retry_budget)$`)

// position returns 0, 0 when the error points into TOML the operator never saw.
func position(de toml.DecodeError, located bool) (row, col int) {
	if !located {
		return 0, 0
	}
	return de.Position()
}

// formatOneStrictMissing renders one unknown-key error with its leading
// "\n  " indent and any suggestion or hint.
func formatOneStrictMissing(de toml.DecodeError, located bool) string {
	key := de.Key()
	field := keyTail(key)
	var candidates []string
	// Prefer the segment that failed to match: for [taks.foo] the tail is
	// "foo" but the problem is "taks".
	if seg, cands, ok := unknownKeyInfo(key); ok {
		field, candidates = seg, cands
	}
	at := keyPath(key)
	if located {
		row, col := de.Position()
		at = fmt.Sprintf("line %d:%d", row, col)
	}
	var b strings.Builder
	b.WriteString("\n  ")
	if field != "" {
		fmt.Fprintf(&b, "unknown key %q at %s", field, at)
		// The hint knows what the key is; a lookalike beside it would mislead.
		if hint := sectionHint(key); hint != "" {
			fmt.Fprintf(&b, " — %s", hint)
		} else if suggestion := textutil.Closest(field, candidates); suggestion != "" {
			fmt.Fprintf(&b, " (did you mean %q?)", suggestion)
		}
	} else {
		b.WriteString(de.Error())
	}
	return b.String()
}

func keyTail(key toml.Key) string {
	if len(key) == 0 {
		return ""
	}
	return key[len(key)-1]
}
