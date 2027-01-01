// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Windows editors save .env with a byte order mark; runwisp.toml may have one too.
func TestEnvFileWithByteOrderMark(t *testing.T) {
	env, err := parseEnvFile(strings.NewReader("\ufeffDB_HOST=localhost\n"))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"DB_HOST": "localhost"}, env)
}

func TestEnvFileExportPrefix(t *testing.T) {
	env, err := parseEnvFile(strings.NewReader("export A=1\nexport\tB=2\nexported=3\nexport=4\n"))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"A": "1", "B": "2", "exported": "3", "export": "4"}, env)
}
