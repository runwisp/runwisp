// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package crashguard turns a panic in a daemon goroutine into the ordinary
// SIGTERM shutdown. An unrecovered one would crash the process without letting
// an attached TUI restore the terminal. The panic is latched (Panicked) so the
// daemon still exits non-zero and a service manager restarts it.
package crashguard

import (
	"fmt"
	"log/slog"
	"os"
	"runtime/debug"
	"sync/atomic"
	"syscall"
)

var panicked atomic.Pointer[error]

// Panicked returns the first panic Guard recovered in this process, or nil. The
// daemon reads it to exit non-zero.
func Panicked() error {
	if p := panicked.Load(); p != nil {
		return *p
	}
	return nil
}

// Guard recovers a panic, logs and latches it, then sends itself SIGTERM. Defer
// it at the top of every long-lived daemon goroutine. Afterwards it blocks
// forever, so the goroutine can't return into a half-broken subsystem; the
// shutdown timeouts bound that.
func Guard() {
	r := recover()
	if r == nil {
		return
	}
	slog.Error("daemon goroutine panicked; initiating shutdown",
		"panic", r, "stack", string(debug.Stack()))
	// Latched before the signal, so the shutdown sees it.
	err := fmt.Errorf("daemon goroutine panicked: %v", r)
	panicked.CompareAndSwap(nil, &err)
	if p, err := os.FindProcess(os.Getpid()); err == nil {
		_ = p.Signal(syscall.SIGTERM)
	}
	select {} // block until the shutdown path tears the process down
}
