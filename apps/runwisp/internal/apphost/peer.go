// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package apphost

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"syscall"
	"time"
)

// exitCheckInterval is how often a connected app's process is checked.
const exitCheckInterval = time.Second

// exitCheck returns a func that reports whether the process that opened conn is
// gone, or nil when it can't be told. The pid comes from the kernel, not from the
// app, whose own pid means nothing here when it runs in another container.
func exitCheck(conn net.Conn) func() bool {
	c, ok := conn.(*net.UnixConn)
	if !ok {
		return nil
	}
	pid := peerPID(c)
	if pid <= 0 {
		return nil
	}
	return func() bool { return processExited(pid) }
}

func processExited(pid int) bool {
	if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		return true
	}
	// A zombie: a container's PID 1 may never reap it. macOS has no /proc.
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	return err == nil && bytes.HasPrefix(stat[bytes.LastIndexByte(stat, ')')+1:], []byte(" Z"))
}

// closeOnExit closes the connection of an app whose process is gone. EOF alone
// doesn't tell: PHP can't keep the processes it starts from inheriting the socket,
// so a run that outlives a killed worker holds it open.
func (h *Host) closeOnExit(s *session) {
	for !s.exited() {
		select {
		case <-s.done:
			return
		case <-h.after(exitCheckInterval):
		}
	}
	slog.Info("The app's process is gone; closing its connection", "app", s.app, "pid", s.pid)
	_ = s.conn.Close()
}
