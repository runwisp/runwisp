// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package apphost serves the apps connected over the daemon's local socket. An
// app runs `sdk` units in its own process and streams output and exit code back;
// the executor records them like any other run. Of several copies of one app the
// first is active and serves every unit; the next takes over when it leaves.
package apphost

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime"
)

// Protocol is the Upgrade token an app sends. It alone versions the protocol,
// which is private to the SDKs. Any other token gets a 426, so an SDK and a
// binary that don't match fail on connect, not mid-run.
const Protocol = "runwisp-app/1"

// defaultHandoff is how long a run waits for an app: one that spawned the daemon
// connects right after boot, and a standby takes over within about a second.
const defaultHandoff = 10 * time.Second

// defaultWriteTimeout bounds one write to an app. An app that stops reading
// would otherwise block the run manager; past this its connection is closed and
// its runs end as crashed.
const defaultWriteTimeout = 10 * time.Second

// ReloadTimeout is how long RequestConfig waits for the app, whose SDK boots a
// new process to read the config. It must stay under apiclient.RequestTimeout,
// or `runwisp reload` times out before it hears the outcome.
const ReloadTimeout = 25 * time.Second

// maxQueuedNotices bounds the overlap and missed messages queued for a slow app;
// the rest are dropped.
const maxQueuedNotices = 64

// maxHeldMissed bounds the missed messages held until an app connects.
const maxHeldMissed = 100

// maxLine bounds one NDJSON message, and so the longest output line in one piece.
const maxLine = 16 << 20

// message is one NDJSON line on an app connection, in either direction. JSON that
// doesn't fit this shape is skipped, so either side can be newer.
//
// Daemon to app: role {active, alone, pid} (pid: the active copy's, sent to a
// standby), alone (this active copy became alone, see aloneLocked), run {run,
// task, env, params, at} (at: the firing, for a scheduled run), stop {run}, kill
// {run} (it outlived graceful_stop), overlap {task, at} (a firing on_overlap =
// "skip" dropped), missed {task, at} (firings missed while the daemon was down,
// at the latest), config_ok {result}, config_error {error, restart}, reload
// {reload} (send your config as your code defines it now).
// App to daemon: output {run, stream, line, partial} (partial: no newline after
// line), exit {run, code, reason, why} (reason "skipped" records exit code -1),
// config {doc, reload} (reload: the id of the reload it answers, if any),
// reload_error {reload, error} (it could not read its config), leave (it shuts
// down for good, not restarting).
type message struct {
	Type    string              `json:"type"`
	Active  *bool               `json:"active,omitempty"`
	Alone   bool                `json:"alone,omitempty"`
	Pid     int                 `json:"pid,omitempty"`
	Run     string              `json:"run,omitempty"`
	Task    string              `json:"task,omitempty"`
	At      *time.Time          `json:"at,omitempty"`
	Env     map[string]string   `json:"env,omitempty"`
	Params  map[string]string   `json:"params,omitempty"`
	Stream  string              `json:"stream,omitempty"`
	Line    string              `json:"line,omitempty"`
	Partial bool                `json:"partial,omitempty"`
	Code    *int                `json:"code,omitempty"`
	Reason  string              `json:"reason,omitempty"`
	Why     string              `json:"why,omitempty"`
	Doc     json.RawMessage     `json:"doc,omitempty"`
	Result  *model.ReloadResult `json:"result,omitempty"`
	Error   string              `json:"error,omitempty"`
	Restart bool                `json:"restart,omitempty"`
	Reload  string              `json:"reload,omitempty"`
}

