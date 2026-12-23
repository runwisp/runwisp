// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	rdebug "runtime/debug"

	"github.com/charmbracelet/fang"
	"github.com/runwisp/runwisp/apps/runwisp/internal/version"

	// Embed the time zone database so timezones resolve on slim images without
	// tzdata. Costs ~450 KB. The system zoneinfo wins when present, and the embedded
	// copy is as old as the Go release that built the binary.
	_ "time/tzdata"
)

// defaultMemoryLimitBytes trades CPU for RSS, so the heap doesn't grow to twice
// its live size. It is well above the working set seen in practice, and
// GOMEMLIMIT overrides it.
const defaultMemoryLimitBytes int64 = 128 << 20

// defaultMaxProcs caps GOMAXPROCS, as its per-P caches and idle threads raise
// idle RSS on many-core hosts and a mostly idle supervisor needs few.
const defaultMaxProcs = 4

func applyDefaultMemoryLimit() {
	if _, set := os.LookupEnv("GOMEMLIMIT"); set {
		return
	}
	rdebug.SetMemoryLimit(defaultMemoryLimitBytes)
}

// applyDefaultMaxProcs only ever lowers the value, so a container with a smaller
// CPU quota keeps its own. Setting it disables the runtime's dynamic cgroup
// re-adjustment, which is acceptable here.
func applyDefaultMaxProcs() {
	if _, set := os.LookupEnv("GOMAXPROCS"); set {
		return
	}
	if runtime.GOMAXPROCS(0) > defaultMaxProcs {
		runtime.GOMAXPROCS(defaultMaxProcs)
	}
}

func main() {
	applyDefaultMemoryLimit()
	applyDefaultMaxProcs()
	// WithNotifySignal is left off on purpose: the daemon owns its signal handlers.
	err := fang.Execute(
		context.Background(),
		rootCmd,
		fang.WithVersion(version.Version),
		fang.WithColorSchemeFunc(brandColorScheme),
		fang.WithErrorHandler(handleCLIError),
	)
	if errors.Is(err, errRestartInPlace) {
		// Every defer of the old daemon has run (lock released, DB closed, terminal
		// restored).
		err = reexec()
		fmt.Fprintf(os.Stderr, "runwisp: restart failed: %v\n", err)
	}
	if err != nil {
		os.Exit(1)
	}
}
