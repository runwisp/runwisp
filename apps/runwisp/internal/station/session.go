// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime/debug"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/runwisp/runwisp/apps/runwisp/internal/crashguard"
	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
)

const (
	// maxInboundFrameBytes caps one frame from the station.
	maxInboundFrameBytes int64 = 16 << 20
	writeTimeout               = 10 * time.Second
	outboundQueueSize          = 256
	// Session parameters used when welcome leaves them out.
	defaultHeartbeatInterval = 15 * time.Second
	defaultHeartbeatTimeout  = 45 * time.Second
	defaultMaxFrameBytes     = 4 << 20
	// minMaxFrameBytes is welcome.maxFrameBytes' minimum. Half of it is a
	// log:lines batch's budget, which holds a whole plain line (65537 cells
	// of at most 6 JSON bytes each, see executor.MaxLineBufferSize).
	minMaxFrameBytes = 1 << 20
	// minInterval is the least heartbeat interval, heartbeat timeout and
	// stats interval the spec allows; a smaller one is raised to it.
	minInterval = time.Second
	// goodbyeTimeout bounds the goodbye the daemon sends on shutdown.
	goodbyeTimeout = time.Second
	// maxAsyncCommands caps the async commands (log subscriptions, searches,
	// an upgrade) one session runs at once; each holds a goroutine and buffers.
	maxAsyncCommands = 64
)

var (
	errSessionClosed    = &StationError{Code: protocol.ErrorCodeUnavailable, Message: "station session closed", Retryable: true}
	errHeartbeatTimeout = errors.New("heartbeat timeout: nothing heard from the station")
)

// sessionParams are the welcome's knobs.
type sessionParams struct {
	heartbeatInterval time.Duration
	heartbeatTimeout  time.Duration
	statsInterval     time.Duration
	maxFrameBytes     int
	// maxUnacked caps the execution updates sent and not yet acked; 0 = none.
	maxUnacked int
	// connectionID is the station's id for this session, logged so the two
	// sides' logs can be matched.
	connectionID string
	// runnerID is the station's id for this runner, for links to its page.
	runnerID string
}

func paramsFromWelcome(w protocol.Welcome) sessionParams {
	p := sessionParams{
		heartbeatInterval: defaultHeartbeatInterval,
		heartbeatTimeout:  defaultHeartbeatTimeout,
		statsInterval:     atLeastInterval(w.StatsIntervalMs),
		maxFrameBytes:     defaultMaxFrameBytes,
		maxUnacked:        max(w.MaxUnackedUpdates, 0),
		connectionID:      w.ConnectionID,
		runnerID:          w.RunnerID,
	}
	if hb := w.Heartbeat; hb != nil {
		if hb.IntervalMs > 0 {
			p.heartbeatInterval = atLeastInterval(hb.IntervalMs)
		}
		if hb.TimeoutMs > 0 {
			p.heartbeatTimeout = atLeastInterval(hb.TimeoutMs)
		}
	}
	if w.MaxFrameBytes > 0 {
		p.maxFrameBytes = max(w.MaxFrameBytes, minMaxFrameBytes)
	}
	return p
}

// atLeastInterval is ms as a duration raised to minInterval; 0 (or less)
// stays 0, unset.
func atLeastInterval(ms int) time.Duration {
	if ms <= 0 {
		return 0
	}
	return max(time.Duration(ms)*time.Millisecond, minInterval)
}

type outFrame struct {
	data []byte
	// written, when set, receives the write's outcome.
	written chan error
}

// session is one accepted connection: from welcome until either side closes.
type session struct {
	client *Client
	conn   *channel
	ctx    context.Context
	cancel context.CancelCauseFunc
	out    chan outFrame
	// params never change once the session starts.
	params       sessionParams
	lastReceived atomic.Int64
	nextID       atomic.Uint64
	// acked is the highest seq the station acked; ackWake nudges an outbox
	// loop waiting for room under params.maxUnacked. sent is the highest seq
	// this session sent (or skipped as unsendable), which caps an ack.
	acked   atomic.Int64
	sent    atomic.Int64
	ackWake chan struct{}
	// synced closes once the catalog sync after welcome is settled; the
	// outbox and service loops wait for it (see afterWelcome).
	synced chan struct{}

	mu          sync.Mutex
	pending     map[string]chan protocol.Envelope // outgoing commands by id
	subs        map[string]context.CancelFunc     // log subscriptions and greps by command id
	advertised  advertisedAgent                   // what hello / agent:update last said
	dirty       map[string]struct{}               // services whose status changed
	rescan      bool                              // recheck every service, removed ones included
	servicesDue chan struct{}
	asyncSlots  chan struct{} // one per async command in flight
}

