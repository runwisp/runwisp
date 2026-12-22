// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// makeRunWithLog creates a soft-deleted run and writes a fake log file at
// the path the purger will look up. Returns (runID, logPath).
func makeRunWithLog(t *testing.T, db storage.RunRepository, logDir string, deletedAt time.Time) (string, string) {
	t.Helper()
	run := &model.Run{
		ID:          ulid.Make().String(),
		TaskName:    "task1",
		Status:      model.PhaseEnded,
		EndReason:   model.EndReasonPtr(model.ReasonSuccess),
		TriggeredBy: model.TriggeredByAPI,
		CreatedAt:   time.Now(),
	}
	require.NoError(t, db.CreateRun(context.Background(), run))

	logPath := logutil.ResolveRunLogPath(logDir, run.TaskName, run.ID, run.CreatedAt)
	require.NoError(t, os.MkdirAll(filepath.Dir(logPath), 0o755))
	require.NoError(t, os.WriteFile(logPath, []byte("hello\n"), 0o644))

	_, err := db.SoftDeleteRuns(context.Background(), model.RunSelector{IDs: []string{run.ID}}, deletedAt)
	require.NoError(t, err)
	return run.ID, logPath
}

func TestSoftDeletePurger_DrainOnBoot(t *testing.T) {
	logDir := t.TempDir()
	db, err := storage.New(":memory:")
	require.NoError(t, err)
	defer db.Close()

	runID, logPath := makeRunWithLog(t, db, logDir, time.Now())

	p := NewSoftDeletePurger(db, logDir, events.NewEventBus())
	p.purge(context.Background(), 0) // simulate boot drain — TTL 0 ⇒ everything goes.

	// Row is hard-deleted.
	_, err = db.GetRun(context.Background(), runID)
	assert.ErrorIs(t, err, storage.ErrNotFound)

	// Log file is gone.
	_, err = os.Stat(logPath)
	assert.True(t, os.IsNotExist(err))
}

func TestSoftDeletePurger_KeepsRunsInsideTTL(t *testing.T) {
	logDir := t.TempDir()
	db, err := storage.New(":memory:")
	require.NoError(t, err)
	defer db.Close()

	runID, logPath := makeRunWithLog(t, db, logDir, time.Now())

	p := NewSoftDeletePurger(db, logDir, events.NewEventBus())
	p.purge(context.Background(), time.Hour) // TTL way bigger than how long the run has been deleted.

	// Row should still be present (restorable).
	restored, err := db.RestoreRuns(context.Background(), model.RunSelector{IDs: []string{runID}})
	require.NoError(t, err)
	require.Len(t, restored, 1)

	// Log file is still there.
	_, err = os.Stat(logPath)
	require.NoError(t, err)
}

func TestSoftDeletePurger_StartAndStop(t *testing.T) {
	logDir := t.TempDir()
	db, err := storage.New(":memory:")
	require.NoError(t, err)
	defer db.Close()

	// Pre-seed a soft-deleted run with an old deleted_at so the boot drain
	// reclaims it immediately on Start.
	runID, logPath := makeRunWithLog(t, db, logDir, time.Now().Add(-time.Hour))

	p := NewSoftDeletePurger(db, logDir, events.NewEventBus())
	p.Start()
	t.Cleanup(p.Stop)

	// Boot drain ran synchronously inside Start, so the row should already be gone.
	_, err = db.GetRun(t.Context(), runID)
	assert.ErrorIs(t, err, storage.ErrNotFound)
	_, err = os.Stat(logPath)
	assert.True(t, os.IsNotExist(err))

	// Calling Stop twice (or after a no-Start construct) must be safe.
	p.Stop()

	other := NewSoftDeletePurger(db, logDir, events.NewEventBus())
	assert.NotPanics(t, func() { other.Stop() })
}

func TestSoftDeletePurger_RemovesExpiredButKeepsFresh(t *testing.T) {
	logDir := t.TempDir()
	db, err := storage.New(":memory:")
	require.NoError(t, err)
	defer db.Close()

	oldID, oldLog := makeRunWithLog(t, db, logDir, time.Now().Add(-time.Hour))
	freshID, freshLog := makeRunWithLog(t, db, logDir, time.Now())

	p := NewSoftDeletePurger(db, logDir, events.NewEventBus())
	p.purge(context.Background(), time.Minute) // old run is past it; fresh is well inside.

	_, err = db.GetRun(context.Background(), oldID)
	assert.ErrorIs(t, err, storage.ErrNotFound)
	_, err = os.Stat(oldLog)
	assert.True(t, os.IsNotExist(err))

	// Fresh remains in deleted state, restorable.
	restored, err := db.RestoreRuns(context.Background(), model.RunSelector{IDs: []string{freshID}})
	require.NoError(t, err)
	require.Len(t, restored, 1)
	_, err = os.Stat(freshLog)
	require.NoError(t, err)
}

