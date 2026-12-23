// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package await bounds a test's wait on a channel. It imports nothing from
// RunWisp, so any package's internal tests can use it.
package await

import (
	"testing"
	"time"
)

// Recv returns the next value from ch, or the zero value once ch is closed. It
// fails the test with the given message if neither happens within timeout.
func Recv[T any](t testing.TB, ch <-chan T, timeout time.Duration, format string, args ...any) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(timeout):
		t.Fatalf(format, args...)
		panic("unreachable")
	}
}
