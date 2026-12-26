// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package apphost

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeApp is the app's end of a connection.
type fakeApp struct {
	t    *testing.T
	conn net.Conn
	dec  *json.Decoder
	enc  *json.Encoder
}

func connect(t *testing.T, h *Host) *fakeApp {
	t.Helper()
	return connectAs(t, h, "app", 0)
}

func connectAs(t *testing.T, h *Host, app string, pid int) *fakeApp {
	t.Helper()
	appSide, daemonSide := net.Pipe()
	go h.ServeConn(daemonSide, app, pid)
	t.Cleanup(func() { _ = appSide.Close() })
	return &fakeApp{t: t, conn: appSide, dec: json.NewDecoder(appSide), enc: json.NewEncoder(appSide)}
}

// startRun starts a run of digest and returns its process once the app got it.
func startRun(t *testing.T, h *Host, app *fakeApp, id string) *executor.Process {
	t.Helper()
	started := make(chan *executor.Process, 1)
	go func() {
		p, err := h.Start(context.Background(), &model.Task{Name: "digest"}, &model.Run{ID: id}, digest)
		assert.NoError(t, err)
		started <- p
	}()
	require.Equal(t, id, app.next().Run)
	return <-started
}

// syncBuffer is a bytes.Buffer safe to write from the daemon's goroutines
// while the test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func captureSlog(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

func (a *fakeApp) next() message {
	a.t.Helper()
	var m message
	require.NoError(a.t, a.dec.Decode(&m))
	return m
}

func (a *fakeApp) send(m message) {
	a.t.Helper()
	require.NoError(a.t, a.enc.Encode(m))
}

func (a *fakeApp) role() bool {
	a.t.Helper()
	m := a.next()
	require.Equal(a.t, "role", m.Type)
	require.NotNil(a.t, m.Active)
	return *m.Active
}

func code(c int) *int { return &c }

// output drains a process the way the executor does and returns what each
// stream carried and the exit code.
func output(t *testing.T, p *executor.Process) (stdout, stderr string, exit int) {
	t.Helper()
	errCh := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(p.Stderr)
		errCh <- string(b)
	}()
	out, err := io.ReadAll(p.Stdout)
	require.NoError(t, err)
	stderr = <-errCh
	exit, err = p.Wait()
	require.NoError(t, err)
	return string(out), stderr, exit
}

var digest = &model.SDKExecution{}

func TestRunRoundTrip(t *testing.T) {
	h := New()
	app := connect(t, h)
	require.True(t, app.role())

	task := &model.Task{
		Name:       "digest",
		Env:        map[string]string{"REGION": "eu", "TOKEN": "env"},
		Secrets:    map[string]string{"TOKEN": "secret"},
		Parameters: []model.TaskParam{{Key: "DRY_RUN", Kind: model.ParamEnv}},
	}
	run := &model.Run{ID: "r1", Params: map[string]string{"DRY_RUN": "1"}, InstanceIndex: 2}

	started := make(chan *executor.Process, 1)
	go func() {
		p, err := h.Start(context.Background(), task, run, digest)
		assert.NoError(t, err)
		started <- p
	}()

	m := app.next()
	assert.Equal(t, message{
		Type:   "run",
		Run:    "r1",
		Task:   "digest",
		Env:    map[string]string{"RUNWISP_INSTANCE_INDEX": "2", "REGION": "eu", "TOKEN": "secret", "DRY_RUN": "1"},
		Params: map[string]string{"DRY_RUN": "1"},
	}, m)
	p := <-started

	go func() {
		app.send(message{Type: "output", Run: "r1", Stream: "stdout", Line: "sent 3 emails"})
		app.send(message{Type: "output", Run: "r1", Stream: "stderr", Line: "1 bounced"})
		app.send(message{Type: "exit", Run: "r1", Code: code(3)})
	}()
	stdout, stderr, exit := output(t, p)
	assert.Equal(t, "sent 3 emails\n", stdout)
	assert.Equal(t, "1 bounced\n", stderr)
	assert.Equal(t, 3, exit)
}