type Host struct {
	after        func(time.Duration) <-chan time.Time
	writeTimeout time.Duration
	reloads      atomic.Uint64

	// Set by AcceptConfig when an app supplies the config; nil otherwise.
	config *config.DocumentSource
	reload func() (model.ReloadResult, error)
	// configMu makes "is the sender active" and applying its document one step,
	// so a copy that handed over can't have its document land after the next's.
	configMu sync.Mutex

	unsubscribe func()

	// services is set by ControlServices; nil leaves an app's services alone.
	services Services
	// servicesMu makes stopping a leaving copy's services and starting them for
	// the next copy one step each, so a copy connecting meanwhile can't miss them.
	servicesMu sync.Mutex
	// parked are the services stopped when the last copy left, for the next one
	// to start.
	parked []string

	mu       sync.Mutex
	sessions []*session // in connection order; sessions[0] is active
	// leaving are apps shutting down that are still connected while their runs
	// finish. They count as connected, so ExitWhenIdle doesn't stop those runs.
	leaving []*session
	changed chan struct{}
	closed  bool
	// roleSeq numbers role and alone messages as they are decided, under mu, so
	// sendOrdered can drop a stale one.
	roleSeq uint64
	// quit is set once the last app said it is shutting down and disconnected, so
	// an idle daemon need not wait for it to come back.
	quit bool
	// missed holds missed messages until an app becomes active.
	missed []message
}

// AcceptConfig lets the active app replace the daemon's config: each document is
// set on src and applied by reload, all or nothing like `runwisp reload`. Call
// it before the first app connects.
func (h *Host) AcceptConfig(src *config.DocumentSource, reload func() (model.ReloadResult, error)) {
	h.config = src
	h.reload = reload
}

// Services is what a Host needs of the run manager to move an app's services off
// a copy that is shutting down.
type Services interface {
	RestartServiceInstances(name string) error
	StopService(name string) error
	StartService(name string) error
}

// ControlServices lets the Host stop a leaving copy's services, so their runs
// end as stopped, not failed. Call it before the first app connects.
func (h *Host) ControlServices(services Services) {
	h.services = services
}

// ForwardSkippedFirings tells the active app about firings of its tasks that
// never ran: dropped by on_overlap = "skip", or missed while the daemon was
// down. Missed ones are found before an app connects, so they wait for it.
func (h *Host) ForwardSkippedFirings(bus *events.Bus) {
	h.unsubscribe = bus.Subscribe(events.EventRunFailed, func(e events.Event) {
		re, ok := e.Data.(events.RunEvent)
		if !ok || re.Run == nil || re.Run.EndReason == nil {
			return
		}
		at := re.Run.CreatedAt
		m := message{Task: re.Run.TaskName, At: &at}
		switch *re.Run.EndReason {
		case model.ReasonSkipped:
			m.Type = "overlap"
		case model.ReasonMissed:
			m.Type = "missed"
		default:
			return
		}
		h.mu.Lock()
		var active *session
		if len(h.sessions) > 0 {
			active = h.sessions[0]
		} else if m.Type == "missed" {
			h.missed = append(h.missed, m)
			if len(h.missed) > maxHeldMissed {
				h.missed = h.missed[1:]
			}
		}
		h.mu.Unlock()
		if active == nil {
			return
		}
		// Queued: a slow app must not stall the scheduler, and needs these in order.
		select {
		case active.notices <- m:
		default:
			slog.Debug("Dropped a firing that didn't run: the app is too slow")
		}
	})
}

// ExitWhenIdle calls exit once no app was connected for idle, counting from now,
// or right away when the last app said it is shutting down.
func (h *Host) ExitWhenIdle(idle time.Duration, exit func()) {
	go func() {
		for {
			h.mu.Lock()
			connected, changed, closed, quit := len(h.sessions)+len(h.leaving), h.changed, h.closed, h.quit
			h.mu.Unlock()
			if closed {
				return
			}
			if connected == 0 && quit {
				exit()
				return
			}
			if h.waitIdle(idle, connected == 0, changed) {
				exit()
				return
			}
		}
	}()
}

// waitIdle blocks until the app set changes or the idle window runs out. It
// reports whether the daemon should exit.
func (h *Host) waitIdle(idle time.Duration, noApps bool, changed <-chan struct{}) bool {
	var idleC <-chan time.Time // nil, never fires, while an app is connected
	if noApps {
		idleC = h.after(idle)
	}
	select {
	case <-changed:
		return false
	case <-idleC:
		// An app may have connected just as the window ran out; look again.
		return h.idle()
	}
}