func TestPurgeRetriesFailedRowDeletion(t *testing.T) {
	logDir := t.TempDir()
	realDB, err := storage.New(":memory:")
	require.NoError(t, err)
	defer realDB.Close()

	runID, logPath := makeRunWithLog(t, realDB, logDir, time.Now().Add(-time.Hour))
	repo := &failingDeleteRepo{RunRepository: realDB, deleteErr: errors.New("delete boom")}
	p := NewSoftDeletePurger(repo, logDir, events.NewEventBus())
	p.purge(t.Context(), time.Minute)

	assert.NoFileExists(t, logPath)
	restored, err := realDB.RestoreRuns(t.Context(), model.RunSelector{IDs: []string{runID}})
	require.NoError(t, err)
	require.Empty(t, restored)
	claimed, err := realDB.ClaimExpiredSoftDeletes(t.Context(), time.Minute)
	require.NoError(t, err)
	require.Len(t, claimed, 1)
	assert.Equal(t, runID, claimed[0].ID)

	repo.deleteErr = nil
	p.purge(t.Context(), time.Minute)
	claimed, err = realDB.ClaimExpiredSoftDeletes(t.Context(), time.Minute)
	require.NoError(t, err)
	assert.Empty(t, claimed)
}

type beforePurgeClaimRepo struct {
	storage.RunRepository
	beforeClaim func()
}

func (r beforePurgeClaimRepo) ClaimExpiredSoftDeletes(ctx context.Context, ttl time.Duration) ([]storage.RunRef, error) {
	r.beforeClaim()
	return r.RunRepository.ClaimExpiredSoftDeletes(ctx, ttl)
}

func TestRestoreWinsBeforePurgeClaim(t *testing.T) {
	db, err := storage.New(":memory:")
	require.NoError(t, err)
	defer db.Close()
	logDir := t.TempDir()
	runID, logPath := makeRunWithLog(t, db, logDir, time.Now().Add(-time.Hour))
	repo := beforePurgeClaimRepo{RunRepository: db, beforeClaim: func() {
		restored, err := db.RestoreRuns(t.Context(), model.RunSelector{IDs: []string{runID}})
		require.NoError(t, err)
		require.Len(t, restored, 1)
	}}

	NewSoftDeletePurger(repo, logDir, events.NewEventBus()).purge(t.Context(), time.Minute)

	_, err = db.GetRun(t.Context(), runID)
	require.NoError(t, err)
	assert.FileExists(t, logPath)
}

// sweepRecorder stands in for the store: it counts sweeps and hands out pending
// runs once their undo window is over, until DeleteRunsByIDs accepts them.
type sweepRecorder struct {
	storage.RunRepository
	mu        sync.Mutex
	sweeps    int
	pending   []storage.RunRef
	deletedAt time.Time
	deleteErr error
}

func (r *sweepRecorder) ClaimExpiredSoftDeletes(_ context.Context, ttl time.Duration) ([]storage.RunRef, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sweeps++
	if time.Since(r.deletedAt) < ttl {
		return nil, nil
	}
	return r.pending, nil
}

func (r *sweepRecorder) DeleteRunsByIDs(context.Context, []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.deleteErr == nil {
		r.pending = nil
	}
	return r.deleteErr
}

func TestSoftDeletePurger_SleepsWhenIdleAndWakesOnDelete(t *testing.T) {
	logDir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		repo := &sweepRecorder{}
		bus := events.NewEventBus()
		p := NewSoftDeletePurger(repo, logDir, bus)
		p.Start()
		defer p.Stop()
		elapse := func(d time.Duration) {
			time.Sleep(d)
			synctest.Wait()
		}

		elapse(time.Minute)
		settled := repo.sweeps
		elapse(30 * time.Minute)
		assert.Equal(t, settled, repo.sweeps, "an idle purger must leave the database alone")

		repo.mu.Lock()
		repo.pending = []storage.RunRef{{ID: "run1", TaskName: "task1", CreatedAt: time.Now()}}
		repo.deletedAt = time.Now()
		repo.deleteErr = errors.New("disk busy")
		repo.mu.Unlock()
		bus.Publish(events.EventRunDeleted, events.RunDeletedEvent{RunID: "run1", TaskName: "task1"})
		elapse(SoftDeleteTTL - time.Second)
		assert.Len(t, repo.pending, 1, "the undo window must hold")

		elapse(time.Minute)
		assert.Len(t, repo.pending, 1)
		repo.mu.Lock()
		repo.deleteErr = nil
		repo.mu.Unlock()
		elapse(softDeletePurgeInterval)
		assert.Empty(t, repo.pending, "a failed purge must be retried, not left for the idle sweep")

		elapse(time.Minute)
		settled = repo.sweeps
		elapse(30 * time.Minute)
		assert.Equal(t, settled, repo.sweeps, "the purger must go back to sleep")
	})
}
