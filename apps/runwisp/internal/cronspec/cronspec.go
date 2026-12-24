// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package cronspec is the single definition of the cron grammar RunWisp accepts.
// Everything that parses a cron expression must build its parser here, so
// validation and execution can't drift apart. It adds a few rejections and
// DST-gap recovery on top of go-cron.
package cronspec

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	cron "github.com/netresearch/go-cron"
)

// parseOptions is 5-field cron, an optional leading seconds field, and
// descriptors like @hourly and @every 1h30m. DowOrDom keeps vixie's rule that a
// restricted day-of-month and day-of-week are ORed, and StepWildcard counts */2
// as unrestricted there. LenientSteps accepts a step beyond its range (*/60) as
// vixie does. StrictDays rejects days no month has (0 0 30 2 *). Extended adds
// L, L-3, LW and 15W for the day of month, FRI#3 and FRI#L for the weekday.
const parseOptions = cron.SecondOptional | cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor | cron.DowOrDom | cron.Extended |
	cron.LenientSteps | cron.StrictDays | cron.StepWildcard

func NewParser() cron.ScheduleParser {
	return specParser{inner: cron.MustNewParser(parseOptions)}
}

// specParser is go-cron's parser plus RunWisp's own rules.
type specParser struct {
	inner cron.Parser
}

func (p specParser) Parse(spec string) (cron.Schedule, error) {
	if body := fieldsAfterTZ(spec); len(body) == 1 && strings.EqualFold(body[0], "@reboot") {
		return nil, errors.New(`@reboot is not a schedule; set run_on_start = "boot" instead of cron`)
	}
	sched, err := p.inner.Parse(wrappedDowRanges(spec))
	if err != nil {
		return nil, err
	}
	if cron.IsTriggered(sched) {
		// These never fire: their Next is the zero time, which callers would read
		// as a tick in year 1.
		return nil, fmt.Errorf("%q never fires on its own; leave cron unset for a task that only runs on demand",
			strings.Join(fieldsAfterTZ(spec), " "))
	}
	if s, ok := sched.(*cron.SpecSchedule); ok {
		if neverFires(s) {
			body := fieldsAfterTZ(spec)
			return nil, fmt.Errorf("day of month %q never occurs in month %q", body[len(body)-3], body[len(body)-2])
		}
		return dstGapSchedule{inner: s}, nil
	}
	if err := fractionalEvery(spec); err != nil {
		return nil, err
	}
	return sched, nil
}

// fractionalEvery rejects "@every 1500ms". go-cron truncates it to whole
// seconds, which isn't what the config says.
func fractionalEvery(spec string) error {
	body := fieldsAfterTZ(spec)
	if len(body) != 2 || body[0] != "@every" {
		return nil
	}
	if d, err := time.ParseDuration(body[1]); err == nil && d%time.Second != 0 {
		return fmt.Errorf("@every %s: the interval must be a whole number of seconds", body[1])
	}
	return nil
}

// wrappedDowRanges rewrites wrap-around day-of-week ranges (FRI-MON, 7-3/2) into
// a day list. go-cron wraps over 0-7, so Sunday counts twice and a stepped wrap
// lands on the wrong days. A term that doesn't parse is left for go-cron to
// reject.
func wrappedDowRanges(spec string) string {
	body := fieldsAfterTZ(spec)
	if len(body) != 5 && len(body) != 6 {
		return spec
	}
	fields := strings.Fields(spec)
	terms := strings.Split(fields[len(fields)-1], ",")
	for i, term := range terms {
		terms[i] = wrappedDowTerm(term)
	}
	fields[len(fields)-1] = strings.Join(terms, ",")
	return strings.Join(fields, " ")
}

var dowNames = map[string]int{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}

func dowValue(s string) (int, bool) {
	if n, err := strconv.Atoi(s); err == nil {
		return n, n >= 0 && n <= 7
	}
	n, ok := dowNames[strings.ToLower(s)]
	return n, ok
}

// wrappedDowTerm expands "lo-hi[/step]" when lo is above hi, and returns any
// other term unchanged.
func wrappedDowTerm(term string) string {
	base, stepText, hasStep := strings.Cut(term, "/")
	loText, hiText, isRange := strings.Cut(base, "-")
	lo, okLo := dowValue(loText)
	hi, okHi := dowValue(hiText)
	if !isRange || !okLo || !okHi || lo <= hi {
		return term
	}
	step := 1
	if hasStep {
		var err error
		if step, err = strconv.Atoi(stepText); err != nil || step < 1 {
			return term
		}
	}
	lo %= 7
	if hi < lo {
		hi += 7
	}
	var days []string
	for d := lo; d <= hi; d += step {
		days = append(days, strconv.Itoa(d%7))
	}
	return strings.Join(days, ",")
}