func (h *Host) idle() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.sessions)+len(h.leaving) == 0
}

func New() *Host {
	return &Host{after: time.After, writeTimeout: defaultWriteTimeout, changed: make(chan struct{})}
}

// ServeHTTP upgrades a request to an app connection and serves it until either
// side closes. It does no access check: mount it on the local socket only.
//
// The query holds the app's name (?app=) and pid (?pid=). A different app is
// refused while one is connected, so two apps on one data directory fail loudly
// instead of swapping configs.
func (h *Host) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !upgradesTo(r.Header.Get("Upgrade"), Protocol) {
		w.Header().Set("Upgrade", Protocol)
		http.Error(w, "expected Upgrade: "+Protocol, http.StatusUpgradeRequired)
		return
	}
	app := r.URL.Query().Get("app")
	pid, _ := strconv.Atoi(r.URL.Query().Get("pid"))
	h.mu.Lock()
	other := h.otherAppLocked(app)
	h.mu.Unlock()
	if other != nil {
		http.Error(w, other.error(), http.StatusConflict)
		return
	}
	conn, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		http.Error(w, "connection can't be upgraded", http.StatusInternalServerError)
		return
	}
	// The server's request timeouts must not end this long-lived connection.
	_ = conn.SetDeadline(time.Time{})
	if _, err := buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: " + Protocol + "\r\nConnection: Upgrade\r\n\r\n"); err != nil {
		_ = conn.Close()
		return
	}
	if err := buf.Flush(); err != nil {
		_ = conn.Close()
		return
	}
	s := newSession(hijacked{conn, buf.Reader}, app, pid, h.writeTimeout)
	s.exited = exitCheck(conn)
	h.serve(s)
}

func upgradesTo(header, protocol string) bool {
	for offered := range strings.SplitSeq(header, ",") {
		if strings.EqualFold(strings.TrimSpace(offered), protocol) {
			return true
		}
	}
	return false
}

// hijacked reads through the buffer the HTTP server may already have filled.
type hijacked struct {
	net.Conn
	r io.Reader
}

func (c hijacked) Read(p []byte) (int, error) { return c.r.Read(p) }

// ServeConn serves one connection of app until it closes. Runs still going then
// end as crashed.
func (h *Host) ServeConn(conn io.ReadWriteCloser, app string, pid int) {
	h.serve(newSession(conn, app, pid, h.writeTimeout))
}

func (h *Host) serve(s *session) {
	if !h.add(s) {
		_ = s.conn.Close()
		return
	}
	defer h.remove(s)
	defer close(s.done)
	go s.sendNotices()
	if s.exited != nil {
		go h.closeOnExit(s)
	}

	// Configs apply in the order they arrive and are answered in that order:
	// each waits for the one before it. ponytail: unbounded chain, but an app
	// sends a document per config change and waits on each answer.
	configsDone := closedChan

	scanner := bufio.NewScanner(s.conn)
	scanner.Buffer(make([]byte, 0, 64<<10), maxLine)
	for scanner.Scan() {
		var m message
		if err := json.Unmarshal(scanner.Bytes(), &m); err != nil {
			if !json.Valid(scanner.Bytes()) {
				slog.Warn("App sent a malformed message; closing its connection", "err", err)
				return
			}
			slog.Warn("App sent a message this daemon can't read; skipping it", "err", err)
			continue
		}
		switch m.Type {
		case "config":
			// Off the read loop: a reload may stop a run and wait for the exit that this
			// loop has to read.
			prev, done := configsDone, make(chan struct{})
			configsDone = done
			go func() {
				defer close(done)
				<-prev
				h.applyConfig(s, m.Doc, m.Reload)
			}()
		case "reload_error":
			s.answerReload(m.Reload, model.ReloadResult{}, fmt.Errorf("the app could not read its config:\n%s", m.Error))
		case "leave":
			h.leave(s)
		default:
			s.handle(m)
		}
	}
	switch err := scanner.Err(); {
	case err == nil, errors.Is(err, io.ErrClosedPipe), errors.Is(err, net.ErrClosed):
	case errors.Is(err, bufio.ErrTooLong):
		slog.Warn("App sent a message over the size limit; closing its connection, which ends its runs", "limit_bytes", maxLine)
	default:
		slog.Warn("App connection failed; its runs end", "err", err)
	}
}