func TestStopAsksTheApp(t *testing.T) {
	h := New()
	app := connect(t, h)
	app.role()

	ctx, cancel := context.WithCancel(context.Background())
	grace := time.Minute
	task := &model.Task{Name: "digest", GracefulStop: &grace}
	started := make(chan *executor.Process, 1)
	go func() {
		p, err := h.Start(ctx, task, &model.Run{ID: "r1"}, digest)
		assert.NoError(t, err)
		started <- p
	}()
	app.next()
	p := <-started

	cancel()
	assert.Equal(t, message{Type: "stop", Run: "r1"}, app.next())
	go app.send(message{Type: "exit", Run: "r1", Code: code(143)})
	_, _, exit := output(t, p)
	assert.Equal(t, 143, exit)
}

func TestStopGivesUpAfterGracefulStop(t *testing.T) {
	h := New()
	expired := make(chan time.Time)
	close(expired)
	h.after = func(time.Duration) <-chan time.Time { return expired }
	app := connect(t, h)
	app.role()

	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan *executor.Process, 1)
	go func() {
		p, err := h.Start(ctx, &model.Task{Name: "digest"}, &model.Run{ID: "r1"}, digest)
		assert.NoError(t, err)
		started <- p
	}()
	app.next()
	p := <-started

	cancel()
	got := make(chan []message, 1)
	go func() { got <- []message{app.next(), app.next()} }() // the stop the handler ignores, then the kill
	_, stderr, exit := output(t, p)
	assert.Contains(t, stderr, "did not stop within graceful_stop")
	assert.Equal(t, -1, exit)
	assert.Equal(t, []message{{Type: "stop", Run: "r1"}, {Type: "kill", Run: "r1"}}, <-got)
}

func TestForceKillTellsTheApp(t *testing.T) {
	h := New()
	app := connect(t, h)
	app.role()
	p := startRun(t, h, app, "r1")

	p.ForceKill()
	assert.Equal(t, message{Type: "kill", Run: "r1"}, app.next())
	_, _, exit := output(t, p)
	assert.Equal(t, -1, exit)
}

func TestAppSkippedRunEndsSkipped(t *testing.T) {
	h := New()
	app := connect(t, h)
	app.role()
	p := startRun(t, h, app, "r1")

	go app.send(message{Type: "exit", Run: "r1", Code: code(1), Reason: "skipped"})
	_, _, exit := output(t, p)
	assert.Equal(t, -1, exit)
	assert.Equal(t, model.ReasonSkipped, p.EndReason())
	assert.Empty(t, p.SkipReason(), "an app that doesn't say why")
}

func TestAppSkippedRunKeepsWhy(t *testing.T) {
	h := New()
	app := connect(t, h)
	app.role()
	p := startRun(t, h, app, "r1")

	go app.send(message{Type: "exit", Run: "r1", Code: code(1), Reason: "skipped", Why: "when(false)"})
	output(t, p)
	assert.Equal(t, "when(false)", p.SkipReason())
}

func TestAppExitReasonOtherThanSkippedIsIgnored(t *testing.T) {
	h := New()
	app := connect(t, h)
	app.role()
	p := startRun(t, h, app, "r1")

	go app.send(message{Type: "exit", Run: "r1", Code: code(1), Reason: "succeeded", Why: "not a skip"})
	_, _, exit := output(t, p)
	assert.Equal(t, 1, exit)
	assert.Equal(t, model.EndReason(""), p.EndReason())
	assert.Empty(t, p.SkipReason())
}

func TestDisconnectEndsRuns(t *testing.T) {
	h := New()
	app := connect(t, h)
	app.role()

	started := make(chan *executor.Process, 1)
	go func() {
		p, err := h.Start(context.Background(), &model.Task{Name: "digest"}, &model.Run{ID: "r1"}, digest)
		assert.NoError(t, err)
		started <- p
	}()
	app.next()
	p := <-started

	go func() { _ = app.conn.Close() }()
	_, stderr, exit := output(t, p)
	assert.Contains(t, stderr, "disconnected")
	assert.Equal(t, -1, exit)
	assert.Equal(t, model.ReasonCrashed, p.EndReason())
}

