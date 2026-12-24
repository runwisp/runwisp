// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package shellargs adds a run's arguments to the last command of its script. It
// parses the script to find that command, because the end of the text is often
// somewhere else: behind a comment, a `;` or a here-document.
package shellargs

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// Append quotes the tokens for shellPath, so an API-supplied value is never
// interpreted, and adds them to the script's last command. It refuses a shell
// whose quoting RunWisp doesn't know and a script that ends in something that
// takes no arguments.
func Append(shellPath, script string, tokens []string) (string, error) {
	if len(tokens) == 0 {
		return script, nil
	}
	var args strings.Builder
	for _, t := range tokens {
		q, ok := model.QuoteShellArg(shellPath, t)
		if !ok {
			return "", fmt.Errorf("shell %q does not take arg or option parameters: RunWisp cannot quote values for it safely", shellPath)
		}
		args.WriteString(" " + q)
	}
	last, parsed := findLast(shellPath, script)
	switch {
	case !parsed:
		if !endsInCommand(shellPath, script) {
			return "", errors.New(unclearEnd + "; end it with a plain command, or make the parameters env parameters")
		}
		// Trailing whitespace must go first: after a final newline the tokens would be
		// a command of their own, so the value `id` would run `id`.
		return strings.TrimRight(script, " \t\r\n") + args.String(), nil
	case last.call == nil:
		return "", fmt.Errorf("run ends with %s, which takes no arguments; end it with the command that gets the parameters, or make them env parameters", last.what)
	}
	at := last.call.Args[len(last.call.Args)-1].End().Offset()
	return script[:at] + args.String() + script[at:], nil
}

// Problem says why a script's last command makes no use of arguments, or "".
func Problem(shellPath, script string) string {
	last, parsed := findLast(shellPath, script)
	switch {
	case !parsed && !endsInCommand(shellPath, script):
		return unclearEnd + ", so a run that sets one fails"
	case !parsed:
		return ""
	case last.call == nil:
		return "run ends with " + last.what + ", which takes no arguments, so a run that sets one fails"
	}
	if name := last.call.Args[0].Lit(); last.follows && slices.Contains(ignoresArgs, name) {
		return fmt.Sprintf("they go to %q, the last command in run, and not to the ones before it", name)
	}
	return ""
}

const unclearEnd = "RunWisp can't tell where the last command in run ends"

// endsInCommand says whether tokens at the end of a script the parser can't read
// are arguments for sure. After a separator a value would be a command, and one
// with a newline would leave a comment. Only fish has no here-documents, which a
// value could leave the same way.
func endsInCommand(shellPath, script string) bool {
	script = strings.TrimRight(script, " \t\r\n")
	lastLine := script[strings.LastIndexByte(script, '\n')+1:]
	return filepath.Base(shellPath) == "fish" && lastLine != "" &&
		!strings.Contains(lastLine, "#") && !strings.ContainsAny(lastLine[len(lastLine)-1:], ";&|\\")
}

// ignoresArgs are commands that often finish a script and have no use for the
// arguments meant for the one before them.
var ignoresArgs = []string{":", "cat", "echo", "exit", "logger", "sleep", "tee", "true", "wait"}

// lastCommand is a script's last command. call is nil when that can't take
// arguments; what then names it.
type lastCommand struct {
	call    *syntax.CallExpr
	what    string
	follows bool // other commands run before it
}

// findLast's parsed is false for a shell or script the parser doesn't know.
func findLast(shellPath, script string) (last lastCommand, parsed bool) {
	lang := syntax.LangBash
	switch filepath.Base(shellPath) {
	case "fish":
		return last, false
	case "zsh":
		lang = syntax.LangZsh
	case "mksh", "lksh", "pdksh", "oksh", "loksh":
		lang = syntax.LangMirBSDKorn
	}
	file, err := syntax.NewParser(syntax.Variant(lang)).Parse(strings.NewReader(script), "")
	if err != nil {
		return last, false
	}
	if len(file.Stmts) == 0 {
		return lastCommand{what: "a comment"}, true
	}
	last.follows = len(file.Stmts) > 1
	cmd := file.Stmts[len(file.Stmts)-1].Cmd
	for {
		switch c := cmd.(type) {
		case *syntax.CallExpr:
			if len(c.Args) == 0 {
				last.what = "a variable assignment"
				return last, true
			}
			last.call = c
			return last, true
		case *syntax.BinaryCmd:
			last.follows = true
			cmd = c.Y.Cmd
			continue
		case *syntax.TimeClause:
			if c.Stmt != nil {
				cmd = c.Stmt.Cmd
				continue
			}
		}
		last.what = describe(cmd)
		return last, true
	}
}

func describe(cmd syntax.Command) string {
	switch cmd.(type) {
	case *syntax.Subshell:
		return "a (subshell)"
	case *syntax.Block:
		return "a { block }"
	case *syntax.IfClause:
		return "an if block"
	case *syntax.ForClause, *syntax.WhileClause:
		return "a loop"
	case *syntax.CaseClause:
		return "a case block"
	case *syntax.FuncDecl:
		return "a function definition"
	case *syntax.DeclClause:
		return "a variable declaration"
	default:
		return "something other than a command"
	}
}
