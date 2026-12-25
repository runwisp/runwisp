// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package limits

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os/exec"
	"runtime"
	"slices"

	"golang.org/x/sys/unix"
)

// Open returns the run's limits, nil when spec has none. It always succeeds: what
// cgroups can't limit falls to WatchMemory's caller and to pinning.
func (m *Manager) Open(runID string, spec Spec) *Run {
	if spec.none() {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.kernel == nil {
		m.kernel = m.setup()
		slog.Debug("Resource limits set up", "cgroup", m.kernel.dir, "memory", m.kernel.memory, "cpu", m.kernel.cpu, "err", m.kernel.err)
	}
	m.leftovers = slices.DeleteFunc(m.leftovers, removeCgroup)

	r := &Run{m: m, spec: spec, done: make(chan struct{})}
	cpu, err := m.kernel.open(r, runID)
	if spec.CPUs > 0 && !cpu {
		r.pin(cmp.Or(err, m.kernel.err))
	}
	return r
}

// pin chooses the cores for a run whose CPU the kernel can't limit exactly. It takes
// the ones the fewest runs are pinned to; m.mu must be held.
func (r *Run) pin(cause error) {
	want := int(math.Ceil(r.spec.CPUs))
	if float64(want) != r.spec.CPUs {
		why := fmt.Sprintf("RunWisp can't write to cgroups (%v)", cause)
		if errors.Is(cause, unix.EROFS) { // only in a container
			why = "this container may not divide its CPU. With Docker 28 or newer, " +
				"`security_opt: [writable-cgroups=true]` on it makes the limit exact"
		}
		r.notice = fmt.Sprintf("max_cpus = %g is rounded up to %d here, because %s. "+
			"See https://docs.runwisp.com/configuration/tasks/#how-limits-are-applied", r.spec.CPUs, want, why)
	}
	var allowed unix.CPUSet
	if err := unix.SchedGetaffinity(0, &allowed); err != nil {
		r.notice = fmt.Sprintf("max_cpus has no effect here: %v", err)
		return
	}
	r.cores = pickCores(allowedCores(&allowed), r.m.coreUse, want)
	for _, c := range r.cores {
		r.m.coreUse[c]++
	}
}

func allowedCores(set *unix.CPUSet) []int {
	var cores []int
	for c := range len(set) * 64 {
		if set.IsSet(c) {
			cores = append(cores, c)
		}
	}
	return cores
}

// pickCores returns the n least used cores, or nil when that would be all of them.
func pickCores(cores []int, use map[int]int, n int) []int {
	if n >= len(cores) {
		return nil
	}
	cores = slices.Clone(cores)
	slices.SortStableFunc(cores, func(a, b int) int { return use[a] - use[b] })
	return cores[:n]
}

func (r *Run) start(cmd *exec.Cmd) error {
	start := cmd.Start
	if r.cgroup != "" {
		start = func() error { return r.m.kernel.startIn(cmd, r.cgroup, r.dirFD) }
	}
	if len(r.cores) == 0 {
		return start()
	}
	// A child inherits the affinity of the thread that forks it. Threads the Go
	// runtime starts meanwhile don't: it never clones a locked one.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var before, pinned unix.CPUSet
	for _, c := range r.cores {
		pinned.Set(c)
	}
	if err := unix.SchedGetaffinity(0, &before); err != nil {
		return fmt.Errorf("max_cpus: %w", err)
	}
	if err := unix.SchedSetaffinity(0, &pinned); err != nil {
		return fmt.Errorf("max_cpus: %w", err)
	}
	defer func() { _ = unix.SchedSetaffinity(0, &before) }()
	return start()
}

func (r *Run) close() {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	for _, c := range r.cores {
		r.m.coreUse[c]--
	}
	if r.cgroup == "" {
		return
	}
	r.oomKill = oomKilled(r.cgroup)
	_ = unix.Close(r.dirFD)
	// Still busy while a killed process exits, or for as long as one the run left
	// in the background lives.
	if !removeCgroup(r.cgroup) {
		r.m.leftovers = append(r.m.leftovers, r.cgroup)
	}
}
