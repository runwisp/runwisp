// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestMemoryReclaimer_RunsReclaimAndShrinkOnTick(t *testing.T) {
	var reclaims, shrinks atomic.Int64
	r := NewMemoryReclaimer(func(context.Context) error {
		shrinks.Add(1)
		return nil
	})
	r.reclaim = func() { reclaims.Add(1) }
	r.interval = time.Millisecond

	r.Start()
	defer r.Stop()

	deadline := time.After(2 * time.Second)
	for reclaims.Load() == 0 || shrinks.Load() == 0 {
		select {
		case <-deadline:
			t.Fatalf("reclaimer did not fire: reclaims=%d shrinks=%d", reclaims.Load(), shrinks.Load())
		case <-time.After(time.Millisecond):
		}
	}
}

func TestMemoryReclaimer_FirstReclaimDoesNotWaitForInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var reclaims atomic.Int64
		r := NewMemoryReclaimer(nil)
		r.reclaim = func() { reclaims.Add(1) }
		r.interval = time.Hour
		r.Start()
		defer r.Stop()

		time.Sleep(firstMemReclaimDelay)
		synctest.Wait()
		if got := reclaims.Load(); got != 1 {
			t.Fatalf("want 1 reclaim after the first delay, got %d", got)
		}
	})
}

func TestMemoryReclaimer_StopEndsLoop(t *testing.T) {
	var reclaims atomic.Int64
	r := NewMemoryReclaimer(nil) // nil shrink hook must be tolerated
	r.reclaim = func() { reclaims.Add(1) }
	r.interval = time.Millisecond

	r.Start()
	// Let it tick a few times.
	for reclaims.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	r.Stop()

	// Stop only cancels the context; the loop goroutine may still be mid-tick
	// under load. Let it observe the cancel before measuring.
	time.Sleep(50 * time.Millisecond)
	settled := reclaims.Load()
	time.Sleep(20 * time.Millisecond)
	if grew := reclaims.Load() - settled; grew > 0 {
		t.Fatalf("reclaimer kept firing after Stop: %d extra ticks", grew)
	}
}

func TestResolveReclaimInterval(t *testing.T) {
	t.Run("default when unset", func(t *testing.T) {
		t.Setenv(memReclaimIntervalEnv, "")
		// t.Setenv with "" still sets the key; treat empty as parse failure →
		// default. Verify the unset path via a valid override below instead.
		if got := resolveReclaimInterval(); got != defaultMemReclaimInterval {
			t.Fatalf("want default %v, got %v", defaultMemReclaimInterval, got)
		}
	})
	t.Run("valid override", func(t *testing.T) {
		t.Setenv(memReclaimIntervalEnv, "30s")
		if got := resolveReclaimInterval(); got != 30*time.Second {
			t.Fatalf("want 30s, got %v", got)
		}
	})
	t.Run("invalid falls back to default", func(t *testing.T) {
		t.Setenv(memReclaimIntervalEnv, "not-a-duration")
		if got := resolveReclaimInterval(); got != defaultMemReclaimInterval {
			t.Fatalf("want default %v, got %v", defaultMemReclaimInterval, got)
		}
	})
}