var closedChan = func() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}()

// Close disconnects every app and refuses new ones. Runs in flight end as crashed.
func (h *Host) Close() {
	if h.unsubscribe != nil {
		h.unsubscribe()
	}
	h.mu.Lock()
	h.closed = true
	sessions := slices.Concat(h.sessions, h.leaving)
	h.broadcastLocked()
	h.mu.Unlock()
	for _, s := range sessions {
		_ = s.conn.Close()
	}
}

func (h *Host) otherAppLocked(app string) *session {
	for _, s := range slices.Concat(h.sessions, h.leaving) {
		if s.app != app {
			return s
		}
	}
	return nil
}

func (h *Host) add(s *session) bool {
	// Held until the role is written: once s is in h.sessions a waiting run may
	// pick it, and its run message must not overtake the role.
	s.wmu.Lock()
	unlock := sync.OnceFunc(s.wmu.Unlock)
	defer unlock()
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return false
	}
	// Checked again under the lock; ServeHTTP's check was a separate step.
	if other := h.otherAppLocked(s.app); other != nil {
		h.mu.Unlock()
		slog.Warn("Refused an app connection", "err", other.error())
		return false
	}
	h.sessions = append(h.sessions, s)
	h.roleSeq++
	seq := h.roleSeq
	h.quit = false
	active := h.sessions[0]
	connected := len(h.sessions)
	alone := h.aloneLocked()
	var missed []message
	if active == s {
		missed, h.missed = h.missed, nil
	}
	h.broadcastLocked()
	h.mu.Unlock()

	s.sendRoleLocked(seq, active == s, alone, active.pid)
	unlock()
	for _, m := range missed {
		if err := s.send(m); err != nil {
			slog.Debug("Failed to tell an app about a missed firing", "err", err)
		}
	}
	if active == s {
		h.resumeServices()
	}
	slog.Info("App connected", "app", s.app, "pid", s.pid, "active", active == s, "connected", connected)
	return true
}

// aloneLocked reports whether no other copy has runs here, so the active app can
// restart the daemon without stopping any. Standby copies hold none, but a copy
// that left may still be finishing some.
func (h *Host) aloneLocked() bool {
	return len(h.sessions) > 0 && len(h.leaving) == 0
}

// detachLocked takes s out of the connected apps and returns the copy that takes
// over, if any.
func (h *Host) detachLocked(s *session) (next *session) {
	wasActive := len(h.sessions) > 0 && h.sessions[0] == s
	h.sessions = slices.DeleteFunc(h.sessions, func(other *session) bool { return other == s })
	if wasActive && len(h.sessions) > 0 {
		next = h.sessions[0]
	}
	h.broadcastLocked()
	return next
}

func (h *Host) remove(s *session) {
	h.mu.Lock()
	wasAlone := h.aloneLocked()
	next := h.detachLocked(s)
	h.leaving = slices.DeleteFunc(h.leaving, func(other *session) bool { return other == s })
	connected := len(h.sessions) + len(h.leaving)
	if s.last && connected == 0 {
		h.quit = true
	}
	// The last copy that left may be gone now, which makes the active one alone.
	var alone *session
	if next == nil && !wasAlone && h.aloneLocked() {
		alone = h.sessions[0]
	}
	nextAlone := h.aloneLocked()
	h.roleSeq++
	seq := h.roleSeq
	h.broadcastLocked()
	h.mu.Unlock()

	_ = s.conn.Close()
	s.disconnect()
	if next != nil {
		next.sendRole(seq, true, nextAlone, 0)
	}
	if alone != nil {
		if err := alone.sendOrdered(seq, message{Type: "alone"}); err != nil {
			slog.Debug("Failed to tell an app it is alone", "err", err)
		}
	}
	slog.Info("App disconnected", "app", s.app, "pid", s.pid, "connected", connected)
}