// advertisedAgent is the part of hello that agent:update can change.
type advertisedAgent struct {
	agent    protocol.AgentInfo
	features map[string]*protocol.FeatureStatus
}

func newSession(parent context.Context, client *Client, conn *channel, welcome protocol.Welcome, hello protocol.Hello) *session {
	// Not cancelled with parent: a cancelled read closes the socket, and on
	// shutdown the goodbye must go out first. run ends the session itself.
	ctx, cancel := context.WithCancelCause(context.WithoutCancel(parent))
	s := &session{
		client:      client,
		conn:        conn,
		ctx:         ctx,
		cancel:      cancel,
		out:         make(chan outFrame, outboundQueueSize),
		params:      paramsFromWelcome(welcome),
		pending:     map[string]chan protocol.Envelope{},
		subs:        map[string]context.CancelFunc{},
		advertised:  advertisedAgent{agent: *hello.Agent, features: hello.Features},
		dirty:       map[string]struct{}{},
		servicesDue: make(chan struct{}, 1),
		ackWake:     make(chan struct{}, 1),
		synced:      make(chan struct{}),
		asyncSlots:  make(chan struct{}, maxAsyncCommands),
	}
	s.lastReceived.Store(time.Now().UnixMilli())
	return s
}

// run drives the session until it ends and returns why. The session is
// attached (live sends reach it) only while its loops run.
func (s *session) run(parent context.Context) error {
	var wg sync.WaitGroup
	loop := func(fn func() error) {
		wg.Go(func() {
			defer crashguard.Guard()
			if err := fn(); err != nil {
				s.cancel(err)
			}
		})
	}
	loop(s.readLoop)
	loop(s.writeLoop)
	loop(s.timersLoop)
	loop(s.outboxLoop)
	loop(s.servicesLoop)
	loop(s.probeLoop)

	s.client.attach(s)
	slog.Info("station session started", "connectionId", s.params.connectionID)
	go s.afterWelcome()

	select {
	case <-s.ctx.Done():
	case <-parent.Done():
		s.sayGoodbye()
		s.cancel(context.Canceled)
	}
	cause := context.Cause(s.ctx)
	s.client.detach(s)
	_ = s.conn.Close(websocket.StatusNormalClosure, "")
	wg.Wait()

	if parent.Err() != nil {
		return nil
	}
	if status := websocket.CloseStatus(cause); status == websocket.StatusNormalClosure || status == websocket.StatusGoingAway {
		// Never silent: an idle-kill loop on the station side looks like this.
		slog.Warn("station closed the session", "status", status.String())
		return nil
	}
	return cause
}

// afterWelcome does the post-welcome work that needs the loops running:
// agent:update if a reload changed features since hello, tasks:sync when the
// station doesn't know the catalog (or a reload changed it since hello),
// then the archives still waiting for upload targets. Execution updates and
// service statuses wait until the sync is settled, so the station knows a
// TOML service before it hears of its runs.
func (s *session) afterWelcome() {
	defer crashguard.Guard()
	s.sendAgentUpdateIfChanged()
	s.client.syncTasks(s)
	close(s.synced)
	s.client.uploader.RetryPending(s.ctx, s.client.tracker.Known)
}

// waitSynced blocks until afterWelcome settled the catalog sync; false when
// the session ended first.
func (s *session) waitSynced() bool {
	select {
	case <-s.synced:
		return true
	case <-s.ctx.Done():
		return false
	}
}

// sayGoodbye tells the station the daemon is shutting down, so it marks the
// runner offline at once instead of waiting out the heartbeat.
func (s *session) sayGoodbye() {
	frame, err := encodeFrame(protocol.Envelope{Type: typeGoodbye}, protocol.Goodbye{Code: protocol.GoodbyeCodeShutdown, Message: "daemon shutting down", Retry: true})
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), goodbyeTimeout)
	defer cancel()
	_ = s.conn.Write(ctx, frame)
}

