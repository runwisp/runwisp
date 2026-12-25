// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package model

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// ErrUnknownEndReason marks a `failures` token naming an end reason this build
// doesn't know. A newer station's spec is then unsupported, not invalid.
var ErrUnknownEndReason = errors.New("unknown end reason")

// FailedExecutionReasons are the ends after which running the command again makes
// sense. It is the ceiling for automatic retry and restart: the task's `failures`
// must also count the run as failed. `stopped` must stay out, or listing it in
// `failures` would re-run a run the operator just stopped.
var FailedExecutionReasons = []EndReason{
	ReasonFailed, ReasonTimeout, ReasonCrashed, ReasonLogOverflow, ReasonStartFailed, ReasonUnhealthy, ReasonContainerDown,
	ReasonAgentFailed, ReasonOutOfMemory,
}

// DefaultFailureTokens is the `failures` list used when neither the task nor
// [defaults] sets one.
var DefaultFailureTokens = func() []string {
	out := make([]string, 0, len(FailedExecutionReasons)+2)
	for _, r := range FailedExecutionReasons {
		out = append(out, string(r))
	}
	return append(out, string(ReasonMissed), string(ReasonNeedsInput))
}()

// defaultFailureReasons is DefaultFailureTokens parsed once. It also serves a
// Task built outside the config loader, whose FailureReasons is nil.
var defaultFailureReasons = func() map[EndReason]struct{} {
	spec, err := ParseFailures(DefaultFailureTokens)
	if err != nil {
		panic(fmt.Sprintf("model: DefaultFailureTokens is invalid: %v", err))
	}
	return spec.Resolve(FailureMatcher{}).Reasons
}()

// outputTokenPrefix starts an output pattern: "output:<RE2 regex>" matches any
// captured line.
const outputTokenPrefix = "output:"

// FailureMatcher is a resolved `failures` list. See Task.IsFailureReason.
type FailureMatcher struct {
	// Reasons is nil on a Task built outside the config loader, which then gets
	// the built-in set.
	Reasons map[EndReason]struct{}
	// ExitRanges are inclusive and only judge `failed` runs.
	ExitRanges [][2]int
	// OutputPatterns are validated RE2 sources, not compiled ones, so that
	// reflect.DeepEqual can diff tasks on reload.
	OutputPatterns []string
}

// OutputRegexps compiles OutputPatterns, all of which ParseFailures accepted.
func (m FailureMatcher) OutputRegexps() []*regexp.Regexp {
	res := make([]*regexp.Regexp, len(m.OutputPatterns))
	for i, p := range m.OutputPatterns {
		res[i] = regexp.MustCompile(p)
	}
	return res
}

// DefaultFailures returns a fresh copy of the built-in classification.
func DefaultFailures() FailureMatcher {
	reasons := make(map[EndReason]struct{}, len(defaultFailureReasons))
	maps.Copy(reasons, defaultFailureReasons)
	return FailureMatcher{Reasons: reasons}
}

// FailureSpec is a parsed `failures` list: a whole set, or a delta of + and -
// tokens. Resolve is a separate step because a delta needs its base ([defaults],
// or the built-in set) first.
type FailureSpec struct {
	Delta bool
	// The whole set, or just the "+" tokens of a delta.
	AddReasons  map[EndReason]struct{}
	AddRanges   [][2]int
	AddPatterns []string
	// The "-" tokens of a delta.
	DropReasons  map[EndReason]struct{}
	DropRanges   [][2]int
	DropPatterns []string
}

// ParseFailures parses `failures` tokens: an exit code ("42"), an inclusive range
// ("1-23"), an end reason ("failed") or a pattern ("output:(?i)error"), each with
// an optional + or -. A list is all bare tokens or all deltas. Codes are 1-255,
// since exit 0 can only fail through a pattern, and `succeeded` is rejected.
func ParseFailures(tokens []string) (*FailureSpec, error) {
	spec := &FailureSpec{
		AddReasons:  map[EndReason]struct{}{},
		DropReasons: map[EndReason]struct{}{},
	}
	sawDelta, sawBare := false, false
	for _, raw := range tokens {
		tok := strings.TrimSpace(raw)
		if tok == "" {
			continue
		}
		var drop, delta bool
		tok, drop, delta = stripFailurePrefix(tok)
		sawDelta = sawDelta || delta
		sawBare = sawBare || !delta
		if err := spec.addToken(tok, raw, drop); err != nil {
			return nil, err
		}
	}
	if sawDelta && sawBare {
		return nil, errors.New("failures: cannot mix bare tokens with +/- deltas — either replace the whole list or adjust it with + and -")
	}
	spec.Delta = sawDelta
	return spec, nil
}

// Strings renders the spec so that ParseFailures reads it back equal. An empty
// spec is an empty, non-nil slice: `failures = []` differs from an unset key.
func (s *FailureSpec) Strings() []string {
	out := []string{}
	emit := func(drop bool, tok string) {
		switch {
		case !s.Delta:
		case drop:
			tok = "-" + tok
		default:
			tok = "+" + tok
		}
		out = append(out, tok)
	}
	for _, r := range slices.Sorted(maps.Keys(s.AddReasons)) {
		emit(false, string(r))
	}
	for _, r := range slices.Sorted(maps.Keys(s.DropReasons)) {
		emit(true, string(r))
	}
	for _, rg := range s.AddRanges {
		emit(false, rangeToken(rg))
	}
	for _, rg := range s.DropRanges {
		emit(true, rangeToken(rg))
	}
	for _, p := range s.AddPatterns {
		emit(false, outputTokenPrefix+p)
	}
	for _, p := range s.DropPatterns {
		emit(true, outputTokenPrefix+p)
	}
	return out
}