// leave takes an app that is shutting down out of service. Its runs go on until
// they end, and the daemon stays up for them. The next copy takes over; when
// there is none, the daemon may exit once the app disconnects.
func (h *Host) leave(s *session) {
	h.mu.Lock()
	if s.leaving {
		h.mu.Unlock()
		return
	}
	s.leaving = true
	next := h.detachLocked(s)
	h.leaving = append(h.leaving, s)
	last := len(h.sessions) == 0
	s.last = last
	var activePid int
	if !last {
		activePid = h.sessions[0].pid
	}
	h.roleSeq++
	seq := h.roleSeq
	h.mu.Unlock()

	if !last {
		s.sendRole(seq, false, false, activePid)
	}
	if next != nil {
		next.sendRole(seq, true, false, 0)
	}
	h.releaseServices(s.services(), last)
}

// releaseServices stops the services a leaving copy runs. It must run before the
// read loop reads on, so the stop comes before the exits the app sends. With
// another copy connected they restart there, else once one connects.
func (h *Host) releaseServices(names []string, last bool) {
	if h.services == nil || len(names) == 0 {
		return
	}
	h.servicesMu.Lock()
	defer h.servicesMu.Unlock()
	for _, name := range names {
		var err error
		if last {
			err = h.services.StopService(name)
		} else {
			err = h.services.RestartServiceInstances(name)
		}
		if err != nil {
			slog.Warn("Failed to stop a service of an app that is shutting down", "task", name, "err", err)
		}
	}
	if !last {
		return
	}
	h.parked = append(h.parked, names...)
	h.mu.Lock()
	connected := len(h.sessions) > 0
	h.mu.Unlock()
	if connected {
		// A copy connected before the services were parked: they're its to run.
		h.resumeServicesLocked()
	}
}

func (h *Host) resumeServices() {
	h.servicesMu.Lock()
	defer h.servicesMu.Unlock()
	h.resumeServicesLocked()
}

func (h *Host) resumeServicesLocked() {
	for _, name := range h.parked {
		if err := h.services.StartService(name); err != nil {
			slog.Debug("Failed to start a service for the app that connected", "task", name, "err", err)
		}
	}
	h.parked = nil
}

func (h *Host) broadcastLocked() {
	close(h.changed)
	h.changed = make(chan struct{})
}

// active returns the app serving sdk units, waiting up to the handoff window for
// one. nil when none came.
func (h *Host) active(stop <-chan struct{}) *session {
	deadline := h.after(defaultHandoff)
	for {
		h.mu.Lock()
		// One whose process is gone would never start the run; closeOnExit is about to
		// drop it.
		if len(h.sessions) > 0 && (h.sessions[0].exited == nil || !h.sessions[0].exited()) {
			s := h.sessions[0]
			h.mu.Unlock()
			return s
		}
		changed := h.changed
		h.mu.Unlock()
		select {
		case <-changed:
		case <-deadline:
			return nil
		case <-stop:
			return nil
		}
	}
}

// applyConfig applies an app's config document and tells the outcome to the app
// and to the RequestConfig caller it answers, if any.
func (h *Host) applyConfig(s *session, doc json.RawMessage, reload string) {
	result, err := h.applyDocument(s, doc)
	reply := message{Type: "config_ok", Result: &result}
	if err != nil {
		reply = message{Type: "config_error", Error: err.Error(), Restart: errors.Is(err, runtime.ErrRestartRequired)}
	}
	// The app first: it takes on a reload's tasks at config_ok, so a run the
	// reload's caller starts next must reach it after that.
	if err := s.send(reply); err != nil {
		slog.Debug("Failed to answer an app's config", "err", err)
	}
	s.answerReload(reload, result, err)
}