func (s *session) readLoop() error {
	for {
		payload, err := s.conn.Read(s.ctx)
		if err != nil {
			return fmt.Errorf("read: %w", err)
		}
		s.lastReceived.Store(time.Now().UnixMilli())
		if err := s.handleFrame(payload); err != nil {
			return err
		}
	}
}

func (s *session) writeLoop() error {
	for {
		select {
		case <-s.ctx.Done():
			return nil
		case f := <-s.out:
			ctx, cancel := context.WithTimeout(s.ctx, writeTimeout)
			err := s.conn.Write(ctx, f.data)
			cancel()
			if f.written != nil {
				f.written <- err
			}
			if err != nil {
				return fmt.Errorf("write: %w", err)
			}
		}
	}
}

// timersLoop sends pings and agent:stats and closes a silent session.
func (s *session) timersLoop() error {
	p := s.params
	ping := time.NewTicker(p.heartbeatInterval)
	defer ping.Stop()
	watchdog := time.NewTicker(min(p.heartbeatTimeout/4, 2*time.Second))
	defer watchdog.Stop()
	var stats <-chan time.Time
	if p.statsInterval > 0 && s.client.deps.SystemStats != nil {
		t := time.NewTicker(p.statsInterval)
		defer t.Stop()
		stats = t.C
	}
	for {
		select {
		case <-s.ctx.Done():
			return nil
		case <-ping.C:
			// A dropped ping is harmless: a full queue means the station is
			// hearing from us anyway.
			s.trySend(typePing, nil)
		case <-stats:
			s.trySend(typeAgentStats, toAgentStats(s.client.deps.SystemStats(), time.Since(s.client.startedAt)))
		case <-watchdog.C:
			if time.Since(time.UnixMilli(s.lastReceived.Load())) > p.heartbeatTimeout {
				return errHeartbeatTimeout
			}
		}
	}
}

// outboxLoop streams the outbox in seq order: everything unacked right after
// welcome, then each update as it is stored, keeping at most
// params.maxUnacked of them unacked.
func (s *session) outboxLoop() error {
	if !s.waitSynced() {
		return nil
	}
	var after int64
	var unacked []int64 // seqs sent and not acked yet, oldest first
	for {
		updates, next, err := s.client.outbox.read(s.ctx, after)
		if err != nil {
			if s.ctx.Err() != nil {
				return nil
			}
			slog.Warn("failed to read execution updates to send", "err", err)
		}
		var ok bool
		if unacked, ok = s.sendUpdates(updates, unacked); !ok {
			return nil
		}
		if next > after {
			after = next
			continue
		}
		select {
		case <-s.ctx.Done():
			return nil
		case <-s.client.outbox.wake:
		case <-time.After(time.Minute): // a missed wake costs at most this
		}
	}
}

// sendUpdates sends updates in order, each once params.maxUnacked leaves room
// for it, and returns the seqs still unacked. false means the session ended.
// An update that can't be sent (over the frame limit) is skipped, not retried:
// it would block every later one, in this session and the next. It stays
// stored until an ack of a later seq drops it.
func (s *session) sendUpdates(updates []protocol.ExecutionUpdate, unacked []int64) ([]int64, bool) {
	for _, u := range updates {
		var ok bool
		if unacked, ok = s.awaitAckRoom(unacked); !ok {
			return nil, false
		}
		// Before the send: the station may ack it before send returns.
		s.sent.Store(u.Seq)
		if err := s.send(typeExecUpdate, "", "", u); err != nil {
			if s.ctx.Err() != nil {
				return nil, false
			}
			slog.Error("skipping an execution update the station can't take", "seq", u.Seq, "executionId", u.ExecutionID, "err", err)
			continue
		}
		if s.params.maxUnacked > 0 {
			unacked = append(unacked, u.Seq)
		}
	}
	return unacked, true
}

// awaitAckRoom drops the acked seqs from unacked and waits while it still
// holds params.maxUnacked of them. false means the session ended.
func (s *session) awaitAckRoom(unacked []int64) ([]int64, bool) {
	for {
		acked := s.acked.Load()
		if i := slices.IndexFunc(unacked, func(seq int64) bool { return seq > acked }); i >= 0 {
			unacked = unacked[i:]
		} else {
			unacked = unacked[:0]
		}
		if s.params.maxUnacked == 0 || len(unacked) < s.params.maxUnacked {
			return unacked, true
		}
		select {
		case <-s.ctx.Done():
			return nil, false
		case <-s.ackWake:
		}
	}
}

