// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build unix

package procstat

import (
	"runtime/metrics"
	"syscall"
	"time"
)

// Self reads RunWisp's own process: CPU used since it started, and the memory
// the Go runtime holds from the OS (all of the daemon's, SQLite included, since
// it is pure Go).
func Self() Reading {
	var r Reading
	var ru syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &ru) == nil {
		r.CPU = time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
	}
	s := []metrics.Sample{{Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
	metrics.Read(s)
	if s[0].Value.Kind() == metrics.KindUint64 && s[1].Value.Kind() == metrics.KindUint64 {
		r.RSS = int64(s[0].Value.Uint64() - s[1].Value.Uint64())
	}
	return r
}
