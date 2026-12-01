// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"testing"

	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// Overlap skips of one task share the streak of the first of them, so the
// list can show them as one entry.
func TestOverlapSkipsShareAStreak(t *testing.T) {
	jm, exec, _ := newGatedManager(t)
	jm.UpsertTask(testTask("task1", model.PolicySkip, 1))

	running, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByCron})
	require.NoError(t, err)
	exec.WaitStarted(t)

	var skips []*model.Run
	for range 3 {
		run, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByCron})
		require.ErrorIs(t, err, ErrOverlapSkipped)
		skips = append(skips, run)
	}
	for _, s := range skips {
		require.NotNil(t, s.StreakID)
		assert.Equal(t, skips[0].ID, *s.StreakID)
	}
	assert.Nil(t, running.StreakID, "a real run has no streak")
}

// An SDK skip continues the streak of the skip before it; a run that
// executes ends it, and a skip the task counts as a failure is a real run.
func TestSDKSkipStreaks(t *testing.T) {
	jm, exec, eb := newTestManager(t)
	task := testTask("task1", model.PolicySkip, 1)
	jm.UpsertTask(task)

	skip := &executor.ExecuteResult{ExitCode: -1, KillReason: model.ReasonSkipped, SkipReason: "outside between('09:00', '17:00')"}
	exec.On("Execute", mock.Anything, mock.Anything, mock.Anything).Return(skip).Twice()
	exec.On("Execute", mock.Anything, mock.Anything, mock.Anything).Return(&executor.ExecuteResult{ExitCode: 0}).Once()
	exec.On("Execute", mock.Anything, mock.Anything, mock.Anything).Return(skip)

	done := watchCompletions(eb)
	for i := range 4 {
		_, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByCron})
		require.NoError(t, err)
		done.waitFor(t, i+1)
	}
	runs := done.snapshot()
	require.NotNil(t, runs[0].StreakID)
	assert.Equal(t, runs[0].ID, *runs[0].StreakID)
	assert.Equal(t, runs[0].StreakID, runs[1].StreakID)
	require.NotNil(t, runs[1].SkipReason)
	assert.Equal(t, "outside between('09:00', '17:00')", *runs[1].SkipReason)
	assert.Nil(t, runs[2].StreakID, "the run that executed")
	require.NotNil(t, runs[3].StreakID)
	assert.Equal(t, runs[3].ID, *runs[3].StreakID, "a run that executed starts a new streak")

	// The task now counts a skip as a failure: that skip is a real run.
	_, err := jm.MutateTask("task1", func(t *model.Task) error {
		t.Failures.Reasons = map[model.EndReason]struct{}{model.ReasonSkipped: {}}
		return nil
	})
	require.NoError(t, err)
	_, err = jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByCron})
	require.NoError(t, err)
	done.waitFor(t, 5)
	failed := done.snapshot()[4]
	assert.True(t, failed.IsFailure)
	assert.Nil(t, failed.StreakID)
}

// DST skips form streaks too; a missed run between them breaks the streak.
func TestPhantomSkipStreaks(t *testing.T) {
	jm, _, eb := newTestManager(t)
	jm.UpsertTask(testTask("task1", model.PolicySkip, 1))
	failed := watchRuns(eb, events.EventRunFailed)

	require.NoError(t, jm.RecordSkippedFiring("task1", model.ReasonDSTSkipped, model.TriggeredByCron))
	require.NoError(t, jm.RecordSkippedFiring("task1", model.ReasonDSTSkipped, model.TriggeredByCron))
	require.NoError(t, jm.RecordMissedRun("task1", jm.clock(), "missed"))
	require.NoError(t, jm.RecordSkippedFiring("task1", model.ReasonDSTSkipped, model.TriggeredByCron))
	failed.waitFor(t, 4)

	runs := failed.snapshot()
	require.NotNil(t, runs[0].StreakID)
	assert.Equal(t, runs[0].StreakID, runs[1].StreakID)
	assert.Nil(t, runs[2].StreakID)
	require.NotNil(t, runs[3].StreakID)
	assert.Equal(t, runs[3].ID, *runs[3].StreakID)
}