// probeLoop re-checks the container engines every
// availabilityReprobeInterval while one is unavailable, so a Docker that
// started after the daemon is picked up without a reconnect, and sends
// agent:update when that changed a feature. An engine that goes away
// mid-session shows at the next connect.
func (s *session) probeLoop() error {
	if s.client.deps.ProbeAvailability == nil {
		return nil
	}
	tick := time.NewTicker(s.client.reprobeEvery)
	defer tick.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return nil
		case <-tick.C:
		}
		avail := s.client.handler.liveAvailability()
		if !engineDown(avail.Container) && !engineDown(avail.Compose) {
			continue
		}
		s.client.probeAvailability(s.ctx)
		s.sendAgentUpdateIfChanged()
	}
}

// engineDown reports a backend this host can't provide right now, as
// opposed to one available or turned off by the operator.
func engineDown(b executor.BackendStatus) bool {
	return !b.Available && !b.Policy
}

// servicesLoop sends every service's status after welcome, then the latest
// status of each service that changed. Snapshots coalesce, so a burst of
// lifecycle events sends one frame per service. A service it reported that
// no longer exists gets one last status with state removed.
func (s *session) servicesLoop() error {
	if !s.waitSynced() {
		return nil
	}
	reported := map[string]serviceRef{}
	s.rescanServices()
	for {
		select {
		case <-s.ctx.Done():
			return nil
		case <-s.servicesDue:
		}
		for name := range maps.Keys(s.dueServices(reported)) {
			status, ok := s.serviceStatus(name, reported)
			if !ok {
				continue
			}
			if err := s.send(typeServiceStatus, "", "", status); err != nil {
				return nil
			}
		}
	}
}

// dueServices takes the services to report on: the changed ones, and after a
// rescan every service plus every one reported (some may be gone).
func (s *session) dueServices(reported map[string]serviceRef) map[string]struct{} {
	s.mu.Lock()
	names, rescan := s.dirty, s.rescan
	s.dirty, s.rescan = map[string]struct{}{}, false
	s.mu.Unlock()
	if rescan {
		for _, svc := range s.client.deps.TaskManager.ListServiceTasks() {
			if svc != nil {
				names[svc.Name] = struct{}{}
			}
		}
		for name := range reported {
			names[name] = struct{}{}
		}
	}
	return names
}

// serviceStatus is the status to send for service name, keeping reported
// (the services the station has a status of, by how it was named) up to
// date. ok is false for a service that's gone and was never reported:
// there's nothing to send. A gone one is named as it was while it lived.
func (s *session) serviceStatus(name string, reported map[string]serviceRef) (protocol.ServiceStatus, bool) {
	if snapshot, ok := s.client.deps.TaskManager.ServiceSnapshot(name); ok {
		ref := s.client.serviceRefOf(name)
		reported[name] = ref
		return newServiceStatus(ref, snapshot), true
	}
	ref, was := reported[name]
	if !was {
		return protocol.ServiceStatus{}, false
	}
	delete(reported, name)
	return protocol.ServiceStatus{TaskID: ref.taskID, TaskName: ref.taskName, State: protocol.ServiceStateRemoved, Instances: []protocol.ServiceInstance{}}, true
}

func (s *session) serviceChanged(name string) {
	s.mu.Lock()
	s.dirty[name] = struct{}{}
	s.mu.Unlock()
	s.wakeServices()
}

// rescanServices has servicesLoop recheck every service: after an apply, a
// remove or a reload, which add or drop services without a run event.
func (s *session) rescanServices() {
	s.mu.Lock()
	s.rescan = true
	s.mu.Unlock()
	s.wakeServices()
}

func (s *session) wakeServices() {
	select {
	case s.servicesDue <- struct{}{}:
	default:
	}
}

