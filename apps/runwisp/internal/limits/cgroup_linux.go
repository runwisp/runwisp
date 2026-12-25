// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package limits

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/crashguard"
	"golang.org/x/sys/unix"
)

const (
	cpuPeriod = 100_000 // microseconds, the kernel's default
	minQuota  = 1_000   // the least the kernel takes

	runPrefix = "run-"
	// staleAfter keeps setup from removing the cgroup another RunWisp process has
	// made but not filled yet.
	staleAfter = time.Minute
	// watchInterval is how soon a run over its memory limit is killed. The kernel
	// slows it down meanwhile, so it can't get far.
	watchInterval = 100 * time.Millisecond
	// drainRounds bounds emptying a cgroup whose processes keep forking.
	drainRounds = 20
	cldTrapped  = 4 // CLD_TRAPPED, which x/sys/unix lacks
)

// cgroupTree is this daemon's cgroup, with one below it per run.
type cgroupTree struct {
	dir         string
	memory, cpu bool  // what the kernel limits
	err         error // why not both
	trace       bool  // how startIn places a process
}

// setup makes the daemon's cgroup in the highest one RunWisp may write to: the top
// for root, user@UID.service for a user, the container's own in a container. Below
// the daemon's own service it would need Delegate=, which units installed before
// this lack, and systemd could undo it.
func (m *Manager) setup() *cgroupTree {
	t := &cgroupTree{}
	base, err := m.highestWritable()
	if err != nil {
		t.err = err
		return t
	}
	dir := filepath.Join(base, m.name)
	if err := mkdir(dir); err != nil {
		t.err = err
		return t
	}
	if err := vacate(base, dir); err != nil {
		t.err = err
		return t
	}
	memErr, cpuErr := enable("memory", base, dir), enable("cpu", base, dir)
	if err := t.tryPlacement(dir); err != nil {
		t.err = err
		return t
	}
	t.dir, t.memory, t.cpu, t.err = dir, memErr == nil, cpuErr == nil, errors.Join(memErr, cpuErr)

	stale, _ := filepath.Glob(filepath.Join(dir, runPrefix+"*"))
	for _, d := range stale {
		if info, err := os.Stat(d); err == nil && time.Since(info.ModTime()) > staleAfter {
			m.leftovers = append(m.leftovers, d)
		}
	}
	return t
}

func (m *Manager) highestWritable() (string, error) {
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return "", err
	}
	return highestWritable(m.root, string(b), func(dir string) error {
		return errors.Join(
			unix.Access(filepath.Join(dir, "cgroup.procs"), unix.W_OK),
			unix.Access(filepath.Join(dir, "cgroup.subtree_control"), unix.W_OK))
	})
}

// highestWritable walks up from the cgroup v2 entry of a /proc/<pid>/cgroup.
func highestWritable(root, procCgroup string, writable func(dir string) error) (string, error) {
	own := ""
	for line := range strings.Lines(procCgroup) {
		if path, ok := strings.CutPrefix(strings.TrimSpace(line), "0::"); ok {
			own = path
		}
	}
	if own == "" {
		return "", errors.New("no cgroup v2")
	}
	best := ""
	for dir := filepath.Join(root, own); ; dir = filepath.Dir(dir) {
		if err := writable(dir); err != nil {
			if best == "" {
				return "", firstError(err)
			}
			return best, nil
		}
		best = dir
		if dir == filepath.Clean(root) {
			return best, nil
		}
	}
}

// firstError unwraps an errors.Join, whose message has one line per error.
func firstError(err error) error {
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		return j.Unwrap()[0]
	}
	return err
}

// vacate moves base's own processes into a child, because a cgroup can't hold both
// processes and limited children. Only a container's root has any here; the top
// of the real tree, which has no cgroup.type, is exempt from the rule.
func vacate(base, dir string) error {
	if _, err := os.Stat(filepath.Join(base, "cgroup.type")); err != nil {
		return nil
	}
	leaf := filepath.Join(dir, "daemon")
	for range drainRounds {
		b, err := os.ReadFile(filepath.Join(base, "cgroup.procs"))
		if err != nil {
			return err
		}
		pids := strings.Fields(string(b))
		if len(pids) == 0 {
			return nil
		}
		if err := movePIDs(leaf, pids); err != nil {
			return err
		}
	}
	return fmt.Errorf("%s keeps getting new processes", base)
}

func movePIDs(cgroup string, pids []string) error {
	if err := mkdir(cgroup); err != nil {
		return err
	}
	for _, pid := range pids {
		if pid == "0" { // writing it would mean this process
			return errors.New("the cgroup holds a process from outside this container")
		}
		// One that has exited meanwhile is fine.
		if err := write(cgroup, "cgroup.procs", pid); err != nil && !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("could not move process %s: %w", pid, err)
		}
	}
	return nil
}

func enable(controller string, dirs ...string) error {
	for _, dir := range dirs {
		if err := write(dir, "cgroup.subtree_control", "+"+controller); err != nil {
			return fmt.Errorf("the %s controller is not available", controller)
		}
	}
	return nil
}

// tryPlacement starts a process in a cgroup of its own, because a run whose start
// fails can't be started again without one. It settles which way startIn uses.
func (t *cgroupTree) tryPlacement(dir string) error {
	probe := filepath.Join(dir, fmt.Sprintf("probe-%d", os.Getpid()))
	if err := mkdir(probe); err != nil {
		return err
	}
	defer removeCgroup(probe)
	fd, err := openDir(probe)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	try := func() error {
		cmd := exec.Command("/bin/sh", "-c", ":")
		cmd.SysProcAttr = &syscall.SysProcAttr{}
		if err := t.startIn(cmd, probe, fd); err != nil {
			return err
		}
		return cmd.Wait()
	}
	if try() == nil {
		return nil
	}
	t.trace = true
	return try()
}

