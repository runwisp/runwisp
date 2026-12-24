// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package shellargs

import (
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mustAppend(t *testing.T, shell, script string, tokens []string) string {
	t.Helper()
	out, err := Append(shell, script, tokens)
	require.NoError(t, err)
	return out
}

func TestAppend_NoTokensLeavesScriptUnchanged(t *testing.T) {
	assert.Equal(t, "backup.sh", mustAppend(t, "/bin/sh", "backup.sh", nil))
}

func TestAppend_QuotesEachToken(t *testing.T) {
	script := mustAppend(t, "/bin/sh", "backup.sh", []string{"/data", "--region", "eu", "--force"})
	assert.Equal(t, `backup.sh '/data' '--region' 'eu' '--force'`, script)
}

func TestAppend_SpacesStayOneArgv(t *testing.T) {
	script := mustAppend(t, "/bin/sh", "deploy.sh", []string{"my project"})
	assert.Equal(t, `deploy.sh 'my project'`, script)
}

func TestAppend_TrailingNewlineAttachesToFinalCommand(t *testing.T) {
	// A multiline `run` block ends in a newline. Tokens must attach to the
	// final command, not become a separate one — otherwise a value like `id`
	// would run the `id` binary on its own line.
	script := mustAppend(t, "/bin/sh", "echo start\nbackup.sh\n", []string{"id"})
	assert.Equal(t, "echo start\nbackup.sh 'id'\n", script)
}

// fish treats \' inside single quotes as an escape, so POSIX close-escape-reopen quoting lets
// a value like \';cmd;# close the quote and run cmd.
func TestAppend_FishValueStaysLiteral(t *testing.T) {
	fish, err := exec.LookPath("fish")
	if err != nil {
		t.Skip("fish not installed")
	}
	for _, v := range []string{`\';echo PWNED;#`, `a\`, `\\'`, `$HOME (echo x) "q"`, "line\nbreak"} {
		script := mustAppend(t, fish, "printf '%s' ", []string{v})
		out, err := exec.Command(fish, "-c", script).Output()
		require.NoError(t, err, script)
		assert.Equal(t, v, string(out), script)
	}
}

func TestAppend_UnknownInterpreterRefusesTokens(t *testing.T) {
	_, err := Append("/usr/bin/python3", "print(1)", []string{"x"})
	assert.Error(t, err)
	out, err := Append("/usr/bin/python3", "print(1)", nil)
	require.NoError(t, err)
	assert.Equal(t, "print(1)", out)
}

// The end of the text is often not the end of the last command.
func TestAppend_FindsTheLastCommand(t *testing.T) {
	for script, want := range map[string]string{
		"show.sh # nightly":                 "show.sh 'x' # nightly",
		"show.sh\n# end":                    "show.sh 'x'\n# end",
		"show.sh;":                          "show.sh 'x';",
		"show.sh &":                         "show.sh 'x' &",
		"show.sh a > out.txt 2>&1":          "show.sh a 'x' > out.txt 2>&1",
		"show.sh a \\\n  b \\\n":            "show.sh a \\\n  b 'x' \\\n",
		"cat <<EOF\nhello\nEOF\n":           "cat 'x' <<EOF\nhello\nEOF\n",
		"cd /app && show.sh":                "cd /app && show.sh 'x'",
		"gen | show.sh # last":              "gen | show.sh 'x' # last",
		"time show.sh":                      "time show.sh 'x'",
		`show.sh "a # b" 'c;'`:              `show.sh "a # b" 'c;' 'x'`,
		"show.sh \"$(date # now\n)\" # end": "show.sh \"$(date # now\n)\" 'x' # end",
		"A=1 show.sh ě # ž":                 "A=1 show.sh ě 'x' # ž",
	} {
		assert.Equal(t, want, mustAppend(t, "/bin/sh", script, []string{"x"}))
	}
}

func TestAppend_RefusesAnEndWithoutArguments(t *testing.T) {
	for script, what := range map[string]string{
		"(show.sh)":                   "subshell",
		"{ show.sh; }":                "block",
		"for i in 1 2; do s $i; done": "loop",
		"if true; then show.sh; fi":   "if block",
		"show.sh\nA=1":                "assignment",
		"show.sh\nexport A=1":         "declaration",
		"# nothing":                   "comment",
	} {
		_, err := Append("/bin/sh", script, []string{"x"})
		require.ErrorContains(t, err, what, script)
		out, err := Append("/bin/sh", script, nil)
		require.NoError(t, err)
		assert.Equal(t, script, out, "a run that sets no parameter still works")
	}
}

// The parser reads no fish, and not all of zsh. A value that isn't an argument for
// sure could run as a command.
func TestAppend_RefusesAnEndItCannotRead(t *testing.T) {
	for script, shell := range map[string]string{
		"show.sh;":               "/usr/bin/fish",
		"show.sh &\n":            "/usr/bin/fish",
		"show.sh |":              "/usr/bin/fish",
		"show.sh # nightly":      "/usr/bin/fish",
		"show.sh\n# end":         "/usr/bin/fish",
		"":                       "/usr/bin/fish",
		"if [ broken":            "/bin/sh",
		"if (\ncat <<E\nhi\nE\n": "/usr/bin/zsh",
	} {
		_, err := Append(shell, script, []string{"id"})
		require.ErrorContains(t, err, "can't tell", script)
	}
	assert.Equal(t, "# a\nshow.sh 'id'", mustAppend(t, "/usr/bin/fish", "# a\nshow.sh\n", []string{"id"}))
}

func TestProblem(t *testing.T) {
	for script, want := range map[string]string{
		"show.sh":                        "",
		"echo":                           "",
		"cd /app && show.sh # nightly":   "",
		"show.sh && echo done":           `"echo"`,
		"show.sh | tee out.log":          `"tee"`,
		"show.sh\nexit":                  `"exit"`,
		"while read l; do echo $l; done": "a loop",
		"if [ broken":                    "can't tell",
		"show.sh; printf 'arg=%s\\n'":    "",
	} {
		got := Problem("", script)
		if want == "" {
			assert.Empty(t, got, script)
		} else {
			assert.Contains(t, got, want, script)
		}
	}
	assert.Empty(t, Problem("/usr/bin/fish", "show.sh; and echo done"))
	assert.Contains(t, Problem("/usr/bin/fish", "show.sh;"), "can't tell")
}