// A run that outlives a killed PHP worker holds its socket open, so the daemon
// sees no EOF. The app is gone all the same: it gets no more runs, the one in
// flight ends, and the next copy takes over.
func TestAppWhoseProcessIsGoneIsDropped(t *testing.T) {
	h := New()
	check := make(chan time.Time)
	h.after = func(d time.Duration) <-chan time.Time {
		if d == exitCheckInterval {
			return check
		}
		return nil // the handoff wait never ends
	}
	var gone atomic.Bool
	appSide, daemonSide := net.Pipe()
	t.Cleanup(func() { _ = appSide.Close() })
	s := newSession(daemonSide, "app", 0, h.writeTimeout)
	s.exited = gone.Load
	go h.serve(s)
	dead := &fakeApp{t: t, conn: appSide, dec: json.NewDecoder(appSide), enc: json.NewEncoder(appSide)}
	require.True(t, dead.role())
	inFlight := startRun(t, h, dead, "r1")

	gone.Store(true)
	started := make(chan *executor.Process, 1)
	go func() {
		p, err := h.Start(context.Background(), &model.Task{Name: "digest"}, &model.Run{ID: "r2"}, digest)
		assert.NoError(t, err)
		started <- p
	}()
	go func() { check <- time.Time{} }()

	_, stderr, _ := output(t, inFlight)
	assert.Contains(t, stderr, "disconnected")
	assert.Equal(t, model.ReasonCrashed, inFlight.EndReason())
	next := connect(t, h)
	require.True(t, next.role(), "not on standby behind the dead one")
	assert.Equal(t, "r2", next.next().Run)
	p := <-started
	go next.send(message{Type: "exit", Run: "r2", Code: code(0)})
	_, _, exit := output(t, p)
	assert.Equal(t, 0, exit)
}

func TestStandbyTakesOver(t *testing.T) {
	h := New()
	first := connect(t, h)
	require.True(t, first.role())
	second := connect(t, h)
	require.False(t, second.role())

	require.NoError(t, first.conn.Close())
	require.True(t, second.role())

	started := make(chan *executor.Process, 1)
	go func() {
		p, err := h.Start(context.Background(), &model.Task{Name: "digest"}, &model.Run{ID: "r1"}, digest)
		assert.NoError(t, err)
		started <- p
	}()
	assert.Equal(t, "r1", second.next().Run)
	p := <-started
	go second.send(message{Type: "exit", Run: "r1", Code: code(0)})
	_, _, exit := output(t, p)
	assert.Equal(t, 0, exit)
}

func TestRunWaitsForAnAppToConnect(t *testing.T) {
	h := New()
	started := make(chan *executor.Process, 1)
	go func() {
		p, err := h.Start(context.Background(), &model.Task{Name: "digest"}, &model.Run{ID: "r1"}, digest)
		assert.NoError(t, err)
		started <- p
	}()

	app := connect(t, h)
	app.role()
	assert.Equal(t, "r1", app.next().Run)
	p := <-started
	go app.send(message{Type: "exit", Run: "r1", Code: code(0)})
	output(t, p)
}

func TestNoAppMeansTheRunNeverStarted(t *testing.T) {
	h := New()
	expired := make(chan time.Time)
	close(expired)
	h.after = func(time.Duration) <-chan time.Time { return expired }

	_, err := h.Start(context.Background(), &model.Task{Name: "digest"}, &model.Run{ID: "r1"}, digest)
	require.ErrorIs(t, err, executor.ErrNoApp)
	require.ErrorContains(t, err, `no app is connected to run "digest"`)
}

// A run that fires after the last app left, while the daemon shuts down.
func TestNoAppWhileShuttingDownSaysSo(t *testing.T) {
	h := New()
	h.after = func(time.Duration) <-chan time.Time { return nil } // the handoff wait never ends
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := h.Start(ctx, &model.Task{Name: "digest"}, &model.Run{ID: "r1"}, digest)
	require.ErrorContains(t, err, `no app is connected to run "digest"`)
}