// handleFrame acts on one inbound frame. It is the funnel every peer frame
// passes through, so the panic guard lives here: the read loop runs on its own
// goroutine, and an unrecovered panic would take down the whole daemon over
// one malformed frame from an optional integration. A non-nil error ends the
// session.
func (s *session) handleFrame(payload []byte) (err error) {
	var env protocol.Envelope
	defer func() {
		if rec := recover(); rec != nil {
			slog.Error("recovered from panic handling a station frame", "type", env.Type, "err", rec, "stack", string(debug.Stack()))
			if env.ID != "" {
				s.reply(env.ID, nil, newError(protocol.ErrorCodeInternal, "the daemon failed to process this command"), false)
			}
		}
	}()
	if err := json.Unmarshal(payload, &env); err != nil {
		slog.Info("ignoring malformed station frame", "error", err.Error())
		return nil
	}

	// Any frame, an unsolicited pong included, is liveness (readLoop).
	switch env.Type {
	case typePong:
		return nil
	case typeResult:
		s.deliverResult(env)
		return nil
	case typeAck:
		if ack, err := decodeData[protocol.Ack](env); err == nil {
			s.onAck(ack.Seq)
		}
		return nil
	case typeGoodbye:
		g, err := decodeData[protocol.Goodbye](env)
		if err != nil {
			return err
		}
		return &goodbyeError{g}
	case typeCancel:
		c, err := decodeData[protocol.Cancel](env)
		s.cancelCommand(env, c.Command, err)
		return nil
	}
	if env.ID == "" {
		// Forward-compat: a non-command type this daemon doesn't know.
		slog.Debug("ignoring station frame", "type", env.Type)
		return nil
	}
	if len(env.ID) > maxCommandIDBytes {
		// A result would have to echo the oversized id, so none is sent.
		slog.Info("ignoring station command with an oversized id", "type", env.Type, "bytes", len(env.ID))
		return nil
	}
	s.runCommand(env)
	return nil
}

// onAck drops the acked updates and wakes an outbox loop waiting for room. An
// ack past the highest seq sent is capped there: it would drop updates the
// station never got.
func (s *session) onAck(seq int64) {
	if sent := s.sent.Load(); seq > sent {
		slog.Warn("station acked execution updates this session never sent; ignoring the excess", "seq", seq, "sent", sent)
		seq = sent
	}
	s.client.outbox.ack(seq)
	if seq > s.acked.Load() {
		s.acked.Store(seq) // only the read loop writes it
	}
	select {
	case s.ackWake <- struct{}{}:
	default:
	}
}

// cancelCommand acts on cancel: it ends the
// command named target unless the frame failed to decode, and answers the
// frame if it carries an id.
func (s *session) cancelCommand(env protocol.Envelope, target string, decodeErr error) {
	if decodeErr == nil {
		s.unsubscribe(target)
	}
	if env.ID != "" {
		s.reply(env.ID, nil, decodeErr, false)
	}
}

// maxCommandIDBytes is the spec's bound on an envelope id.
const maxCommandIDBytes = 128

// runCommand answers one command with exactly one result. An unknown command,
// or one requiring a feature this daemon lacks or can't use now, is refused
// before anything happens.
func (s *session) runCommand(env protocol.Envelope) {
	cmd, known := commands[env.Type]
	if !known {
		s.reply(env.ID, nil, newError(protocol.ErrorCodeUnsupported, "unknown command %q", env.Type), false)
		return
	}
	if err := s.client.missingFeatures(env.Requires); err != nil {
		s.reply(env.ID, nil, err, false)
		return
	}
	exec := func() {
		defer crashguard.Guard()
		result, err := cmd.run(s.ctx, s, env)
		then, hasThen := result.(followUp)
		if hasThen {
			result = then.result
		}
		s.reply(env.ID, result, err, hasThen)
		if hasThen && err == nil && then.then != nil {
			then.then()
		}
	}
	if cmd.async {
		select {
		case s.asyncSlots <- struct{}{}:
		default:
			s.reply(env.ID, nil, newError(protocol.ErrorCodeBusy, "too many commands in progress"), false)
			return
		}
		go func() {
			defer func() { <-s.asyncSlots }()
			exec()
		}()
		return
	}
	exec()
}

// followUp is a command result with work to do once the result is written,
// such as restarting the daemon.
type followUp struct {
	result any
	then   func()
}

// reply sends a command's result. waitWritten blocks until the frame is on
// the wire.
func (s *session) reply(id string, data any, err error, waitWritten bool) {
	env := protocol.Envelope{Type: typeResult, ReplyTo: id}
	if err != nil {
		env.Error, data = errorInfo(err), nil
	}
	frame, encErr := encodeFrame(env, data)
	if encErr == nil && len(frame) > s.params.maxFrameBytes {
		encErr = fmt.Errorf("result is %d bytes, over the station's frame limit", len(frame))
	}
	if encErr != nil {
		env.Error = errorInfo(newError(protocol.ErrorCodeInternal, "encode result: %v", encErr))
		frame, _ = encodeFrame(env, nil)
	}
	if sendErr := s.queue(frame, waitWritten); sendErr != nil {
		slog.Debug("failed to send command result", "replyTo", id, "error", sendErr.Error())
	}
}

