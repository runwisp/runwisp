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
	maxInboundFrameBytes     int64 = 16 << 20
	writeTimeout                   = 10 * time.Second
	outboundQueueSize              = 256
	defaultHeartbeatInterval       = 15 * time.Second
	defaultHeartbeatTimeout        = 45 * time.Second
	defaultMaxFrameBytes           = 4 << 20
	// minMaxFrameBytes is the least welcome.maxFrameBytes allowed. Half of it is a
	// log:lines batch's budget, which holds a whole plain line (65537 cells of at
	// most 6 JSON bytes, see executor.MaxLineBufferSize).
	minMaxFrameBytes = 1 << 20
	// minInterval is the least heartbeat or stats interval; a smaller one is
	// raised.
	minInterval    = time.Second
	goodbyeTimeout = time.Second
	// maxAsyncCommands caps the async commands of one session: each holds a
	// goroutine and buffers.
	maxAsyncCommands = 64
)

var (
	errSessionClosed    = &StationError{Code: protocol.ErrorCodeUnavailable, Message: "station session closed", Retryable: true}
	errHeartbeatTimeout = errors.New("heartbeat timeout: nothing heard from the station")
)

type sessionParams struct {
	heartbeatInterval time.Duration
	heartbeatTimeout  time.Duration
	statsInterval     time.Duration
	usageInterval     time.Duration // 0 = send no usage:report
	maxFrameBytes     int
	maxUnacked        int
	// connectionID is the station's id for this session, logged to match both
	// sides' logs.
	connectionID string
	runnerID     string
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
	if w.UsageIntervalMs > 0 {
		p.usageInterval = max(time.Duration(w.UsageIntervalMs)*time.Millisecond, minUsageInterval)
	}
	if w.MaxFrameBytes > 0 {
		p.maxFrameBytes = max(w.MaxFrameBytes, minMaxFrameBytes)
	}
	return p
}

func atLeastInterval(ms int) time.Duration {
	if ms <= 0 {
		return 0
	}
	return max(time.Duration(ms)*time.Millisecond, minInterval)
}

type outFrame struct {
	data    []byte
	written chan error
}

type session struct {
	client       *Client
	conn         *channel
	ctx          context.Context
	cancel       context.CancelCauseFunc
	out          chan outFrame
	params       sessionParams
	lastReceived atomic.Int64
	nextID       atomic.Uint64
	// acked is the highest seq the station acked; ackWake wakes an outbox loop
	// waiting for room. sent is the highest seq sent or skipped, which caps an ack.
	acked   atomic.Int64
	sent    atomic.Int64
	ackWake chan struct{}
	// synced closes once the catalog sync after welcome is settled; the outbox and
	// service loops wait for it.
	synced chan struct{}
	// usageDue asks usageLoop for a report now and gets how it went.
	usageDue chan chan<- error

	mu          sync.Mutex
	pending     map[string]chan protocol.Envelope // outgoing commands by id
	subs        map[string]context.CancelFunc     // log subscriptions and greps by command id
	advertised  advertisedAgent                   // what hello / agent:update last said
	dirty       map[string]struct{}               // services whose status changed
	rescan      bool                              // recheck every service, removed ones included
	servicesDue chan struct{}
	asyncSlots  chan struct{} // one per async command in flight
}

type advertisedAgent struct {
	agent    protocol.AgentInfo
	features map[string]*protocol.FeatureStatus
}

func newSession(parent context.Context, client *Client, conn *channel, welcome protocol.Welcome, hello protocol.Hello) *session {
	// Not cancelled with parent: a cancelled read closes the socket, and on
	// shutdown the goodbye must go out first.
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
		usageDue:    make(chan chan<- error),
	}
	s.lastReceived.Store(time.Now().UnixMilli())
	return s
}

// run drives the session until it ends and returns why.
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
	loop(s.usageLoop)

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
		slog.Warn("station closed the session", "status", status.String())
		return nil
	}
	return cause
}