// dstGapSchedule makes a tick inside a spring-forward gap fire once, at the
// first valid instant after it. go-cron only recovers one-hour gaps after
// midnight's hour: "0 0 * * *" in America/Santiago or a 30-minute shift
// (Australia/Lord_Howe) would be skipped without a record.
type dstGapSchedule struct {
	inner *cron.SpecSchedule
}

func (d dstGapSchedule) Next(from time.Time) time.Time {
	next, _ := d.next(from)
	return next
}

// next also reports whether the tick sat inside a gap, including the one-hour
// gaps go-cron recovers itself.
func (d dstGapSchedule) next(from time.Time) (time.Time, bool) {
	naive := d.inner.Next(from)
	if naive.IsZero() {
		return naive, false
	}

	// Mirrors SpecSchedule.Next: the spec's own zone, else the zone of from.
	loc := d.inner.Location
	if loc == time.Local {
		loc = from.Location()
	}

	// Walk every zone transition up to naive: a yearly tick spans a whole DST
	// cycle, so comparing the offsets at both ends would miss a gap. A
	// fall-back repeats a wall time and is deduped in the scheduler instead.
	for t := from.In(loc); ; {
		_, before := t.Zone()
		_, transition := t.ZoneBounds()
		if transition.IsZero() || transition.After(naive) {
			return naive, false
		}
		t = transition.In(loc)
		_, after := t.Zone()
		if after <= before {
			continue
		}

		// On a gapless clock pinned to the pre-gap offset, a match inside the
		// missing window is the instant time.Date gives for that local time.
		fixed := *d.inner
		fixed.Location = time.FixedZone("dstgap", before)
		recovered := fixed.Next(transition.Add(-time.Second).In(fixed.Location))
		if !recovered.IsZero() && recovered.Before(transition.Add(time.Duration(after-before)*time.Second)) && !recovered.After(naive) {
			return recovered.In(loc), true
		}
	}
}

// daysIn counts February's leap day.
var daysIn = [13]uint{0, 31, 29, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31}

// neverFires reports a spec like "0 0 L-29 2 *" that go-cron parses but never
// matches. StrictDays covers plain days but skips any spec with an L or W day.
// It only applies when day-of-month and day-of-week are ANDed.
//
// Replace once go-cron's StrictDays checks day-of-month constraints.
func neverFires(s *cron.SpecSchedule) bool {
	if len(s.DomConstraints) == 0 || s.Dom&starBit != 0 || s.Dow&starBit == 0 {
		return false
	}
	for month := uint(1); month <= 12; month++ {
		if s.Month&(1<<month) == 0 {
			continue
		}
		for day := uint(1); day <= daysIn[month]; day++ {
			if s.Dom&(1<<day) != 0 {
				return false
			}
		}
		for _, c := range s.DomConstraints {
			if constraintFits(c, daysIn[month]) {
				return false
			}
		}
	}
	return true
}

func constraintFits(c cron.DomConstraint, monthDays uint) bool {
	switch c.Type {
	case cron.DomLastOffset:
		return uint(c.N) < monthDays
	case cron.DomNearestWeekday:
		return uint(c.N) <= monthDays
	default:
		return true
	}
}

// starBit is go-cron's unexported "field was *" flag. Under DowOrDom the two day
// fields are ANDed when either carries it.
const starBit = 1 << 63

// fieldsAfterTZ drops a leading TZ= / CRON_TZ= prefix, as go-cron does.
func fieldsAfterTZ(spec string) []string {
	fields := strings.Fields(spec)
	if len(fields) > 0 && (strings.HasPrefix(fields[0], "TZ=") || strings.HasPrefix(fields[0], "CRON_TZ=")) {
		return fields[1:]
	}
	return fields
}

// NeverFires reports a well-formed five-field spec naming a day none of its
// months has, like "0 0 31 2 *". cron accepts it, so some crontabs use it to
// switch a job off.
func NeverFires(spec string) bool {
	if len(strings.Fields(spec)) != 5 || Validate(spec, "") == nil {
		return false
	}
	anyDay, anyMonth := strings.Fields(spec), strings.Fields(spec)
	anyDay[2], anyMonth[3] = "*", "*"
	return Validate(strings.Join(anyDay, " "), "") == nil && Validate(strings.Join(anyMonth, " "), "") == nil
}