func TestCloseRefusesApps(t *testing.T) {
	h := New()
	h.Close()
	appSide, daemonSide := net.Pipe()
	h.ServeConn(daemonSide, "app", 0)
	_, err := appSide.Read(make([]byte, 1))
	assert.ErrorIs(t, err, io.EOF)
}

// A partial output message continues the line: the next one ends it.
func TestPartialOutputContinuesTheLine(t *testing.T) {
	h := New()
	app := connect(t, h)
	app.role()
	p := startRun(t, h, app, "r1")

	go func() {
		app.send(message{Type: "output", Run: "r1", Stream: "stdout", Line: "50%\r", Partial: true})
		app.send(message{Type: "output", Run: "r1", Stream: "stdout", Line: "100%"})
		app.send(message{Type: "exit", Run: "r1", Code: code(0)})
	}()
	stdout, _, _ := output(t, p)
	assert.Equal(t, "50%\r100%\n", stdout)
}

// A message over maxLine ends the connection, and says so at Warn: its runs
// fail, so the cause must not hide at Debug.
func TestOverlongMessageIsAWarning(t *testing.T) {
	logs := captureSlog(t)
	h := New()
	app := connect(t, h)
	app.role()
	p := startRun(t, h, app, "r1")

	go func() {
		line := `{"type":"output","run":"r1","stream":"stdout","line":"` + strings.Repeat("x", maxLine) + "\"}\n"
		_, _ = io.WriteString(app.conn, line) // fails once the daemon hangs up
	}()
	_, _, exit := output(t, p)
	assert.Equal(t, -1, exit)
	assert.Eventually(t, func() bool { // the stalled connection was closed, too
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.sessions) == 0
	}, time.Second, time.Millisecond)
	assert.Contains(t, logs.String(), "level=WARN")
	assert.Contains(t, logs.String(), "over the size limit")
}

// The active copy's pid reaches a standby, and standby copies don't keep the
// active one from being alone: they hold no runs.
func TestRoleSaysWhoIsActiveAndWhenAlone(t *testing.T) {
	h := New()
	first := connectAs(t, h, "app", 11)
	m := first.next()
	assert.Equal(t, message{Type: "role", Active: new(true), Alone: true}, m)

	second := connectAs(t, h, "app", 22)
	m = second.next()
	assert.Equal(t, message{Type: "role", Active: new(false), Pid: 11}, m)

	// A standby going away changes nothing for the active copy.
	require.NoError(t, second.conn.Close())
	require.NoError(t, first.conn.SetReadDeadline(time.Now().Add(50*time.Millisecond)))
	var none message
	assert.Error(t, first.dec.Decode(&none), "got %+v", none)
}

// TestAloneOnceTheLeavingCopyIsGone guards a stale daemon's restart with
// replicas (PM2 cluster): the copy that takes over hears it is alone once the
// copy that left finished its runs, even with standby copies still connected.
// Counting the standbys kept it from ever hearing, so the old daemon stayed.
func TestAloneOnceTheLeavingCopyIsGone(t *testing.T) {
	h := New()
	first := connectAs(t, h, "app", 11)
	require.True(t, first.role())
	second := connectAs(t, h, "app", 22)
	require.False(t, second.role())
	third := connectAs(t, h, "app", 33)
	require.False(t, third.role())
	p := startRun(t, h, first, "r1")

	first.send(message{Type: "leave"})
	require.False(t, first.role())
	// Not alone yet: the copy that left still has a run here.
	assert.Equal(t, message{Type: "role", Active: new(true)}, second.next())

	first.send(message{Type: "exit", Run: "r1", Code: code(0)})
	_, _, _ = output(t, p)
	require.NoError(t, first.conn.Close())
	require.NoError(t, second.conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	assert.Equal(t, message{Type: "alone"}, second.next())
}

// Two different apps on one daemon would swap configs: the second is refused.
func TestADifferentAppIsRefused(t *testing.T) {
	h := New()
	connectAs(t, h, "billing", 11).role()

	req := httptest.NewRequest(http.MethodGet, "/api/local/app?app=shop&pid=22", nil)
	req.Header.Set("Upgrade", Protocol)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), `another app ("billing", pid 11)`)
	assert.Contains(t, rec.Body.String(), "own data directory")
}

