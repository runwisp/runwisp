// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mustAppend(t *testing.T, shell, script string, tokens []string) string {
	t.Helper()
	out, err := appendArgTokens(shell, script, tokens)
	require.NoError(t, err)
	return out
}

func TestAppendArgTokens_NoTokensLeavesScriptUnchanged(t *testing.T) {
	assert.Equal(t, "backup.sh", mustAppend(t, "/bin/sh", "backup.sh", nil))
}

func TestAppendArgTokens_QuotesEachToken(t *testing.T) {
	script := mustAppend(t, "/bin/sh", "backup.sh", []string{"/data", "--region", "eu", "--force"})
	assert.Equal(t, `backup.sh '/data' '--region' 'eu' '--force'`, script)
}

func TestAppendArgTokens_SpacesStayOneArgv(t *testing.T) {
	script := mustAppend(t, "/bin/sh", "deploy.sh", []string{"my project"})
	assert.Equal(t, `deploy.sh 'my project'`, script)
}

func TestAppendArgTokens_TrailingNewlineAttachesToFinalCommand(t *testing.T) {
	// A multiline `run` block ends in a newline. Tokens must attach to the
	// final command, not become a separate one — otherwise a value like `id`
	// would run the `id` binary on its own line.
	script := mustAppend(t, "/bin/sh", "echo start\nbackup.sh\n", []string{"id"})
	assert.Equal(t, "echo start\nbackup.sh 'id'", script)
}

// fish treats \' inside single quotes as an escape, so POSIX close-escape-reopen quoting lets
// a value like \';cmd;# close the quote and run cmd.
func TestAppendArgTokens_FishValueStaysLiteral(t *testing.T) {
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

func TestAppendArgTokens_UnknownInterpreterRefusesTokens(t *testing.T) {
	_, err := appendArgTokens("/usr/bin/python3", "print(1)", []string{"x"})
	assert.Error(t, err)
	out, err := appendArgTokens("/usr/bin/python3", "print(1)", nil)
	require.NoError(t, err)
	assert.Equal(t, "print(1)", out)
}
