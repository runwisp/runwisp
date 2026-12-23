// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package account

import (
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeNSS answers the exact command lines in answers; every other one behaves as
// on a box without getent.
func fakeNSS(t *testing.T, answers map[string]string) {
	t.Helper()
	real := nssCommand
	t.Cleanup(func() { nssCommand = real })
	nssCommand = func(name string, args ...string) (string, error) {
		if out, ok := answers[strings.Join(append([]string{name}, args...), " ")]; ok {
			return out, nil
		}
		return "", exec.ErrNotFound
	}
}

func TestDirectoryAccountIsFoundThroughNSS(t *testing.T) {
	const entry = "jane.doe:*:424242:424243:Jane Doe:/home/jane.doe:/bin/bash\n"
	fakeNSS(t, map[string]string{
		"getent passwd jane.doe":  entry,
		"getent passwd 424242":    entry,
		"getent group rw-no-such": "rw-no-such:*:424250:jane.doe\n",
		"id -G -- jane.doe":       "424243 424250\n",
	})

	u, err := Lookup("jane.doe")
	require.NoError(t, err)
	assert.Equal(t, "424242", u.Uid)
	assert.Equal(t, "424243", u.Gid)
	assert.Equal(t, "/home/jane.doe", u.HomeDir)
	assert.True(t, Exists("jane.doe"))

	byID, err := LookupID("424242")
	require.NoError(t, err)
	assert.Equal(t, "jane.doe", byID.Username)

	g, err := LookupGroup("rw-no-such")
	require.NoError(t, err)
	assert.Equal(t, "424250", g.Gid)

	gids, err := GroupIDs(u)
	require.NoError(t, err)
	assert.Equal(t, []string{"424243", "424250"}, gids)
}

func TestMissingAccountStaysMissing(t *testing.T) {
	fakeNSS(t, map[string]string{
		// getent takes a uid where a name was asked for; that is not this account.
		"getent passwd 424242": "jane.doe:*:424242:424243:Jane Doe:/home/jane.doe:/bin/bash\n",
	})
	assert.False(t, Exists("424242"))
	assert.False(t, Exists("rw-no-such-user"))
	assert.False(t, Exists("--help"))
	assert.False(t, Exists(""))
}

func TestLocalAccountNeedsNoNSS(t *testing.T) {
	fakeNSS(t, nil)
	u, err := Lookup("root")
	require.NoError(t, err)
	assert.Equal(t, "0", u.Uid)
	_, err = GroupIDs(u)
	require.NoError(t, err)
}

// A directory server that is down says nothing about the account, so it must
// not read as "no such account": that would drop a job cron runs.
func TestFailedNSSLookupIsNotAMissingAccount(t *testing.T) {
	real := nssCommand
	t.Cleanup(func() { nssCommand = real })
	nssCommand = func(string, ...string) (string, error) { return "", errors.New("signal: killed") }

	_, err := Lookup("rw-no-such-user")
	require.ErrorContains(t, err, "signal: killed")
	assert.True(t, Exists("rw-no-such-user"))
}
