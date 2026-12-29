// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/limits"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/procstat"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// hog holds about 64 MB in a child of the shell until it is killed.
const hog = `head -c 64000000 /dev/zero | tail -c 64000000 | { sleep 20; cat; } >/dev/null`

func TestExecuteMemoryLimit(t *testing.T) {
	const limit = 32 << 20
	// Not t.TempDir: where /tmp is a tmpfs, a file there is memory.
	disk, err := os.MkdirTemp("/var/tmp", "runwisp-test")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(disk) })
	for manager, lim := range map[string]*limits.Manager{
		"best this machine can do": limits.New("test"),
		"watched by RunWisp":       limits.NewAt(t.TempDir(), "test"),
	} {
		for name, tc := range map[string]struct {
			run  string
			want model.EndReason
		}{
			"hog": {hog, model.ReasonOutOfMemory},
			// timeout(1) moves it to a process group of its own.
			"hog in timeout": {"timeout 20 sh -c '" + hog + "'\ntrue", model.ReasonOutOfMemory},
			// What the kernel can write out and drop is not held by the run.
			"big file": {"head -c 100000000 /dev/zero > " + filepath.Join(disk, "backup"), model.ReasonSuccess},
		} {
			t.Run(manager+"/"+name, func(t *testing.T) {
				if _, err := exec.LookPath("timeout"); err != nil && name == "hog in timeout" {
					t.Skip("no timeout(1), as on stock macOS")
				}
				bus := events.NewEventBus()
				logPath := captureLogPath(bus)
				e := New(Options{LogDir: t.TempDir(), EventBus: bus, HasLocalTasks: true,
					Sampler: procstat.New(), Limits: lim})
				run := &model.Run{ID: ulid.Make().String()}
				started := time.Now()
				result := e.Execute(t.Context(), &model.Task{Name: "t", Run: tc.run, MaxMemory: new(int64(limit))}, run)

				assert.Equal(t, tc.want, result.EndReason())
				assert.Less(t, time.Since(started), 15*time.Second)
				if tc.want != model.ReasonOutOfMemory {
					return
				}
				require.NotNil(t, result.PeakMemoryBytes)
				assert.GreaterOrEqual(t, *result.PeakMemoryBytes, int64(limit))
				log, err := os.ReadFile(logPath())
				require.NoError(t, err)
				assert.Contains(t, string(log), "Killed for using more than max_memory (32 MB).")
			})
		}
	}
}

// A timeout that came first stays the reason.
func TestMemoryLimitKeepsTimeout(t *testing.T) {
	e := New(Options{LogDir: t.TempDir(), EventBus: events.NewEventBus(), HasLocalTasks: true,
		Sampler: procstat.New(), Limits: limits.NewAt(t.TempDir(), "test")})
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	task := &model.Task{Name: "t", Run: "sleep 20", MaxMemory: new(int64(1 << 30))}
	assert.Equal(t, model.ReasonTimeout, e.Execute(ctx, task, &model.Run{ID: ulid.Make().String()}).EndReason())
}

func TestAgentMemoryLimit(t *testing.T) {
	task := &model.Task{MaxMemory: new(int64(32 << 20))}
	f := newAgentFixture(t, task, "read -r line\n"+hog)
	f.exec = New(Options{LogDir: f.logDir, EventBus: events.NewEventBus(),
		Sampler: procstat.New(), Limits: limits.NewAt(t.TempDir(), "test")})
	f.exec.SetAgentHooks(f.hooks)
	assert.Equal(t, model.ReasonOutOfMemory, f.execute(task).EndReason())
	assert.Contains(t, f.log(), "Killed for using more than max_memory (32 MB).")
}