// startIn starts cmd in the cgroup dir, open as fd, before it can run or fork
// anything outside it. The kernel does that in one step with clone3, which Docker's
// default seccomp profile blocks. There cmd starts traced, so it stops at its first
// instruction, and is moved then.
func (t *cgroupTree) startIn(cmd *exec.Cmd, dir string, fd int) error {
	if !t.trace {
		cmd.SysProcAttr.UseCgroupFD, cmd.SysProcAttr.CgroupFD = true, fd
		return cmd.Start()
	}
	// Only the thread that started a traced process may let go of it.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	cmd.SysProcAttr.Ptrace = true
	if err := cmd.Start(); err != nil {
		return err
	}
	if err := moveStopped(dir, cmd.Process.Pid); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("could not move the process to its cgroup: %w", err)
	}
	return nil
}

func moveStopped(dir string, pid int) error {
	var info unix.Siginfo
	for {
		// WNOWAIT leaves an exit for cmd.Wait to collect.
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WSTOPPED|unix.WEXITED|unix.WNOWAIT, nil)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
	if info.Code != cldTrapped { // killed already
		return nil
	}
	if err := write(dir, "cgroup.procs", strconv.Itoa(pid)); err != nil {
		return err
	}
	return unix.PtraceDetach(pid)
}

// open gives r a cgroup with the limits the kernel can enforce, and reports whether
// CPU is one.
func (t *cgroupTree) open(r *Run, runID string) (cpu bool, err error) {
	limitMemory, limitCPU := t.memory && r.spec.Memory > 0, t.cpu && r.spec.CPUs > 0
	if !limitMemory && !limitCPU {
		return false, nil
	}
	dir := filepath.Join(t.dir, runPrefix+runID)
	if err := mkdir(dir); err != nil {
		return false, err
	}
	memory := false
	if limitMemory {
		// With memory.max alone, a run that writes files faster than the disk takes
		// them is killed over the unwritten data. At memory.high it is slowed down
		// instead, and so is one that holds too much, which watchCgroup then kills.
		// memory.max is for a jump past both, and for when the daemon is gone.
		limit := r.spec.Memory
		memory = write(dir, "memory.max", strconv.FormatInt(limit+limit/4, 10)) == nil &&
			write(dir, "memory.high", strconv.FormatInt(limit, 10)) == nil
		// Neither is needed for the limit. Without swap accounting there is no
		// memory.swap.max; with it, a run would grow into swap and slow the machine.
		_ = write(dir, "memory.swap.max", "0")
		_ = write(dir, "memory.oom.group", "1")
	}
	if limitCPU {
		quota := max(minQuota, int64(r.spec.CPUs*cpuPeriod))
		err = write(dir, "cpu.max", fmt.Sprintf("%d %d", quota, cpuPeriod))
	}
	fd, openErr := openDir(dir)
	if openErr != nil {
		removeCgroup(dir)
		return false, openErr
	}
	r.cgroup, r.dirFD, r.cgroupMemory = dir, fd, memory
	return limitCPU && err == nil, err
}

func (r *Run) watchCgroup(over func(pids []int)) {
	defer crashguard.Guard()
	tick := time.NewTicker(watchInterval)
	defer tick.Stop()
	for {
		select {
		case <-r.done:
			return
		case <-tick.C:
			if heldMemory(r.cgroup, r.spec.Memory) > r.spec.Memory {
				over(cgroupPIDs(r.cgroup))
			}
		}
	}
}

// heldMemory is the memory in a cgroup that the kernel can't take back: without
// files and caches. It returns early while all of it is below limit.
func heldMemory(dir string, limit int64) int64 {
	b, err := os.ReadFile(filepath.Join(dir, "memory.current"))
	if err != nil {
		return 0
	}
	held, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil || held < limit {
		return held
	}
	b, err = os.ReadFile(filepath.Join(dir, "memory.stat"))
	if err != nil {
		return 0
	}
	for line := range strings.Lines(string(b)) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), " ")
		n, _ := strconv.ParseInt(value, 10, 64)
		switch key {
		case "file", "slab_reclaimable":
			held -= n
		case "shmem": // also in file, but only swap could take it
			held += n
		}
	}
	return held
}

func cgroupPIDs(dir string) []int {
	b, _ := os.ReadFile(filepath.Join(dir, "cgroup.procs"))
	var pids []int
	for f := range strings.FieldsSeq(string(b)) {
		// 0 is a process outside this container, and to kill(2) the caller's group.
		if pid, err := strconv.Atoi(f); err == nil && pid > 0 {
			pids = append(pids, pid)
		}
	}
	return pids
}

func oomKilled(dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, "memory.events"))
	if err != nil {
		return false
	}
	for line := range strings.Lines(string(b)) {
		if n, ok := strings.CutPrefix(strings.TrimSpace(line), "oom_kill "); ok {
			return n != "0"
		}
	}
	return false
}

func openDir(dir string) (int, error) {
	return unix.Open(dir, unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC, 0)
}

func write(dir, file, value string) error {
	return os.WriteFile(filepath.Join(dir, file), []byte(value), 0o644)
}

func mkdir(dir string) error {
	if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}

// removeCgroup reports whether dir is gone. The kernel refuses while it has a
// process.
func removeCgroup(dir string) bool {
	err := unix.Rmdir(dir)
	return err == nil || errors.Is(err, unix.ENOENT)
}
