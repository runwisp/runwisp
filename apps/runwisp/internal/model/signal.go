// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package model

import (
	"slices"
	"strings"
)

// StopSignals are the names stop_signal accepts. SIGKILL always follows after
// graceful_stop. The executor maps them to syscall signals, which keeps this
// package portable.
var StopSignals = []string{"SIGTERM", "SIGINT", "SIGQUIT", "SIGHUP", "SIGKILL", "SIGUSR1", "SIGUSR2"}

// NormalizeSignalName returns the "SIGxxx" form and whether it is a stop signal.
// Case and the "SIG" prefix don't matter.
func NormalizeSignalName(name string) (string, bool) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "", false
	}
	up := strings.ToUpper(trimmed)
	if !strings.HasPrefix(up, "SIG") {
		up = "SIG" + up
	}
	return up, slices.Contains(StopSignals, up)
}
