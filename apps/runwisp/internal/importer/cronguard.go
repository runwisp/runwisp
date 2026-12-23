// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package importer

import (
	"io/fs"
	"slices"
	"strings"
)

// noopGuard reports whether a command is a distro guard that skips its job on this
// host, and why. Debian and Ubuntu ship lines such as:
//
//	test -x /usr/sbin/anacron || ( cd / && run-parts --report /etc/cron.daily )
//	test -e /run/systemd/system || SERVICE_MODE=1 /sbin/e2scrub_all -A -r
//	if [ -x /etc/init.d/anacron ] && ! [ -d /run/systemd/system ]; then …; fi
//	test -x /usr/bin/certbot -a \! -d /run/systemd/system && perl … && certbot …
//	[ -x /usr/lib/php/sessionclean ] && if [ ! -d /run/systemd/system ]; then …; fi
//
// On a systemd box with anacron these do nothing, and importing them would bury
// the real jobs. A nil stat means the crontab isn't this machine's, so no guard
// is evaluated.
//
// ponytail: recognizes only the stock shapes above, and only tests of what
// stays the same between two runs (see fileTest.lasting). Anything else is
// imported as written. Add shapes when a distro ships one.
func noopGuard(command string, stat func(string) (fs.FileInfo, error)) (reason string, noop bool) {
	if stat == nil {
		return "", false
	}
	tokens := strings.Fields(command)
	if isPlainIf(tokens) {
		return ifGuard(tokens[1:], stat)
	}
	g, next, ok := parseGuardTest(tokens)
	if !ok || g.ended || next >= len(tokens) {
		return "", false
	}
	switch why, holds := g.eval(stat); tokens[next] {
	case "||":
		// A negated test before `||` is no stock distro guard; it is imported as
		// written and the guard decides at run time.
		if holds && !g.anyNegated() {
			return why, true
		}
	case "&&":
		return andGuard(why, holds, tokens[next+1:], stat)
	}
	return "", false
}

// andGuard handles what follows the first `T &&`: a false test skips the rest
// of the line, provided the rest is one && chain. After `||`, `;`, `|` or `&`
// something could still run.
func andGuard(why string, holds bool, rest []string, stat func(string) (fs.FileInfo, error)) (string, bool) {
	if isPlainIf(rest) {
		if !holds {
			return why, true
		}
		return ifGuard(rest[1:], stat)
	}
	chain := strings.NewReplacer("&&", "", ">&", "", "&>", "").Replace(strings.Join(rest, " "))
	if holds || strings.ContainsAny(chain, "|;&") {
		return "", false
	}
	return why, true
}

// isPlainIf reports whether tokens are one `if …; then …; fi` with nothing after
// it, and no || or else branch that a false condition would run.
func isPlainIf(tokens []string) bool {
	if len(tokens) < 2 || tokens[0] != "if" || tokens[len(tokens)-1] != "fi" {
		return false
	}
	return !slices.ContainsFunc(tokens[1:len(tokens)-1], func(t string) bool {
		switch strings.TrimSuffix(t, ";") {
		case "if", "fi", "else", "elif", "||":
			return true
		}
		return false
	})
}

// ifGuard handles `if T1 && T2 …; then …; fi`: the body never runs when any test
// is false.
func ifGuard(tokens []string, stat func(string) (fs.FileInfo, error)) (string, bool) {
	for {
		g, next, ok := parseGuardTest(tokens)
		if !ok {
			return "", false
		}
		if why, holds := g.eval(stat); !holds {
			return why, true
		}
		if g.ended {
			return "", false // the whole condition holds, so the body runs
		}
		if next >= len(tokens) || tokens[next] != "&&" {
			return "", false
		}
		tokens = tokens[next+1:]
	}
}

// guardTest is one `[ … ]` / `test …` command: file tests joined by -a.
type guardTest struct {
	tests []fileTest
	// ended is set when the command's last token carried a `;`, which closes an
	// if-condition.
	ended bool
}