// Validate parses spec exactly as the scheduler will at boot, with timezone as
// its CRON_TZ= prefix.
func Validate(spec, timezone string) error {
	full := spec
	if timezone != "" {
		full = "CRON_TZ=" + timezone + " " + spec
	}
	_, err := NewParser().Parse(full)
	return err
}

// Fields are the values each field matches, ascending. Sunday is 0, however the
// spec wrote it. Day specials follow the plain days as strings ("L-2", "15W",
// "5#L").
type Fields struct {
	Second     []int `json:"second"`
	Minute     []int `json:"minute"`
	Hour       []int `json:"hour"`
	DayOfMonth []any `json:"dayOfMonth"`
	Month      []int `json:"month"`
	DayOfWeek  []any `json:"dayOfWeek"`
}

// FieldError says why one field doesn't parse. Field is "expression" when the
// fault is the spec as a whole.
type FieldError struct {
	Field   string `json:"field"`
	Value   string `json:"value,omitempty"`
	Message string `json:"message"`
}

// fieldNames are for a 6-field spec; a 5-field one starts at minute.
var fieldNames = [6]string{"second", "minute", "hour", "dayOfMonth", "month", "dayOfWeek"}

// Explain returns the values each field matches, or one error per faulty field
// (else one for the whole spec). fields is nil for @every.
func Explain(spec string) (*Fields, []FieldError) {
	sched, err := NewParser().Parse(spec)
	if err != nil {
		return nil, fieldErrors(spec, err)
	}
	gap, ok := sched.(dstGapSchedule)
	if !ok {
		return nil, nil
	}
	s := gap.inner
	return &Fields{
		Second:     bitValues(s.Second, 0, 59),
		Minute:     bitValues(s.Minute, 0, 59),
		Hour:       bitValues(s.Hour, 0, 23),
		DayOfMonth: append(anyValues(bitValues(s.Dom, 1, 31)), domSpecials(s.DomConstraints)...),
		Month:      bitValues(s.Month, 1, 12),
		DayOfWeek:  append(anyValues(bitValues(s.Dow, 0, 6)), dowSpecials(s.DowConstraints)...),
	}, nil
}

// fieldErrors parses each field with the others set to "*" to find the faulty
// ones. whole is the error for the spec as a whole.
func fieldErrors(spec string, whole error) []FieldError {
	fields := strings.Fields(spec)
	body := fieldsAfterTZ(spec)
	prefix := strings.Join(fields[:len(fields)-len(body)], " ")
	if len(body) != 5 && len(body) != 6 {
		return []FieldError{{Field: "expression", Value: spec, Message: whole.Error()}}
	}
	if _, err := NewParser().Parse(strings.TrimSpace(prefix + " * * * * *")); err != nil {
		return []FieldError{{Field: "expression", Value: spec, Message: err.Error()}}
	}
	names := fieldNames[6-len(body):]
	var errs []FieldError
	for i, value := range body {
		alone := slices.Repeat([]string{"*"}, len(body))
		alone[i] = value
		if _, err := NewParser().Parse(strings.TrimSpace(prefix + " " + strings.Join(alone, " "))); err != nil {
			errs = append(errs, FieldError{Field: names[i], Value: value, Message: message(err)})
		}
	}
	if len(errs) == 0 {
		// Each field parses, but no month has that day.
		errs = append(errs, FieldError{Field: "dayOfMonth", Value: body[len(body)-3], Message: message(whole)})
	}
	return errs
}

// message drops the spec go-cron quotes: for a single field it is a made-up one.
func message(err error) string {
	if pe, ok := errors.AsType[*cron.ParseError](err); ok {
		return pe.Message()
	}
	return err.Error()
}

func bitValues(bits uint64, lo, hi int) []int {
	var out []int
	for v := lo; v <= hi; v++ {
		if bits&(1<<v) != 0 {
			out = append(out, v)
		}
	}
	return out
}

func anyValues(values []int) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}

func domSpecials(constraints []cron.DomConstraint) []any {
	var out []any
	for _, c := range constraints {
		switch c.Type {
		case cron.DomLast:
			out = append(out, "L")
		case cron.DomLastOffset:
			out = append(out, fmt.Sprintf("L-%d", c.N))
		case cron.DomLastWeekday:
			out = append(out, "LW")
		case cron.DomNearestWeekday:
			out = append(out, fmt.Sprintf("%dW", c.N))
		}
	}
	return out
}

func dowSpecials(constraints []cron.DowConstraint) []any {
	var out []any
	for _, c := range constraints {
		n := strconv.Itoa(c.N)
		if c.N == -1 {
			n = "L"
		}
		out = append(out, fmt.Sprintf("%d#%s", c.Weekday, n))
	}
	return out
}
