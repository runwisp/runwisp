// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package testutil

import (
	"net"
	"testing"

	"github.com/stretchr/testify/require"
)

// PickFreePort returns a loopback port that was free a moment ago. The gap
// until the caller binds it is a race, acceptable for serial tests.
func PickFreePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := l.Addr().(*net.TCPAddr).Port
	require.NoError(t, l.Close())
	return port
}