func (h *Host) applyDocument(s *session, doc json.RawMessage) (model.ReloadResult, error) {
	if h.reload == nil {
		return model.ReloadResult{}, errors.New("this daemon reads its config from runwisp.toml, not from an app")
	}
	h.configMu.Lock()
	defer h.configMu.Unlock()
	if !h.isActive(s) {
		return model.ReloadResult{}, errors.New("this copy of the app is on standby; the active copy's config applies")
	}
	h.config.Set(doc)
	return h.reload()
}

// RequestConfig is `runwisp reload` for an app-supplied config: it asks the
// active app for its config as its code defines it now, not as at app start, and
// applies it. If the app can't load it, the error comes back and the running
// config stays.
func (h *Host) RequestConfig() (model.ReloadResult, error) {
	h.mu.Lock()
	var s *session
	if len(h.sessions) > 0 {
		s = h.sessions[0]
	}
	h.mu.Unlock()
	if s == nil {
		return model.ReloadResult{}, errors.New("no app is connected, so there is no config to reload; start the app")
	}
	id := strconv.FormatUint(h.reloads.Add(1), 10)
	answer := s.awaitReload(id)
	defer s.forgetReload(id)
	if err := s.send(message{Type: "reload", Reload: id}); err != nil {
		return model.ReloadResult{}, fmt.Errorf("ask the app for its config: %w", err)
	}
	select {
	case a := <-answer:
		return a.result, a.err
	case <-s.done:
		return model.ReloadResult{}, errors.New("the app disconnected before it sent its config")
	case <-h.after(ReloadTimeout):
		return model.ReloadResult{}, fmt.Errorf("the app (pid %d) did not send its config within %s; restart it to apply changes (SDKs before 1.9 can't reload)", s.pid, ReloadTimeout)
	}
}

func (h *Host) isActive(s *session) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.sessions) > 0 && h.sessions[0] == s
}

type session struct {
	conn io.ReadWriteCloser
	app  string
	pid  int
	// exited reports whether the app's process is gone; nil when that can't be told.
	exited func() bool

	// wmu orders writes. seq is the newest role or alone message written.
	wmu          sync.Mutex
	enc          *json.Encoder
	writeTimeout time.Duration
	seq          uint64

	notices chan message
	done    chan struct{} // closed when the connection is over

	mu   sync.Mutex
	runs map[string]*handlerRun
	gone bool
	// reloads are the RequestConfig calls waiting for this app, by id.
	reloads map[string]chan reloadAnswer

	// Set under Host.mu once the app said it is shutting down; last when it was
	// the last copy then.
	leaving, last bool
}

func newSession(conn io.ReadWriteCloser, app string, pid int, writeTimeout time.Duration) *session {
	return &session{
		conn: conn, app: app, pid: pid, enc: json.NewEncoder(conn), writeTimeout: writeTimeout,
		notices: make(chan message, maxQueuedNotices), done: make(chan struct{}),
		runs: map[string]*handlerRun{}, reloads: map[string]chan reloadAnswer{},
	}
}

type reloadAnswer struct {
	result model.ReloadResult
	err    error
}

func (s *session) awaitReload(id string) <-chan reloadAnswer {
	c := make(chan reloadAnswer, 1)
	s.mu.Lock()
	s.reloads[id] = c
	s.mu.Unlock()
	return c
}

func (s *session) forgetReload(id string) {
	s.mu.Lock()
	delete(s.reloads, id)
	s.mu.Unlock()
}

// answerReload hands an outcome to the call waiting for id. An id nobody waits
// for (empty, or timed out) is dropped.
func (s *session) answerReload(id string, result model.ReloadResult, err error) {
	if id == "" {
		return
	}
	s.mu.Lock()
	c := s.reloads[id]
	delete(s.reloads, id)
	s.mu.Unlock()
	if c != nil {
		c <- reloadAnswer{result, err}
	}
}

// error says why another app can't connect while this one is.
func (s *session) error() string {
	return fmt.Sprintf("another app (%q, pid %d) uses this RunWisp daemon; give each app its own data directory", s.app, s.pid)
}

func (s *session) send(m message) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return s.writeLocked(m)
}