// fileTest is one `-op path`, optionally `!`-negated.
type fileTest struct {
	op, path string
	negated  bool
}

// parseGuardTest reads one test command from the front of tokens and returns
// the index of the token after it.
func parseGuardTest(tokens []string) (g guardTest, next int, ok bool) {
	i, outer := 0, len(tokens) > 0 && tokens[0] == "!"
	if outer {
		i++
	}
	if i >= len(tokens) || !slices.Contains([]string{"test", "["}, tokens[i]) {
		return g, 0, false
	}
	bracket := tokens[i] == "["
	for more := true; more; more = !g.ended && i < len(tokens) && tokens[i] == "-a" {
		i++ // past `test`, `[` or `-a`
		t, n, ok := parseFileTest(tokens[i:])
		if !ok {
			return g, 0, false
		}
		i += n
		if !bracket {
			t.path, g.ended = strings.CutSuffix(t.path, ";")
		}
		g.tests = append(g.tests, t)
	}
	if bracket {
		if g.ended, ok = closesBracket(tokens[i:]); !ok {
			return g, 0, false
		}
		i++
	}
	if outer && len(g.tests) > 1 {
		return g, 0, false
	}
	g.tests[0].negated = g.tests[0].negated != outer
	return g, i, true
}

// closesBracket reports whether tokens start with the `]` of a `[` test, and
// whether a `;` ends the command there.
func closesBracket(tokens []string) (ended, ok bool) {
	if len(tokens) == 0 {
		return false, false
	}
	closing, ended := strings.CutSuffix(tokens[0], ";")
	return ended, closing == "]"
}

// parseFileTest reads one `-op path` from the front of tokens and returns how
// many of them it took.
func parseFileTest(tokens []string) (t fileTest, n int, ok bool) {
	if len(tokens) > 0 && (tokens[0] == "!" || tokens[0] == `\!`) {
		t.negated = true
		n = 1
	}
	if len(tokens) < n+2 {
		return t, 0, false
	}
	t.op, t.path = tokens[n], tokens[n+1]
	return t, n + 2, t.lasting()
}

// lasting reports whether the test asks how this machine is set up: booted with
// systemd, or a package's program installed. Any other file, such as a flag, a
// mount or the operator's own script, may be there at the next run, so its job
// has to be imported.
func (t fileTest) lasting() bool {
	if strings.TrimSuffix(t.path, ";") == "/run/systemd/system" {
		return t.op == "-e" || t.op == "-d"
	}
	return t.op == "-x" && !strings.HasPrefix(t.path, "/usr/local/") &&
		slices.ContainsFunc([]string{"/usr/", "/bin/", "/sbin/", "/etc/init.d/"}, func(dir string) bool {
			return strings.HasPrefix(t.path, dir)
		})
}

func (g guardTest) anyNegated() bool {
	return slices.ContainsFunc(g.tests, func(t fileTest) bool { return t.negated })
}

// eval reports whether the whole test is true on this host, and the fact that
// decided it.
func (g guardTest) eval(stat func(string) (fs.FileInfo, error)) (why string, holds bool) {
	for _, t := range g.tests {
		is := t.eval(stat)
		if is == t.negated {
			return t.describe(is), false
		}
		why = t.describe(is)
	}
	return why, true
}

// eval returns the test's result on this host, ignoring negation.
func (t fileTest) eval(stat func(string) (fs.FileInfo, error)) bool {
	info, err := stat(t.path)
	if err != nil {
		return false
	}
	switch t.op {
	case "-d":
		return info.IsDir()
	case "-x":
		return info.Mode()&0o111 != 0
	}
	return true
}

func (t fileTest) describe(holds bool) string {
	what := map[string][2]string{
		"-e": {"exists", "does not exist"},
		"-d": {"is a directory", "is not a directory"},
		"-x": {"is executable", "is not executable"},
	}[t.op]
	if holds {
		return t.path + " " + what[0]
	}
	return t.path + " " + what[1]
}