// An SDK that speaks another protocol version hears which one this daemon speaks.
func TestOtherProtocolVersionIsRefused(t *testing.T) {
	h := New()
	req := httptest.NewRequest(http.MethodGet, "/api/local/app", nil)
	req.Header.Set("Upgrade", "runwisp-app/2")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusUpgradeRequired, rec.Code)
	assert.Equal(t, "runwisp-app/1", rec.Header().Get("Upgrade"))
}

// The Upgrade header is a list: an SDK may offer several protocols.
func TestUpgradeAcceptsAListOfProtocols(t *testing.T) {
	for header, want := range map[string]bool{
		"runwisp-app/1":                 true,
		"RunWisp-App/1":                 true,
		"websocket, runwisp-app/1":      true,
		" runwisp-app/2 ,runwisp-app/1": true,
		"runwisp-app/2":                 false,
		"runwisp-app/10, websocket":     false,
		"":                              false,
	} {
		assert.Equal(t, want, upgradesTo(header, Protocol), header)
	}
}

// A message that is JSON but has a field of another type (a newer SDK, a bug)
// is skipped, not a reason to drop the connection and fail its runs.
func TestIllTypedMessageIsSkipped(t *testing.T) {
	logs := captureSlog(t)
	h := New()
	app := connect(t, h)
	app.role()
	p := startRun(t, h, app, "r1")

	go func() {
		for _, line := range []string{
			`{"type":"exit","run":"r1","code":"zero"}`,
			`{"type":"output","run":"r1","at":"not a time","line":"lost"}`,
			`{"type":"from-the-future","line":5}`,
		} {
			_, err := io.WriteString(app.conn, line+"\n")
			assert.NoError(t, err)
		}
		// Output blocks until output() below reads it.
		_ = app.enc.Encode(message{Type: "output", Run: "r1", Stream: "stdout", Line: "kept"})
		_ = app.enc.Encode(message{Type: "exit", Run: "r1", Code: code(0)})
	}()
	stdout, _, exit := output(t, p)
	assert.Equal(t, "kept\n", stdout)
	assert.Equal(t, 0, exit)
	assert.Contains(t, logs.String(), "can't read; skipping it")
}

// A line that isn't JSON at all means the stream is lost: the connection ends.
func TestMalformedMessageClosesTheConnection(t *testing.T) {
	h := New()
	app := connect(t, h)
	app.role()
	p := startRun(t, h, app, "r1")

	go func() { _, _ = io.WriteString(app.conn, "{not json\n") }()
	_, _, exit := output(t, p)
	assert.Equal(t, -1, exit)
}

// A firing on_overlap = "skip" dropped reaches the active app.
func TestSkippedRunReachesTheApp(t *testing.T) {
	bus := events.NewEventBus()
	h := New()
	h.ForwardSkippedFirings(bus)
	app := connect(t, h)
	app.role()

	at := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	skipped := model.ReasonSkipped
	failed := model.ReasonFailed
	bus.Publish(events.EventRunFailed, events.RunEvent{Run: &model.Run{TaskName: "other", EndReason: &failed}})
	bus.Publish(events.EventRunFailed, events.RunEvent{Run: &model.Run{TaskName: "digest", EndReason: &skipped, CreatedAt: at}})
	m := app.next()
	assert.Equal(t, "overlap", m.Type)
	assert.Equal(t, "digest", m.Task)
	require.NotNil(t, m.At)
	assert.True(t, at.Equal(*m.At))
}