func rangeToken(rg [2]int) string {
	if rg[0] == rg[1] {
		return strconv.Itoa(rg[0])
	}
	return fmt.Sprintf("%d-%d", rg[0], rg[1])
}

// stripFailurePrefix peels a leading + or - off a token.
func stripFailurePrefix(tok string) (rest string, drop, delta bool) {
	switch tok[0] {
	case '+':
		return strings.TrimSpace(tok[1:]), false, true
	case '-':
		return strings.TrimSpace(tok[1:]), true, true
	default:
		return tok, false, false
	}
}

// addToken records one token, already without its prefix, in the add or drop
// set. raw is the original, for error messages.
func (s *FailureSpec) addToken(tok, raw string, drop bool) error {
	if tok == "" {
		return fmt.Errorf("failures: %q is not a valid token", raw)
	}
	if pattern, ok := strings.CutPrefix(tok, outputTokenPrefix); ok {
		return s.addPattern(pattern, raw, drop)
	}
	lo, hi, isExit, err := parseExitToken(tok)
	if err != nil {
		return err
	}
	if isExit {
		if drop {
			s.DropRanges = append(s.DropRanges, [2]int{lo, hi})
		} else {
			s.AddRanges = append(s.AddRanges, [2]int{lo, hi})
		}
		return nil
	}
	reason := EndReason(tok)
	if reason == ReasonSuccess {
		return fmt.Errorf("failures: %q cannot be treated as a failure", tok)
	}
	if !slices.Contains(AllEndReasons, reason) {
		return fmt.Errorf("%w: failures: %q is not a known end reason or exit-code token", ErrUnknownEndReason, tok)
	}
	if drop {
		s.DropReasons[reason] = struct{}{}
	} else {
		s.AddReasons[reason] = struct{}{}
	}
	return nil
}

// addPattern rejects an empty pattern: it would match every line.
func (s *FailureSpec) addPattern(pattern, raw string, drop bool) error {
	if pattern == "" {
		return fmt.Errorf("failures: %q needs a pattern after %q", raw, outputTokenPrefix)
	}
	if _, err := regexp.Compile(pattern); err != nil {
		return fmt.Errorf("failures: %q is not a valid output pattern: %w", raw, err)
	}
	if drop {
		s.DropPatterns = append(s.DropPatterns, pattern)
	} else {
		s.AddPatterns = append(s.AddPatterns, pattern)
	}
	return nil
}

// Resolve returns the matcher: a copy of an absolute set, or base plus the added
// and minus the dropped tokens. A drop also cancels the same delta's own adds. It
// removes only an equal range or pattern, it never splits one.
func (s *FailureSpec) Resolve(base FailureMatcher) FailureMatcher {
	if !s.Delta {
		reasons := make(map[EndReason]struct{}, len(s.AddReasons))
		maps.Copy(reasons, s.AddReasons)
		return FailureMatcher{
			Reasons:        reasons,
			ExitRanges:     slices.Clone(s.AddRanges),
			OutputPatterns: slices.Clone(s.AddPatterns),
		}
	}
	reasons := make(map[EndReason]struct{}, len(base.Reasons)+len(s.AddReasons))
	maps.Copy(reasons, base.Reasons)
	maps.Copy(reasons, s.AddReasons)
	for r := range s.DropReasons {
		delete(reasons, r)
	}
	return FailureMatcher{
		Reasons:        reasons,
		ExitRanges:     applyDelta(base.ExitRanges, s.AddRanges, s.DropRanges),
		OutputPatterns: applyDelta(base.OutputPatterns, s.AddPatterns, s.DropPatterns),
	}
}

// applyDelta returns nil when nothing survives, so an unset list stays nil.
func applyDelta[T comparable](base, add, drop []T) []T {
	var out []T
	for _, v := range slices.Concat(base, add) {
		if !slices.Contains(drop, v) {
			out = append(out, v)
		}
	}
	return out
}

// parseExitToken parses an exit code or range. A token that doesn't start with a
// digit is no exit token and no error; it may be a reason.
func parseExitToken(tok string) (lo, hi int, isExit bool, err error) {
	if tok[0] < '0' || tok[0] > '9' {
		return 0, 0, false, nil
	}
	if before, after, found := strings.Cut(tok, "-"); found {
		lo, err = strconv.Atoi(before)
		if err == nil {
			hi, err = strconv.Atoi(after)
		}
		if err != nil {
			return 0, 0, false, fmt.Errorf("failures: %q is not a valid exit-code range", tok)
		}
	} else {
		lo, err = strconv.Atoi(tok)
		if err != nil {
			return 0, 0, false, fmt.Errorf("failures: %q is not a valid exit code", tok)
		}
		hi = lo
	}
	if lo < 1 || hi > 255 || lo > hi {
		return 0, 0, false, fmt.Errorf("failures: exit token %q must be within 1-255, low-to-high (exit 0 is not an exit-code failure)", tok)
	}
	return lo, hi, true, nil
}
