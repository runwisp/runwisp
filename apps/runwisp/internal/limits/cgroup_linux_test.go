// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package limits

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHighestWritable(t *testing.T) {
	const own = "/user.slice/user-1000.slice/user@1000.service/app.slice/x.scope"
	for name, tc := range map[string]struct {
		cgroup, writableFrom string // the highest directory RunWisp may write to
		want, wantErr        string
	}{
		"user service": {"0::" + own + "\n", "/r/user.slice/user-1000.slice/user@1000.service", "/r/user.slice/user-1000.slice/user@1000.service", ""},
		"root":         {"0::" + own + "\n", "/r", "/r", ""},
		"container":    {"0::/\n", "/r", "/r", ""},
		"read-only":    {"0::/\n", "/nowhere", "", "read-only"},
		"hybrid":       {"4:memory:/a\n0::/b\n", "/r/b", "/r/b", ""},
		"v1":           {"4:memory:/a\n", "/r", "", "no cgroup v2"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := highestWritable("/r", tc.cgroup, func(dir string) error {
				if strings.HasPrefix(dir, tc.writableFrom) {
					return nil
				}
				return errors.New("read-only")
			})
			assert.Equal(t, tc.want, got)
			if tc.wantErr != "" {
				assert.ErrorContains(t, err, tc.wantErr)
			}
		})
	}
}

func TestCgroupFiles(t *testing.T) {
	tree := &cgroupTree{dir: t.TempDir(), memory: true, cpu: true}
	r := &Run{spec: Spec{Memory: 512 << 20, CPUs: 1.5}}
	cpu, err := tree.open(r, "a")
	require.NoError(t, err)
	assert.True(t, cpu)
	assert.True(t, r.cgroupMemory)
	t.Cleanup(func() { _ = syscall.Close(r.dirFD) })

	for file, want := range map[string]string{
		"memory.high": "536870912", "memory.max": "671088640", "memory.swap.max": "0", "memory.oom.group": "1", "cpu.max": "150000 100000",
	} {
		b, err := os.ReadFile(filepath.Join(tree.dir, "run-a", file))
		require.NoError(t, err)
		assert.Equal(t, want, string(b), file)
	}

	assert.False(t, oomKilled(r.cgroup))
	require.NoError(t, write(r.cgroup, "memory.events", "low 0\noom 1\noom_kill 0\noom_group_kill 0\n"))
	assert.False(t, oomKilled(r.cgroup))
	require.NoError(t, write(r.cgroup, "memory.events", "low 0\noom 1\noom_kill 3\noom_group_kill 1\n"))
	assert.True(t, oomKilled(r.cgroup))
}

// File data the kernel can drop doesn't count, so writing a big file is no reason to
// kill a run.
func TestHeldMemory(t *testing.T) {
	dir := t.TempDir()
	assert.Zero(t, heldMemory(dir, 100), "the cgroup is gone")
	require.NoError(t, write(dir, "memory.stat", "anon 70\nfile 50\nshmem 20\nslab_reclaimable 5\nslab 9\n"))
	require.NoError(t, write(dir, "memory.current", "130\n"))
	assert.Equal(t, int64(95), heldMemory(dir, 100))
	assert.Equal(t, int64(130), heldMemory(dir, 131), "below the limit nothing is taken off")
}

func TestCgroupPIDsSkipsForeignProcesses(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, write(dir, "cgroup.procs", "0\n12\n34\n"))
	assert.Equal(t, []int{12, 34}, cgroupPIDs(dir))
}

func TestPickCores(t *testing.T) {
	cores := []int{0, 1, 4, 5}
	assert.Equal(t, []int{0}, pickCores(cores, nil, 1))
	assert.Equal(t, []int{4, 5}, pickCores(cores, map[int]int{0: 1, 1: 1}, 2))
	assert.Nil(t, pickCores(cores, nil, 4), "all of them is no limit")
	assert.Equal(t, []int{0, 1, 4, 5}, cores)
}

// Without cgroups, memory is the caller's to watch and the run is pinned.
func TestFallback(t *testing.T) {
	m := NewAt(t.TempDir(), "")
	assert.Nil(t, m.Open("none", Spec{}))

	r := m.Open("a", Spec{Memory: 1 << 20, CPUs: 0.5})
	assert.Equal(t, int64(1<<20), r.WatchMemory(nil))
	assert.Contains(t, r.Notice(), "rounded up to 1")
	cmd := exec.Command("nproc")
	cmd.SysProcAttr = &syscall.SysProcAttr{}
	var out strings.Builder
	cmd.Stdout = &out
	require.NoError(t, r.Start(cmd))
	require.NoError(t, cmd.Wait())
	assert.Equal(t, "1", strings.TrimSpace(out.String()))
	r.Close()
	r.Close()
	assert.False(t, r.OOMKilled())
	for core, n := range m.coreUse {
		assert.Zero(t, n, core)
	}
}