// Missed firings are found at boot, before the app that started the daemon
// connects: they wait for it, and only the active copy hears them.
func TestMissedFiringsWaitForTheApp(t *testing.T) {
	bus := events.NewEventBus()
	h := New()
	h.ForwardSkippedFirings(bus)

	at := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	missed := model.ReasonMissed
	bus.Publish(events.EventRunFailed, events.RunEvent{Run: &model.Run{TaskName: "digest", EndReason: &missed, CreatedAt: at}})

	app := connect(t, h)
	require.NoError(t, app.conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	require.True(t, app.role())
	m := app.next()
	assert.Equal(t, "missed", m.Type)
	assert.Equal(t, "digest", m.Task)
	require.NotNil(t, m.At)
	assert.True(t, at.Equal(*m.At))

	// Delivered once: a second copy gets its role and nothing else.
	standby := connect(t, h)
	require.False(t, standby.role())
	bus.Publish(events.EventRunFailed, events.RunEvent{Run: &model.Run{TaskName: "digest", EndReason: &missed, CreatedAt: at}})
	assert.Equal(t, "missed", app.next().Type)
}

func TestHeldMissedFiringsAreBounded(t *testing.T) {
	bus := events.NewEventBus()
	h := New()
	h.ForwardSkippedFirings(bus)
	missed := model.ReasonMissed
	for range maxHeldMissed + 5 {
		bus.Publish(events.EventRunFailed, events.RunEvent{Run: &model.Run{TaskName: "digest", EndReason: &missed}})
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	assert.Len(t, h.missed, maxHeldMissed)
}

// A run the schedule started tells the app which firing it is; one started by
// hand doesn't.
func TestCronRunCarriesItsFiring(t *testing.T) {
	h := New()
	app := connect(t, h)
	require.True(t, app.role())
	tick := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	for _, run := range []*model.Run{
		{ID: "cron", TriggeredBy: model.TriggeredByCron, CreatedAt: tick},
		{ID: "ui", TriggeredBy: model.TriggeredByUI, CreatedAt: tick},
	} {
		go func() {
			_, err := h.Start(context.Background(), &model.Task{Name: "digest"}, run, digest)
			assert.NoError(t, err)
		}()
		m := app.next()
		require.Equal(t, run.ID, m.Run)
		if run.TriggeredBy == model.TriggeredByCron {
			require.NotNil(t, m.At)
			assert.True(t, tick.Equal(*m.At))
		} else {
			assert.Nil(t, m.At)
		}
		app.send(message{Type: "exit", Run: run.ID, Code: code(0)})
	}
}

// fakeServices records what the Host asks of the run manager.
type fakeServices struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeServices) record(call string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
	return nil
}

func (f *fakeServices) RestartServiceInstances(name string) error { return f.record("restart " + name) }
func (f *fakeServices) StopService(name string) error             { return f.record("stop " + name) }
func (f *fakeServices) StartService(name string) error            { return f.record("start " + name) }

func (f *fakeServices) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

var worker = &model.Task{Name: "worker", Kind: model.KindService}

// startService starts a run of the worker service on app.
func startService(t *testing.T, h *Host, app *fakeApp, id string) *executor.Process {
	t.Helper()
	started := make(chan *executor.Process, 1)
	go func() {
		p, err := h.Start(context.Background(), worker, &model.Run{ID: id}, digest)
		assert.NoError(t, err)
		started <- p
	}()
	require.Equal(t, id, app.next().Run)
	return <-started
}

// TestClosingStopsServicesBeforeTheirExit guards a graceful app shutdown
// against recording its services as failed: the daemon must stop them, so the
// executor classifies the exit the app then sends as a stop.
func TestClosingStopsServicesBeforeTheirExit(t *testing.T) {
	services := &fakeServices{}
	h := New()
	h.ControlServices(services)
	app := connect(t, h)
	require.True(t, app.role())
	p := startService(t, h, app, "r1")

	app.send(message{Type: "leave"})
	app.send(message{Type: "exit", Run: "r1", Code: code(143)})
	_, _, _ = output(t, p)
	assert.Equal(t, []string{"stop worker"}, services.recorded())

	// The next copy to connect runs them again.
	next := connect(t, h)
	require.True(t, next.role())
	assert.Eventually(t, func() bool { return len(services.recorded()) == 2 }, 5*time.Second, time.Millisecond)
	assert.Equal(t, []string{"stop worker", "start worker"}, services.recorded())
}

func TestClosingHandsServicesToTheNextCopy(t *testing.T) {
	services := &fakeServices{}
	h := New()
	h.ControlServices(services)
	first := connect(t, h)
	require.True(t, first.role())
	second := connect(t, h)
	require.False(t, second.role())
	p := startService(t, h, first, "r1")

	first.send(message{Type: "leave"})
	require.False(t, first.role())
	require.True(t, second.role())
	first.send(message{Type: "exit", Run: "r1", Code: code(143)})
	_, _, _ = output(t, p)
	assert.Equal(t, []string{"restart worker"}, services.recorded())
}

// lastRole waits for the first role message, then reads until the daemon goes
// quiet and returns whether the last role message made it active. The wait for
// the first one is long so a loaded CI runner can't read as "never told".
func (a *fakeApp) lastRole() bool {
	a.t.Helper()
	active := false
	wait := 5 * time.Second
	for {
		require.NoError(a.t, a.conn.SetReadDeadline(time.Now().Add(wait)))
		var m message
		if err := a.dec.Decode(&m); err != nil {
			return active
		}
		if m.Type == "role" {
			active = *m.Active
			wait = 250 * time.Millisecond
		}
	}
}

func TestRoleMessagesStayInOrderWhenACopyLeaves(t *testing.T) {
	for range 20 {
		h := New()
		a := connectAs(t, h, "app", 1)
		require.True(t, a.role())

		// B connects while A leaves: whichever the host sees first, B ends up
		// active, not told to stand by after being told to take over.
		var wg sync.WaitGroup
		var b *fakeApp
		wg.Add(2)
		go func() { defer wg.Done(); b = connectAs(t, h, "app", 2) }()
		go func() { defer wg.Done(); _ = a.conn.Close() }()
		wg.Wait()

		assert.True(t, b.lastRole())
		h.Close()
	}
}

// A role decided earlier but written later than a newer one must not reach the
// app: it would overwrite the newer role.
func TestStaleRoleIsDropped(t *testing.T) {
	appSide, daemonSide := net.Pipe()
	t.Cleanup(func() { _ = appSide.Close() })
	app := &fakeApp{t: t, conn: appSide, dec: json.NewDecoder(appSide), enc: json.NewEncoder(appSide)}
	s := newSession(daemonSide, "app", 1, time.Second)

	go func() {
		s.sendRole(2, true, false, 0)
		s.sendRole(1, false, false, 7) // decided before the one above
		s.sendRole(3, false, false, 8)
	}()
	assert.True(t, app.role())
	m := app.next()
	require.NotNil(t, m.Active)
	assert.False(t, *m.Active)
	assert.Equal(t, 8, m.Pid)
}

func TestStalledAppIsDisconnectedAndItsRunFails(t *testing.T) {
	h := New()
	h.writeTimeout = 50 * time.Millisecond
	app := connect(t, h)
	require.True(t, app.role())

	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan *executor.Process, 1)
	go func() {
		p, err := h.Start(ctx, &model.Task{Name: "digest"}, &model.Run{ID: "r1"}, digest)
		assert.NoError(t, err)
		started <- p
	}()
	require.Equal(t, "r1", app.next().Run)
	p := <-started

	// The app stays connected but reads nothing, so the stop can't be written.
	cancel()
	_, _, exit := output(t, p)
	assert.Equal(t, -1, exit)
	assert.Eventually(t, func() bool { // the stalled connection was closed, too
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.sessions) == 0
	}, time.Second, time.Millisecond)
}

func TestConfigRepliesComeBackInRequestOrder(t *testing.T) {
	h := New()
	src := config.NewDocumentSource("/srv/app/runwisp.toml", []byte(`{}`))
	var calls int
	h.AcceptConfig(src, func() (model.ReloadResult, error) {
		calls++
		// The first apply is the slowest, so a reply sent by a goroutine of
		// its own would come last.
		if calls == 1 {
			time.Sleep(50 * time.Millisecond)
		}
		return model.ReloadResult{Added: []string{fmt.Sprint("t", calls)}}, nil
	})
	app := connect(t, h)
	app.role()

	for range 3 {
		app.send(message{Type: "config", Doc: json.RawMessage(digestDoc)})
	}
	for _, want := range []string{"t1", "t2", "t3"} {
		m := app.next()
		require.Equal(t, "config_ok", m.Type, m.Error)
		assert.Equal(t, []string{want}, m.Result.Added)
	}
}
