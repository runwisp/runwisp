// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
)

// An agent runs what these files say word for word, so every command and flag
// in them has to exist and every config block has to load.
func TestAgentDocsMatchTheBinary(t *testing.T) {
	command := regexp.MustCompile("(?m)(?:^|[`|] ?|sudo |runwisp )runwisp((?: +(?:'[^']*'|\"[^\"]*\"|[^\\s`|#'\"]+))*)")
	block := regexp.MustCompile("(?s)```toml[^\n]*\n(.*?)```")
	for _, file := range []string{
		"../../../../skills/runwisp/SKILL.md",
		"../../../docs/src/content/docs/reference/agents.mdx",
	} {
		raw, err := os.ReadFile(file)
		require.NoError(t, err)
		text := string(raw)

		commands := command.FindAllStringSubmatch(text, -1)
		require.NotEmpty(t, commands, file)
		for _, m := range commands {
			args := strings.Fields(m[1])
			cmd, rest, err := rootCmd.Find(args)
			if !assert.NoError(t, err, "%s: %s", file, m[0]) {
				continue
			}
			cmd.InitDefaultHelpFlag()
			for _, arg := range rest {
				name, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
				switch {
				case strings.HasPrefix(arg, "--"):
					assert.True(t, cmd.Flag(name) != nil || cmd.InheritedFlags().Lookup(name) != nil, "%s: no flag %s in %q", file, arg, m[0])
				case strings.HasPrefix(arg, "-"):
					assert.True(t, cmd.Flags().ShorthandLookup(name) != nil || cmd.InheritedFlags().ShorthandLookup(name) != nil, "%s: no flag %s in %q", file, arg, m[0])
				}
			}
		}

		for _, m := range block.FindAllStringSubmatch(text, -1) {
			path := filepath.Join(t.TempDir(), "runwisp.toml")
			require.NoError(t, os.WriteFile(path, []byte(m[1]), 0o600))
			_, err := config.Load(path)
			assert.NoError(t, err, "%s:\n%s", file, m[1])
		}
	}
}