// afterWelcome syncs features and the catalog if they changed, then uploads the
// archives still waiting. Updates and service statuses wait for the sync, so
// the station knows a TOML service before it hears of its runs.
func (s *session) afterWelcome() {
	defer crashguard.Guard()
	s.sendAgentUpdateIfChanged()
	s.client.syncTasks(s)
	close(s.synced)
	s.client.uploader.RetryPending(s.ctx, s.client.tracker.Known)
}

// waitSynced returns false when the session ended before the sync settled.
func (s *session) waitSynced() bool {
	select {
	case <-s.synced:
		return true
	case <-s.ctx.Done():
		return false
	}
}

// sayGoodbye lets the station mark the runner offline at once instead of
// waiting out the heartbeat.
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
			// A dropped ping is harmless: a full queue means the station hears from us
			// anyway.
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

// outboxLoop streams the outbox in seq order, with at most params.maxUnacked
// updates unacked.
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

// sendUpdates returns the seqs still unacked; false means the session ended. An
// update over the frame limit is skipped, not retried: it would block every
// later one, in this session and the next. A later ack drops it from the
// outbox.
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

// awaitAckRoom drops the acked seqs and waits while maxUnacked are left. false
// means the session ended.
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

// probeLoop re-checks an unavailable container engine, so a Docker started
// after the daemon is picked up without a reconnect. One that goes away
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

// engineDown is false for a backend the operator turned off.
func engineDown(b executor.BackendStatus) bool {
	return !b.Available && !b.Policy
}

// servicesLoop sends every service's status after welcome, then the latest of
// each one that changed, so a burst of events is one frame. A service that is
// gone gets one last status with state removed.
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

// dueServices takes the services to report: the changed ones, and after a
// rescan all of them plus those reported before, which may be gone.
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

// serviceStatus returns the status to send and keeps reported up to date. ok is
// false for a service that is gone and was never reported.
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

// rescanServices makes servicesLoop recheck every service: an apply, a remove
// or a reload changes them without a run event.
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

// handleFrame acts on one inbound frame; an error ends the session. Every peer
// frame passes here, so it holds the panic guard: one bad frame from an
// optional integration must not take down the daemon.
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

// onAck caps an ack at the highest seq sent: a higher one would drop updates
// the station never got.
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

// cancelCommand ends the command named target unless the frame failed to
// decode, and answers a frame that carries an id.
func (s *session) cancelCommand(env protocol.Envelope, target string, decodeErr error) {
	if decodeErr == nil {
		s.unsubscribe(target)
	}
	if env.ID != "" {
		s.reply(env.ID, nil, decodeErr, false)
	}
}

const maxCommandIDBytes = 128

// runCommand answers one command with exactly one result. An unknown command or
// an unusable required feature is refused before anything happens.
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

// followUp is a result with work to do once it is written, such as a restart.
type followUp struct {
	result any
	then   func()
}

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

func (s *session) send(typ, id, replyTo string, data any) error {
	frame, err := encodeFrame(protocol.Envelope{Type: typ, ID: id, ReplyTo: replyTo}, data)
	if err != nil {
		return err
	}
	return s.queue(frame, false)
}

func (s *session) queue(frame []byte, waitWritten bool) error {
	// The station closes the socket on a frame over its limit, and the frame would
	// go out again after every reconnect: refuse it here.
	if len(frame) > s.params.maxFrameBytes {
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

func (s *session) trySend(typ string, data any) {
	if s.ctx.Err() != nil {
		return
	}
	frame, err := encodeFrame(protocol.Envelope{Type: typ}, data)
	if err != nil || len(frame) > s.params.maxFrameBytes {
		return
	}
	select {
	case s.out <- outFrame{data: frame}:
	default:
	}
}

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

func decodeResult[T any](env protocol.Envelope) (T, error) {
	if info := env.Error; info != nil {
		var zero T
		return zero, &StationError{Code: info.Code, Message: info.Message, Retryable: info.Retryable}
	}
	return decodeData[T](env)
}

// sendAgentUpdateIfChanged reports what a reload changed since hello: features
// or the daemon's name.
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
