// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux

package limits

import "os/exec"

type cgroupTree struct{}

// Open returns the run's limits, nil when spec has none.
func (m *Manager) Open(_ string, spec Spec) *Run {
	if spec.none() {
		return nil
	}
	r := &Run{m: m, spec: spec, done: make(chan struct{})}
	if spec.CPUs > 0 {
		r.notice = "max_cpus has no effect here: it needs Linux"
	}
	return r
}

func (r *Run) start(cmd *exec.Cmd) error { return cmd.Start() }

func (r *Run) watchCgroup(func([]int)) {}

func (r *Run) close() {}
