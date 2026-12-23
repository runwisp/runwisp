// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"context"
	"sync"
	"time"
)

const (
	// freeLoginFailures wrong passwords cost nothing. Each further one doubles
	// the wait, from 2s up to maxLoginDelay, which holds a guesser to 960 tries a
	// day.
	freeLoginFailures = 5
	maxLoginDelay     = 90 * time.Second

	// loginFailureMemory is how long failures count after the last one. An
	// operator login forgets them at once.
	loginFailureMemory = 15 * time.Minute

	// maxChallengesPerMinute caps nonces per IP, so one client can't churn the
	// bounded nonce store.
	maxChallengesPerMinute = 60

	// maxConcurrentPasswordChecks caps checks across all clients. Each is a
	// 600k-round PBKDF2 (two with a viewer password), and the per-IP throttle
	// can't stop many addresses, such as an IPv6 /48, from keeping every core
	// busy. A login past the cap waits up to passwordCheckWait. Browsers that
	// signed in before have their own slot (knownDeviceChecks), so a flood never
	// keeps them out.
	maxConcurrentPasswordChecks = 2
	knownDeviceChecks           = 1
	passwordCheckWait           = 10 * time.Second

	// throttleSweepAt is the map size that triggers a sweep of forgotten IPs.
	throttleSweepAt = 1024
)

// loginThrottle slows password guessing per IP, or per device for a browser with a
// device cookie, so a guesser behind the same proxy can't slow that browser down.
// Only a wrong password counts: a bad nonce never tests one. Checks of one client
// run one at a time, so a burst can't start before its first failure is recorded.
type loginThrottle struct {
	now func() time.Time

	checks      chan struct{} // global password-check slots, see maxConcurrentPasswordChecks
	knownChecks chan struct{} // the same, reserved for known devices
	checkWait   time.Duration

	mu      sync.Mutex
	clients map[string]*loginState
}

type loginState struct {
	turn sync.Mutex // held for the length of one password check

	// Guarded by loginThrottle.mu.
	refs     int // requests holding or queued for turn
	failures int
	lastFail time.Time
}

type loginOutcome int

const (
	loginSucceeded     loginOutcome = iota // operator password: forgets the client's failures
	loginWrongPassword                     // counts as a failure
	loginUnchecked                         // bad nonce: the password was never tested
	loginViewer                            // viewer password: leaves the count alone, so it can't reset guesses at the operator one
)

func newLoginThrottle(now func() time.Time) *loginThrottle {
	return &loginThrottle{
		now:         now,
		checks:      make(chan struct{}, maxConcurrentPasswordChecks),
		knownChecks: make(chan struct{}, knownDeviceChecks),
		checkWait:   passwordCheckWait,
		clients:     map[string]*loginState{},
	}
}

// checkSlot waits for a global password-check slot, a reserved one for a
// knownDevice. The caller must call release; it is nil when no slot came free in
// time or ctx ended.
func (t *loginThrottle) checkSlot(ctx context.Context, knownDevice bool) (release func()) {
	slots := t.checks
	if knownDevice {
		slots = t.knownChecks
	}
	wait := time.NewTimer(t.checkWait)
	defer wait.Stop()
	select {
	case slots <- struct{}{}:
		return func() { <-slots }
	case <-wait.C:
	case <-ctx.Done():
	}
	return nil
}

// loginDelay is the wait after a client's failures-th wrong password.
func loginDelay(failures int) time.Duration {
	if failures < freeLoginFailures {
		return 0
	}
	if failures-freeLoginFailures >= 6 { // 2s<<6 already passes the cap
		return maxLoginDelay
	}
	return min(2*time.Second<<(failures-freeLoginFailures), maxLoginDelay)
}

// acquire waits for the client's turn (client is an IP or a device key). The
// caller must call done with the outcome. A nil done means the client must wait
// retryAfter first.
func (t *loginThrottle) acquire(client string) (done func(loginOutcome), retryAfter time.Duration) {
	t.mu.Lock()
	st := t.clients[client]
	if st == nil {
		if len(t.clients) >= throttleSweepAt {
			t.sweepLocked()
		}
		st = &loginState{}
		t.clients[client] = st
	}
	st.refs++
	t.mu.Unlock()

	st.turn.Lock()

	t.mu.Lock()
	now := t.now()
	if st.failures > 0 && now.Sub(st.lastFail) > loginFailureMemory {
		st.failures = 0
	}
	if wait := st.lastFail.Add(loginDelay(st.failures)).Sub(now); wait > 0 {
		t.releaseLocked(client, st)
		t.mu.Unlock()
		return nil, wait
	}
	t.mu.Unlock()

	return func(outcome loginOutcome) {
		t.mu.Lock()
		defer t.mu.Unlock()
		switch outcome {
		case loginSucceeded:
			st.failures = 0
		case loginWrongPassword:
			st.failures++
			st.lastFail = t.now()
		case loginUnchecked, loginViewer:
		}
		t.releaseLocked(client, st)
	}, 0
}

func (t *loginThrottle) releaseLocked(client string, st *loginState) {
	st.turn.Unlock()
	if st.refs--; st.refs == 0 && st.failures == 0 {
		delete(t.clients, client)
	}
}

// sweepLocked drops idle clients whose failures are forgotten.
// ponytail: O(n) scan once the map reaches throttleSweepAt; a guesser rotating
// through many /64s within loginFailureMemory still grows it, as httprate did.
func (t *loginThrottle) sweepLocked() {
	now := t.now()
	for client, st := range t.clients {
		if st.refs == 0 && now.Sub(st.lastFail) > loginFailureMemory {
			delete(t.clients, client)
		}
	}
}
