// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package apphost

import (
	"net"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExitCheckSeesThePeerProcess(t *testing.T) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	require.NoError(t, err)
	peer := os.NewFile(uintptr(fds[1]), "peer")
	defer peer.Close()
	f := os.NewFile(uintptr(fds[0]), "daemon")
	conn, err := net.FileConn(f)
	require.NoError(t, f.Close())
	require.NoError(t, err)
	defer conn.Close()

	exited := exitCheck(conn)
	require.NotNil(t, exited)
	assert.False(t, exited(), "the peer is this test")

	pipe, other := net.Pipe()
	defer pipe.Close()
	defer other.Close()
	assert.Nil(t, exitCheck(pipe), "no pid to check")
}

func TestProcessExited(t *testing.T) {
	cmd := exec.Command("true")
	require.NoError(t, cmd.Start())
	pid := cmd.Process.Pid
	// Unreaped it is a zombie, which only Linux's /proc tells from a live one.
	if runtime.GOOS == "linux" {
		assert.Eventually(t, func() bool { return processExited(pid) }, 10*time.Second, 10*time.Millisecond)
	}
	require.NoError(t, cmd.Wait())
	assert.True(t, processExited(pid))
}
