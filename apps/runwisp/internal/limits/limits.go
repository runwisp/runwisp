// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package limits caps the memory and CPU of a run's processes. It is exact where
// RunWisp can write to cgroups. Elsewhere the caller has to measure the memory
// itself (Run.WatchMemory), and the run is pinned to whole CPU cores.
package limits

import (
	"cmp"
	"os/exec"
	"sync"
)

// Spec is what one run may use; 0 is no limit.
type Spec struct {
	Memory int64   // bytes, over all its processes
	CPUs   float64 // cores
}

func (s Spec) none() bool { return s.Memory <= 0 && s.CPUs <= 0 }

const defaultCgroupRoot = "/sys/fs/cgroup"

// Manager hands out Runs. It touches no cgroup before the first limited run. All
// methods are safe for concurrent use.
type Manager struct {
	name string // of this daemon's cgroup
	root string // where cgroup v2 is mounted

	mu        sync.Mutex
	kernel    *cgroupTree // nil before setup
	coreUse   map[int]int // limited runs pinned to each core
	leftovers []string    // cgroups that couldn't be removed yet
}

// New returns a Manager whose cgroups are named after owner, so daemons that share
// a machine stay apart.
func New(owner string) *Manager { return NewAt(defaultCgroupRoot, owner) }

// NewAt is New for a cgroup file system mounted at root. Any other directory
// disables the kernel's limits.
func NewAt(root, owner string) *Manager {
	return &Manager{root: root, name: "runwisp-" + cmp.Or(owner, "cli"), coreUse: make(map[int]int)}
}

// Run holds one run's limits. A nil Run has none.
type Run struct {
	m      *Manager
	spec   Spec
	cgroup string // its directory, "" without one
	dirFD  int    // open while cgroup is set
	// cgroupMemory is whether cgroup limits the memory.
	cgroupMemory bool
	done         chan struct{} // closed by Close
	cores        []int         // to pin it to
	notice       string
	oomKill      bool
	closed       sync.Once
}

// WatchMemory has over called with the run's processes each time they are found
// holding more than the memory limit, until Close. Where it can't measure that, it
// returns the limit for the caller to watch instead of 0.
func (r *Run) WatchMemory(over func(pids []int)) (unwatched int64) {
	if r == nil || r.spec.Memory <= 0 {
		return 0
	}
	if !r.cgroupMemory {
		return r.spec.Memory
	}
	go r.watchCgroup(over)
	return 0
}

// Notice says how max_cpus differs from what was asked for, "" when it doesn't.
func (r *Run) Notice() string {
	if r == nil {
		return ""
	}
	return r.notice
}

// OOMKilled reports whether the kernel killed the run before WatchMemory saw it over
// its limit. It is known once Close was called.
func (r *Run) OOMKilled() bool { return r != nil && r.oomKill }

// Start starts cmd, which must have its SysProcAttr set, within the limits.
func (r *Run) Start(cmd *exec.Cmd) error {
	if r == nil {
		return cmd.Start()
	}
	return r.start(cmd)
}

// Close releases what the run held. Call it once its processes have ended.
func (r *Run) Close() {
	if r != nil {
		r.closed.Do(func() {
			close(r.done)
			r.close()
		})
	}
}