// sendOrdered sends a role or alone message, dropping one that a newer decision
// overtook, so the app's last role is the daemon's latest.
func (s *session) sendOrdered(seq uint64, m message) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return s.sendOrderedLocked(seq, m)
}

func (s *session) sendOrderedLocked(seq uint64, m message) error {
	if seq < s.seq {
		return nil
	}
	s.seq = seq
	return s.writeLocked(m)
}

// writeLocked writes m within the write timeout. A failed write leaves the
// stream unusable, so it closes the connection, which ends the app's runs.
func (s *session) writeLocked(m message) error {
	if c, ok := s.conn.(interface{ SetWriteDeadline(time.Time) error }); ok && s.writeTimeout > 0 {
		_ = c.SetWriteDeadline(time.Now().Add(s.writeTimeout))
	}
	err := s.enc.Encode(m)
	if err != nil {
		_ = s.conn.Close()
	}
	return err
}

func (s *session) sendNotices() {
	for {
		select {
		case m := <-s.notices:
			if err := s.send(m); err != nil {
				slog.Debug("Failed to tell an app about a firing that didn't run", "err", err)
			}
		case <-s.done:
			return
		}
	}
}

// sendRole tells the app whether it is active and whether it is alone; a standby
// gets the active copy's pid.
func (s *session) sendRole(seq uint64, active, alone bool, activePid int) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.sendRoleLocked(seq, active, alone, activePid)
}

func (s *session) sendRoleLocked(seq uint64, active, alone bool, activePid int) {
	m := message{Type: "role", Active: &active, Alone: alone && active}
	if !active {
		m.Pid = activePid
	}
	if err := s.sendOrderedLocked(seq, m); err != nil {
		slog.Debug("Failed to tell an app its role", "err", err)
	}
}

func (s *session) handle(m message) {
	switch m.Type {
	case "output":
		r := s.run(m.Run)
		if r == nil {
			return // a run that already ended, e.g. stopped past graceful_stop
		}
		w := r.stdout
		if m.Stream == "stderr" {
			w = r.stderr
		}
		if !m.Partial {
			m.Line += "\n"
		}
		_, _ = io.WriteString(w, m.Line)
	case "exit":
		if r := s.run(m.Run); r != nil && m.Code != nil {
			var reason model.EndReason
			why := ""
			if m.Reason == string(model.ReasonSkipped) {
				reason, why = model.ReasonSkipped, m.Why
			}
			r.finish(*m.Code, reason, why)
		}
	default:
		// Unknown types are ignored, so an app can be newer than the daemon.
	}
}

func (s *session) run(id string) *handlerRun {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runs[id]
}

func (s *session) begin(r *handlerRun, m message) error {
	s.mu.Lock()
	if s.gone {
		s.mu.Unlock()
		return fmt.Errorf("%w: it just disconnected", executor.ErrNoApp)
	}
	s.runs[m.Run] = r
	s.mu.Unlock()
	if err := s.send(m); err != nil {
		s.forget(m.Run)
		return fmt.Errorf("send the run to the app: %w", err)
	}
	return nil
}

// services returns the running services' names, once each.
func (s *session) services() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var names []string
	for _, r := range s.runs {
		if r.service && !slices.Contains(names, r.task) {
			names = append(names, r.task)
		}
	}
	return names
}

// kill tells the app to kill what it can of a run past its graceful_stop: a task
// file's process. A callback in the app itself can't be killed.
func (s *session) kill(id string) {
	if err := s.send(message{Type: "kill", Run: id}); err != nil {
		slog.Debug("Failed to tell an app to kill a run", "run", id, "err", err)
	}
}

func (s *session) forget(id string) {
	s.mu.Lock()
	delete(s.runs, id)
	s.mu.Unlock()
}

func (s *session) disconnect() {
	s.mu.Lock()
	s.gone = true
	runs := s.runs
	s.runs = map[string]*handlerRun{}
	s.mu.Unlock()
	for _, r := range runs {
		_, _ = io.WriteString(r.stderr, "runwisp: the app running this task disconnected\n")
		r.finish(-1, model.ReasonCrashed, "")
	}
}
