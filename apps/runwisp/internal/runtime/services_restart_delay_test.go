// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"bytes"
	"log/slog"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// waitingService has one instance that ran and now waits out a one-minute restart
// delay.
func waitingService(t *testing.T) (*defaultTaskManager, func() int) {
	t.Helper()
	djm, exec, eb := newGatedManager(t)
	task := serviceTask("svc", 1)
	task.RestartDelay = new(time.Minute)
	djm.UpsertTask(task)
	done := watchCompletions(eb)
	require.NoError(t, djm.StartServiceInstances("svc", model.TriggeredByService))
	synctest.Wait()
	exec.ReleaseAll()
	done.waitFor(t, 1)
	synctest.Wait()
	require.Equal(t, 1, exec.Calls())
	return djm, exec.Calls
}

func TestRestartServiceInstances_CutsRestartDelayShort(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		djm, calls := waitingService(t)
		require.NoError(t, djm.RestartServiceInstances("svc"))
		synctest.Wait()
		assert.Equal(t, 2, calls(), "a manual restart never waits")
	})
}

// Every stop and start used to leave the pending restart behind as a second one.
func TestStartService_ReplacesPendingRestart(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	for name, secondRun := range map[string]time.Duration{"fails again": time.Millisecond, "stays up": time.Hour} {
		synctest.Test(t, func(t *testing.T) {
			exec := new(testutil.MockExecutor)
			djm := NewTaskManager(exec, events.NewEventBus(), time.Now).(*defaultTaskManager)
			defer djm.Shutdown()
			var calls atomic.Int64
			count := func(mock.Arguments) { calls.Add(1) }
			failed := &executor.ExecuteResult{ExitCode: 1}
			exec.On("Execute", mock.Anything, mock.Anything, mock.Anything).Run(count).Return(failed, time.Millisecond).Once()
			exec.On("Execute", mock.Anything, mock.Anything, mock.Anything).Run(count).Return(failed, secondRun)

			task := serviceTask("svc", 1)
			task.RestartDelay = new(time.Minute)
			djm.UpsertTask(task)
			require.NoError(t, djm.StartServiceInstances("svc", model.TriggeredByService))
			time.Sleep(30 * time.Second)
			require.NoError(t, djm.StopService("svc"))
			require.NoError(t, djm.StartService("svc"))
			time.Sleep(45 * time.Second)
			assert.EqualValues(t, 2, calls.Load(), "%s: the restart owed to the first run is void", name)
			if secondRun < time.Minute {
				time.Sleep(20 * time.Second)
				assert.EqualValues(t, 3, calls.Load(), "the second run gets its own restart, once")
			}
		})
	}
	assert.NotContains(t, logs.String(), "Restart failed")
}

func TestReload_RetriesFatalServiceOnlyWhenItsProcessChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		djm, exec, eb := newGatedManager(t)
		task := serviceTask("svc", 1)
		task.RestartAttempts = new(0)
		task.HealthyAfter = new(time.Minute)
		djm.UpsertTask(task)
		started := watchRuns(eb, events.EventRunStarted)
		require.NoError(t, djm.StartServiceInstances("svc", model.TriggeredByService))
		started.waitFor(t, 1)
		exec.ReleaseAll()
		synctest.Wait()
		snap, _ := djm.ServiceSnapshot("svc")
		require.Equal(t, model.ServiceFatal, snap.State)

		reworded := *task
		reworded.Description = "new words"
		djm.UpsertTask(&reworded)
		require.NoError(t, djm.RecycleServiceInstances("svc"))
		synctest.Wait()
		assert.Equal(t, 1, exec.Calls(), "the same command stays given up")

		fixed := reworded
		fixed.Run = "echo fixed"
		djm.UpsertTask(&fixed)
		require.NoError(t, djm.RecycleServiceInstances("svc"))
		synctest.Wait()
		assert.Equal(t, 2, exec.Calls(), "a new command is tried")
	})
}