// send queues a frame, waiting while the outbound queue is full.
func (s *session) send(typ, id, replyTo string, data any) error {
	frame, err := encodeFrame(protocol.Envelope{Type: typ, ID: id, ReplyTo: replyTo}, data)
	if err != nil {
		return err
	}
	return s.queue(frame, false)
}

// queue hands an encoded frame to the writer. waitWritten blocks until it is
// on the wire.
func (s *session) queue(frame []byte, waitWritten bool) error {
	// The station closes the socket on a frame over its limit, and the same
	// frame would go out again after every reconnect: refuse it here instead.
	if len(frame) > s.params.maxFrameBytes {
		// Not retryable: the same frame would be refused the same way.
		return &StationError{Code: protocol.ErrorCodeInternal, Message: fmt.Sprintf("frame is %d bytes, over the station's limit of %d", len(frame), s.params.maxFrameBytes)}
	}
	f := outFrame{data: frame}
	if waitWritten {
		f.written = make(chan error, 1)
	}
	select {
	case s.out <- f:
	case <-s.ctx.Done():
		return errSessionClosed
	}
	if !waitWritten {
		return nil
	}
	select {
	case err := <-f.written:
		return err
	case <-s.ctx.Done():
		return errSessionClosed
	}
}

// trySend queues a frame unless the outbound queue is full.
func (s *session) trySend(typ string, data any) bool {
	if s.ctx.Err() != nil {
		return false
	}
	frame, err := encodeFrame(protocol.Envelope{Type: typ}, data)
	if err != nil || len(frame) > s.params.maxFrameBytes {
		return false
	}
	select {
	case s.out <- outFrame{data: frame}:
		return true
	default:
		return false
	}
}

// command sends a daemon command and waits for its result.
func (s *session) command(ctx context.Context, typ string, data any) (protocol.Envelope, error) {
	id := "d" + strconv.FormatUint(s.nextID.Add(1), 10)
	ch := make(chan protocol.Envelope, 1)
	s.mu.Lock()
	s.pending[id] = ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
	}()
	if err := s.send(typ, id, "", data); err != nil {
		return protocol.Envelope{}, err
	}
	select {
	case env := <-ch:
		return env, nil
	case <-ctx.Done():
		return protocol.Envelope{}, &StationError{Code: protocol.ErrorCodeInternal, Message: typ + " got no result", Retryable: true, Err: ctx.Err()}
	case <-s.ctx.Done():
		return protocol.Envelope{}, errSessionClosed
	}
}

func (s *session) deliverResult(env protocol.Envelope) {
	s.mu.Lock()
	ch, ok := s.pending[env.ReplyTo]
	s.mu.Unlock()
	if !ok {
		slog.Debug("ignoring result for an unknown command", "replyTo", env.ReplyTo)
		return
	}
	select {
	case ch <- env:
	default:
	}
}

// decodeResult turns a result into T, or into the StationError it carries.
func decodeResult[T any](env protocol.Envelope) (T, error) {
	if info := env.Error; info != nil {
		var zero T
		return zero, &StationError{Code: info.Code, Message: info.Message, Retryable: info.Retryable}
	}
	return decodeData[T](env)
}

// sendAgentUpdateIfChanged reports features or identity that changed since
// hello (a reload added the first TOML task, renamed the daemon).
func (s *session) sendAgentUpdateIfChanged() {
	now := advertisedAgent{agent: *s.client.agentInfo(), features: s.client.features()}
	s.mu.Lock()
	update := protocol.AgentUpdate{}
	changed := false
	if now.agent != s.advertised.agent {
		update.Agent, changed = &now.agent, true
	}
	if !maps.EqualFunc(now.features, s.advertised.features, func(a, b *protocol.FeatureStatus) bool { return *a == *b }) {
		update.Features, changed = now.features, true
	}
	s.advertised = now
	s.mu.Unlock()
	if changed {
		_ = s.send(typeAgentUpdate, "", "", update)
	}
}