func TestStartInTraced(t *testing.T) {
	tree := &cgroupTree{trace: true}
	newCmd := func(ctx context.Context) *exec.Cmd {
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "(cat $0/cgroup.procs; echo \" $$\"); exit 3", t.TempDir())
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		return cmd
	}

	cmd := newCmd(t.Context())
	var out strings.Builder
	cmd.Stdout = &out
	require.NoError(t, tree.startIn(cmd, cmd.Args[3], -1))
	require.Error(t, cmd.Wait())
	assert.Equal(t, 3, cmd.ProcessState.ExitCode())
	pid := strconv.Itoa(cmd.Process.Pid)
	assert.Equal(t, pid+" "+pid, strings.TrimSpace(out.String()), "moved before it ran anything")

	cmd = newCmd(t.Context())
	require.ErrorContains(t, tree.startIn(cmd, "/nowhere", -1), "could not move")
	assert.NotNil(t, cmd.ProcessState, "it was killed, not left without a limit")
}

// Plain directories stand in for cgroups. The kernel refuses to start a process in
// one, as it does with clone3 blocked, so this goes through the traced start.
func TestSetup(t *testing.T) {
	proc, err := os.ReadFile("/proc/self/cgroup")
	require.NoError(t, err)
	_, own, ok := strings.Cut("\n"+string(proc), "\n0::")
	if !ok {
		t.Skip("no cgroup v2")
	}
	root := t.TempDir()
	base := filepath.Join(root, strings.TrimSpace(own))
	require.NoError(t, os.MkdirAll(base, 0o755))
	for _, file := range []string{"cgroup.procs", "cgroup.subtree_control"} {
		require.NoError(t, write(base, file, ""))
	}
	dir := filepath.Join(base, "runwisp-test")
	stale, fresh := filepath.Join(dir, "run-stale"), filepath.Join(dir, "run-fresh")
	require.NoError(t, os.MkdirAll(stale, 0o755))
	require.NoError(t, os.Mkdir(fresh, 0o755))
	old := time.Now().Add(-2 * staleAfter)
	require.NoError(t, os.Chtimes(stale, old, old))

	m := NewAt(root, "test")
	r := m.Open("a", Spec{Memory: 1 << 20, CPUs: 0.5})
	require.NoError(t, m.kernel.err)
	assert.True(t, m.kernel.trace)
	assert.Empty(t, r.Notice(), "the limit is exact")
	assert.NoDirExists(t, stale)
	assert.DirExists(t, fresh)

	cmd := exec.Command("/bin/sh", "-c", ":")
	cmd.SysProcAttr = &syscall.SysProcAttr{}
	require.NoError(t, r.Start(cmd))
	require.NoError(t, cmd.Wait())
	assert.Equal(t, []int{cmd.Process.Pid}, cgroupPIDs(filepath.Join(dir, "run-a")))

	require.NoError(t, write(r.cgroup, "memory.current", "2000000"))
	require.NoError(t, write(r.cgroup, "memory.stat", "file 0\n"))
	over := make(chan []int, 100)
	assert.Zero(t, r.WatchMemory(func(pids []int) { over <- pids }))
	assert.Equal(t, []int{cmd.Process.Pid}, <-over)

	require.NoError(t, write(r.cgroup, "memory.events", "oom_kill 1\n"))
	r.Close()
	assert.True(t, r.OOMKilled())
	assert.Equal(t, []string{r.cgroup}, m.leftovers, "it isn't empty, so a later run removes it")
}

func TestVacate(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "runwisp")
	require.NoError(t, os.Mkdir(dir, 0o755))
	require.NoError(t, write(base, "cgroup.procs", "12\n34\n"))
	require.NoError(t, vacate(base, dir))
	assert.NoDirExists(t, filepath.Join(dir, "daemon"), "the top of the real tree may keep its processes")

	require.NoError(t, write(base, "cgroup.type", "domain\n"))
	require.ErrorContains(t, vacate(base, dir), "keeps getting new processes")
	assert.Equal(t, []int{34}, cgroupPIDs(filepath.Join(dir, "daemon")), "the last one moved")

	require.NoError(t, write(base, "cgroup.procs", "0\n"))
	require.ErrorContains(t, vacate(base, dir), "outside this container")
	require.NoError(t, write(base, "cgroup.procs", ""))
	require.NoError(t, vacate(base, dir))
}
