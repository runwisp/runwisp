// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package importer

import (
	"cmp"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// deriveCronName names a task after the basename of the first real program in a
// command, without a script extension. A launcher (`run-parts DIR`, `service
// NAME`) is named after its target instead, kept whole with dots and colons as
// hyphens: `cron.hourly` is a directory without an extension.
func deriveCronName(command string) string {
	return cronName(command, cronLauncher, true)
}

// cronName110 is the name RunWisp 1.9 and 1.10 derived. Frozen: a task imported
// under it is still the same job, see namer.resolve.
func cronName110(command string) string {
	return cronName(command, cronLauncher, false)
}

// legacyCronName is the name RunWisp 1.8 and earlier derived, before PHP console
// commands were named after their subcommand. Frozen, like cronName110.
func legacyCronName(command string) string {
	return cronName(command, func(prog string) (func([]string) string, bool) {
		pick, ok := cronLaunchers[prog]
		return pick, ok
	}, false)
}

func cronName(command string, launcher launcherFunc, lookPast bool) string {
	base, launched := firstCommandProgram(strings.Fields(command), launcher, lookPast)
	if base == "" {
		base = "job"
	}
	if launched {
		base = strings.NewReplacer(".", "-", ":", "-").Replace(base)
	} else if ext := filepath.Ext(base); ext != "" && len(ext) <= 5 {
		base = strings.TrimSuffix(base, ext)
	}
	return finalizeTaskName(base, "job")
}

// maxCommentNameWords is the longest comment that still reads as a name. Anything
// longer stays the job's description.
const maxCommentNameWords = 4

var nonSlugRun = regexp.MustCompile(`[^a-z0-9]+`)

// commentName turns a short comment above a job (`# nightly backup`) into a name
// (`nightly-backup`), or "" when it doesn't make one.
func commentName(comment string) string {
	if len(strings.Fields(comment)) > maxCommentNameWords {
		return ""
	}
	return strings.Trim(nonSlugRun.ReplaceAllString(strings.ToLower(comment), "-"), "-")
}

// qualifiedName appends a source's suffix, so `report` from ops's crontab becomes
// `report-ops`. A name that already contains the suffix as a whole word is left
// alone.
func qualifiedName(base, suffix string) string {
	words := func(s string) string { return "-" + strings.ReplaceAll(s, "_", "-") + "-" }
	if suffix == "" || strings.Contains(words(base), words(suffix)) {
		return base
	}
	return finalizeTaskName(base+"-"+suffix, base)
}

// finalizeTaskName sanitizes base to RunWisp's name rules and length, using
// fallback when nothing usable remains.
func finalizeTaskName(base, fallback string) string {
	base = model.SanitizeTaskName(base)
	base = strings.Trim(base, "_-")
	if base == "" {
		base = fallback
	}
	if len(base) > model.TaskNameMaxLength {
		base = base[:model.TaskNameMaxLength]
	}
	return base
}

// firstCommandProgram walks a command the way a shell reads it and returns the
// basename of the first real program in command position, or "". Env assignments,
// flags, redirections, wrappers and builtins with their arguments are skipped, so
// `cd / && run-parts …` isn't named after `/`, nor `if [ -x … ]; then …` after
// `if`. launched means the name came from a launcher's argument.
//
// lookPast also skips `sleep` and a piped `echo`/`printf`, and names a job that is
// only a wrapper or a sleep after that word. Off only for the frozen older names.
func firstCommandProgram(tokens []string, launcher launcherFunc, lookPast bool) (name string, launched bool) {
	atCmd := true       // is the next token the start of a simple command?
	skipTarget := false // is the next token a redirection target to ignore?
	fallback := ""      // the last wrapper or sleep stepped over, for a job that is only that
	for i, t := range tokens {
		word, ends := strings.CutSuffix(t, ";")
		prog := filepath.Base(word)
		switch {
		case skipTarget:
			skipTarget = false
		case isControlOperator(t) || shellKeywords[word]:
			atCmd = true
		case isRedirect(word):
			// `> file` leaves its target as the next token; `>file` and `2>&1` carry it
			// inline.
			skipTarget = strings.HasSuffix(word, ">") || strings.HasSuffix(word, "<")
		case !atCmd:
			// an argument to the command already found on this line
		case isEnvAssignment(word) || isAllDigits(word) || strings.HasPrefix(word, "-"):
			// The program is still ahead, at the same command position.
		case cronWrappers[prog]:
			// sudo, nice, flock: the wrapped program follows.
			fallback = prog
		case cronBuiltins[prog]:
			// cd, test, command: a guard whose arguments run to the next operator.
			atCmd = false
		case lookPast && prog == "sleep":
			// `sleep 30 && …` waits; what follows is the job.
			fallback = prog
			atCmd = false
		case lookPast && (prog == "echo" || prog == "printf") && !ends && pipesOn(tokens[i+1:]):
			// `echo "x" | logger …` only feeds the program after the pipe.
			atCmd = false
		default:
			return launchedProgram(prog, ends, tokens[i+1:], launcher)
		}
		if ends {
			atCmd = true
			skipTarget = false
		}
	}
	if lookPast {
		return fallback, false
	}
	return "", false
}

// launchedProgram names the job after prog, or after what prog launches.
func launchedProgram(prog string, ends bool, rest []string, launcher launcherFunc) (string, bool) {
	if pick, ok := launcher(prog); ok && !ends {
		if target := pick(commandArgs(rest)); target != "" {
			return filepath.Base(target), true
		}
	}
	return prog, false
}

func pipesOn(tokens []string) bool {
	for _, t := range tokens {
		if isControlOperator(t) {
			return t == "|" || t == "|&"
		}
		if strings.HasSuffix(t, ";") {
			return false
		}
	}
	return false
}

// shellKeywords open a fresh command position: the word after `if`, `then` or `!`
// is the program.
var shellKeywords = map[string]bool{
	"if": true, "then": true, "else": true, "elif": true, "fi": true,
	"while": true, "until": true, "do": true, "done": true, "!": true,
}

// cronLaunchers only run something else named by an argument, so the job is named
// after that: `run-parts /etc/cron.daily` is the cron.daily job. Each picks its
// target out of the non-flag arguments.
var cronLaunchers = map[string]func(args []string) string{
	"run-parts":   lastArg, // run-parts [options] DIRECTORY
	"invoke-rc.d": firstArg,
	"service":     firstArg,
}

var phpProgram = regexp.MustCompile(`^php[0-9.]*$`)

// phpFrameworkScripts are the console entry points of Laravel, Symfony and
// CodeIgniter.
var phpFrameworkScripts = map[string]bool{"artisan": true, "console": true, "spark": true}

type launcherFunc func(prog string) (pick func(args []string) string, ok bool)

func cronLauncher(prog string) (func(args []string) string, bool) {
	if phpProgram.MatchString(prog) {
		return phpSubcommand, true
	}
	pick, ok := cronLaunchers[prog]
	return pick, ok
}

// phpSubcommand names `php artisan payments:reconcile` after its subcommand. Any
// other php script stays named `php`.
func phpSubcommand(args []string) string {
	for i, a := range args {
		if phpFrameworkScripts[filepath.Base(a)] {
			return firstArg(args[i+1:])
		}
	}
	return ""
}

var cdPlainDir = regexp.MustCompile(`^cd\s+(~|(?:/|~/)[A-Za-z0-9_./~+@%-]*)\s+&&\s+(\S.*)$`)

// splitLeadingCd turns `cd DIR && rest` into DIR and rest when DIR is a plain
// absolute or ~-relative path. Anything else comes back unchanged with an empty
// dir, `~user/...` included: working_dir only expands `~` and `~/`.
func splitLeadingCd(command string) (dir, rest string) {
	m := cdPlainDir.FindStringSubmatch(strings.TrimSpace(command))
	if m == nil {
		return "", command
	}
	return m[1], m[2]
}

func firstArg(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

func lastArg(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[len(args)-1]
}

// commandArgs returns the non-flag arguments of one simple command. A flag's value
// given as its own token (`run-parts -u 022 DIR`) is kept; lastArg still lands on
// the directory.
func commandArgs(tokens []string) []string {
	var args []string
	skipTarget := false
	for _, t := range tokens {
		word, ends := strings.CutSuffix(t, ";")
		switch {
		case skipTarget:
			skipTarget = false
		case isControlOperator(t):
			return args
		case isRedirect(word):
			skipTarget = strings.HasSuffix(word, ">") || strings.HasSuffix(word, "<")
		case word != "" && !strings.HasPrefix(word, "-"):
			args = append(args, word)
		}
		if ends {
			return args
		}
	}
	return args
}

// isControlOperator reports whether a token ends one simple command and starts
// another.
func isControlOperator(t string) bool {
	switch t {
	case "&&", "||", "|", "|&", ";", "&", "(", ")", "{", "}":
		return true
	}
	return false
}

// isRedirect reports whether a token is or begins with an I/O redirection.
func isRedirect(t string) bool {
	i := 0
	for i < len(t) && t[i] >= '0' && t[i] <= '9' {
		i++
	}
	if i < len(t) && t[i] == '&' {
		i++
	}
	return i < len(t) && (t[i] == '>' || t[i] == '<')
}

// OutputRedirect returns the first file a command sends its stdout to
// (`>> /var/log/x.log`, `&>out`), else the first for stderr (`2>/tmp/err`), or "".
// A duplication like `2>&1` names no file, and input (`<`) is not output.
func OutputRedirect(command string) string {
	stderrFile := ""
	for i := 0; i < len(command); {
		switch c := command[i]; {
		case strings.HasPrefix(command[i:], "<<<"):
			i += 3
		case strings.HasPrefix(command[i:], "<<"):
			return stderrFile // what follows is the here-document's text
		case c == '#' && (i == 0 || strings.IndexByte(" \t\n;", command[i-1]) >= 0):
			n := strings.IndexByte(command[i:], '\n')
			if n < 0 {
				return stderrFile
			}
			i += n
		case c == '>':
			start, end := redirectTarget(command, i)
			if end > start {
				file := unquoteWord(command[start:end])
				if !isStderrRedirect(command, i) {
					return file
				}
				stderrFile = cmp.Or(stderrFile, file)
			}
			i = end
		default:
			i = skipShellUnit(command, i)
		}
	}
	return stderrFile
}

// isStderrRedirect reports whether the `>` at i is that of `2>`. The 2 of
// `job2>x` belongs to the word.
func isStderrRedirect(s string, i int) bool {
	return i > 0 && s[i-1] == '2' && (i == 1 || strings.IndexByte(" \t\n;&|()", s[i-2]) >= 0)
}

// redirectTarget returns the bounds of the file name after the `>` at i.
func redirectTarget(s string, i int) (start, end int) {
	i++
	if i < len(s) && (s[i] == '>' || s[i] == '|') {
		i++
	}
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return i, wordEnd(s, i)
}

// wordEnd returns where the shell word at i ends. It is i for an operator, such
// as the `&1` of `2>&1`.
func wordEnd(s string, i int) int {
	for i < len(s) {
		inExpansion := s[i] == '(' && i > 0 && s[i-1] == '$'
		if !inExpansion && strings.IndexByte(" \t\n;&|<>()", s[i]) >= 0 {
			break
		}
		i = skipShellUnit(s, i)
	}
	return i
}

// skipShellUnit returns the index after the character at i, or after the whole
// quoted string or `$(…)` that starts there. An unclosed one ends with s. The
// parentheses of a subshell are plain characters: its redirects count.
func skipShellUnit(s string, i int) int {
	var closing byte
	switch c := s[i]; {
	case c == '\\':
		return min(i+2, len(s))
	case c == '\'':
		if n := strings.IndexByte(s[i+1:], c); n >= 0 {
			return i + n + 2
		}
		return len(s)
	case c == '"', c == '`':
		closing = c
	case c == '(' && i > 0 && strings.IndexByte("$<>(", s[i-1]) >= 0:
		closing = ')'
	default:
		return i + 1
	}
	for j := i + 1; j < len(s); {
		switch {
		case s[j] == closing:
			return j + 1
		case closing == '"' && (s[j] == '\'' || s[j] == '(' && s[j-1] != '$'), closing == '`' && s[j] != '\\':
			j++
		default:
			j = skipShellUnit(s, j)
		}
	}
	return len(s)
}

// unquoteWord drops the quotes of a word that is one quoted string.
func unquoteWord(w string) string {
	if (w[0] == '"' || w[0] == '\'') && len(w) > 1 && w[len(w)-1] == w[0] && skipShellUnit(w, 0) == len(w) {
		return w[1 : len(w)-1]
	}
	return w
}

// devNullTail matches a trailing redirect of both stdout and stderr to /dev/null,
// in all its spellings. Stdout alone doesn't count: cron still mailed stderr, so
// the crontab asked to hear about errors.
var devNullTail = regexp.MustCompile(`\s+(1?>>? ?/dev/null\s+(?:2>&1|2>>? ?/dev/null)|&>>? ?/dev/null|2>>? ?/dev/null\s+1?>>? ?/dev/null)\s*$`)

// dropDevNullRedirect strips devNullTail from the end of a command and returns the
// command and the dropped redirect. A redirect inside quotes or before a `&` is
// left alone, and the command is never emptied.
func dropDevNullRedirect(command string) (rest, dropped string) {
	loc := devNullTail.FindStringSubmatchIndex(command)
	if loc == nil || strings.TrimSpace(command[:loc[0]]) == "" {
		return command, ""
	}
	return strings.TrimRightFunc(command[:loc[0]], unicode.IsSpace), command[loc[2]:loc[3]]
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// isEnvAssignment reports whether a token is a leading NAME=value pair.
func isEnvAssignment(token string) bool {
	eq := strings.IndexByte(token, '=')
	if eq <= 0 {
		return false
	}
	slash := strings.IndexByte(token, '/')
	return slash < 0 || slash > eq
}
