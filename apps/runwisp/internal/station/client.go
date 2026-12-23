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
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/runwisp/runwisp/apps/runwisp/internal/backoff"
	"github.com/runwisp/runwisp/apps/runwisp/internal/crashguard"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime"
	"github.com/runwisp/runwisp/apps/runwisp/internal/station/logarchive"
	"github.com/runwisp/runwisp/apps/runwisp/internal/station/psk"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
)

const (
	// handshakeTimeout bounds writing hello and waiting for welcome.
	handshakeTimeout = 20 * time.Second
	// stationTooOldRetry is how long the daemon waits before trying again a
	// station that doesn't speak this protocol: it won't until it's upgraded.
	stationTooOldRetry = 5 * time.Minute
	// tasksSyncTimeout bounds one tasks:sync round trip.
	tasksSyncTimeout = 30 * time.Second
)

// errStationTooOld ends a connection attempt to a station that didn't select
// the runwisp.v1 subprotocol.
var errStationTooOld = errors.New("station too old for this daemon: it does not speak protocol " + Subprotocol)

type Dependencies struct {
	TaskManager       TaskRunner
	RunRepo           ExternalRunGetter
	PendingUploadRepo storage.PendingLogUploadRepository
	Outbox            storage.StationOutboxRepository
	EventBus          events.Subscriber
	// LocalTasks is the daemon's TOML-defined task set, re-read on every
	// sync so a `runwisp reload` is reflected.
	LocalTasks   *runtime.TaskRegistry
	LogDir       string
	Availability executor.Availability
	// ProbeAvailability is Availability with the container engines checked
	// (executor.RoutingExecutor.ProbedAvailability); nil keeps Availability.
	ProbeAvailability func(ctx context.Context) executor.Availability
	OnConnected       func()
	// OnWelcome gets the station's id for this runner on every welcome
	// (empty when the station left it out).
	OnWelcome func(runnerID string)
	// Timezone returns the live [daemon] timezone (an IANA name, kept current by
	// reloads), the zone synced schedules default to. nil or an unloadable name
	// falls back to UTC.
	Timezone func() string
	// RequestRestart restarts the daemon process (agent:restart). nil means
	// the daemon can't restart itself.
	RequestRestart func() error
	// CanRestart reports why agent:restart would be refused, or nil when it
	// would restart. Advertised as feature agent.restart.
	CanRestart func() error
	// Upgrade installs the given release tag over the running binary
	// (agent:upgrade) and returns the restart that switches onto it, run once
	// the result is on the wire.
	Upgrade func(ctx context.Context, tag string) (restart func(), err error)
	// CanUpgrade reports why agent:upgrade would be refused, or nil when it
	// would upgrade. Advertised as feature agent.upgrade. nil (with Upgrade
	// nil) means upgrades are unsupported.
	CanUpgrade func() error
	// UsageChunks returns a run's CPU and memory history so far, for feature
	// usage.series. What it returns only grows at the end. nil means the
	// feature is unsupported.
	UsageChunks func(ctx context.Context, runID string) ([]model.UsageChunk, error)
	// SystemStats returns a live host snapshot for agent:stats.
	SystemStats func() model.SystemStats
	// InstanceName returns the live [daemon] name, reported in hello.
	InstanceName func() string
	// Now is the wall-clock source for persisted timestamps.
	// Production wires time.Now; tests inject a fixed clock.
	Now func() time.Time
}

type Client struct {
	config Config
	deps   Dependencies

	handler  *InboundHandler
	tracker  *ExecutionTracker
	outbox   *outbox
	uploader *LogUploader
	bridge   *EventBridge
	// startedAt marks the daemon's start for agent:stats uptime.
	startedAt time.Time
	// reprobeEvery is availabilityReprobeInterval; tests shorten it.
	reprobeEvery time.Duration

	mu       sync.Mutex
	session  *session // the session past welcome; nil while disconnected
	everSeen bool     // a session reached welcome at least once

	// syncMu serialises task syncs so a stale catalog never lands after a
	// newer one. syncedHash is the catalog the station has, guarded by syncMu.
	syncMu     sync.Mutex
	syncedHash string
	warnedZone string // last invalid daemon zone already warned about; guarded by syncMu
	reloadCh   chan struct{}
	// upgradeMu lets one agent:upgrade run at a time.
	upgradeMu sync.Mutex
	// resumeMu orders the bridge's updates after Recover's for a resumed run
	// (see resumed).
	resumeMu sync.Mutex
	// grepSlots holds a token per running many-run log:search (see grepConcurrency).
	grepSlots chan struct{}
}

func NewClient(cfg Config, deps Dependencies) (*Client, error) {
	if deps.TaskManager == nil {
		return nil, fmt.Errorf("station client requires task manager")
	}
	if deps.RunRepo == nil {
		return nil, fmt.Errorf("station client requires run repository")
	}
	if deps.EventBus == nil {
		return nil, fmt.Errorf("station client requires event bus")
	}
	if deps.Outbox == nil {
		return nil, fmt.Errorf("station client requires an outbox")
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}

	client := &Client{
		config:       cfg,
		deps:         deps,
		tracker:      NewExecutionTracker(),
		outbox:       newOutbox(deps.Outbox),
		startedAt:    deps.Now(),
		reprobeEvery: availabilityReprobeInterval,
		reloadCh:     make(chan struct{}, 1),
		grepSlots:    make(chan struct{}, grepConcurrency),
	}
	client.uploader = NewLogUploader(deps.PendingUploadRepo, deps.RunRepo, deps.LogDir, deps.Now, client.requestUploads, client.outbox.waitApplied, client.appendUpdate)
	client.uploader.TrustHost(logarchive.HostPort(cfg.BaseURL))
	if cfg.AllowInsecure {
		client.uploader.AllowInsecure()
	}
	client.handler = NewInboundHandler(InboundHandlerDeps{
		TaskManager:  deps.TaskManager,
		RunRepo:      deps.RunRepo,
		LogDir:       deps.LogDir,
		Availability: deps.Availability,
		LocalTasks:   deps.LocalTasks,
		AppendUpdate: client.appendUpdate,
		Uploader:     client.uploader,
		Tracker:      client.tracker,
		Now:          deps.Now,
	})
	client.bridge = NewEventBridge(client)
	slog.Info("station integration enabled", "baseURL", cfg.BaseURL.String(), "fingerprint", cfg.Fingerprint)
	return client, nil
}

// StartBridge has run events stored in the outbox from now until stop, or
// until a session ends for good, whether a session is up or not. Start it before Recover and stop it only
// once the runtime drained on shutdown, after Run returned: a run that ends
// during the drain still gets its finished update stored. ctx bounds log
// uploads.
func (client *Client) StartBridge(ctx context.Context) (stop func()) {
	client.bridge.Start(ctx)
	return client.bridge.Shutdown
}

// Recover runs at boot, after StartBridge and before Run, and settles the
// station runs the previous daemon left behind. unfinished are the ids of the
// runs it left running or pending (read before boot marked them crashed or
// resumed them). Each station run among them, and each one still waiting for
// its log archive, that has ended gets a finished update unless the outbox
// holds one; one boot resumed and that still goes is tracked, so hello lists
// it. The archives upload after the next welcome.
func (client *Client) Recover(ctx context.Context, unfinished []string) {
	reported := map[string]bool{}
	for _, e := range client.outbox.executions(ctx) {
		reported[e.ExecutionID] = e.Finished
	}
	runs := client.runsToRecover(ctx, unfinished)
	for _, id := range slices.Sorted(maps.Keys(runs)) { // run ids are ULIDs: oldest first
		run := runs[id]
		if !run.Status.IsTerminal() {
			if run = client.resumed(ctx, run); run == nil {
				continue
			}
		}
		if id := executionIDOf(run); !reported[id] {
			reported[id] = true
			client.appendUpdate(executionUpdate(run))
		}
	}
}

// runsToRecover reads the station runs among unfinished and those still
// waiting for their log archive, by run id.
func (client *Client) runsToRecover(ctx context.Context, unfinished []string) map[string]*model.Run {
	// Loaded first: isServiceRun knows a service run by its pending archive.
	pending := client.uploader.LoadPending(ctx)
	runs := map[string]*model.Run{}
	for _, id := range unfinished {
		if run, err := client.deps.RunRepo.GetRun(ctx, id); err == nil && (run.ExecutionID != nil || client.handler.isServiceRun(run)) {
			runs[run.ID] = run
		}
	}
	for _, id := range pending {
		if run, err := client.handler.findRun(ctx, id); err == nil && run != nil {
			runs[run.ID] = run
		}
	}
	return runs
}

// resumed tracks a run boot resumed, so hello lists it, and returns it
// re-read if it has ended since (nil while it goes on). It is tracked before
// the re-read: the runtime stores a run's end before publishing it, so one
// that ends in between, which the bridge drops from the tracker, reads back
// ended here. resumeMu holds the bridge's finished update until the running
// one is stored, so it never lands before it.
func (client *Client) resumed(ctx context.Context, run *model.Run) *model.Run {
	id := executionIDOf(run)
	if run.Status == model.PhaseRunning {
		client.tracker.TrackRunning(id)
	} else {
		client.tracker.Reserve(id)
	}
	client.resumeMu.Lock()
	defer client.resumeMu.Unlock()
	fresh, err := client.deps.RunRepo.GetRun(ctx, run.ID)
	if err == nil && fresh.Status.IsTerminal() {
		client.tracker.Remove(id)
		return fresh
	}
	if err == nil {
		run = fresh
	}
	if run.Status == model.PhaseRunning {
		client.appendUpdate(executionUpdate(run))
	}
	return nil
}

func (client *Client) Run(ctx context.Context) error {
	defer client.watchReloads(ctx)()

	backoff := newReconnectBackoff()
	for {
		if ctx.Err() != nil {
			return nil
		}
		stable, err := client.connectOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if stable {
			backoff.Reset()
		}

		delay, err := reconnectDelay(err, backoff)
		if err != nil {
			// Ended for good: nothing would deliver what the bridge stores.
			client.bridge.Shutdown()
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}
	}
}

// reconnectDelay is how long to wait after a session ended with err, or the
// error that stops the client for good.
func reconnectDelay(err error, retry *backoff.Exponential) (time.Duration, error) {
	goodbye, isGoodbye := errors.AsType[*goodbyeError](err)
	if isGoodbye && goodbye.Code == protocol.GoodbyeCodeDuplicateInstall {
		slog.Error(duplicateInstallHint)
	}
	switch {
	case isGoodbye && !goodbye.Retry:
		slog.Error("station ended the session and asked this daemon not to reconnect; the station integration is stopped until the daemon restarts",
			"code", goodbye.Code, "message", goodbye.Message)
		return 0, err
	case isGoodbye:
		delay := goodbye.delay()
		if delay == 0 {
			delay = retry.Next()
		}
		slog.Info("station ended the session", "code", goodbye.Code, "message", goodbye.Message, "reconnectIn", delay.String())
		return delay, nil
	case errors.Is(err, errMalformedToken):
		slog.Error(err.Error() + "; the station integration is stopped until the daemon restarts")
		return 0, err
	case errors.Is(err, errStationTooOld):
		slog.Error("station too old for this daemon: it does not speak protocol "+Subprotocol+"; upgrade the station", "retryIn", stationTooOldRetry.String())
		return stationTooOldRetry, nil
	}
	if err != nil {
		slog.Warn("station connection attempt ended", "error", err.Error())
	}
	delay := retry.Next()
	slog.Info("reconnecting", "delay", delay.String())
	return delay, nil
}

// connectOnce dials, says hello, and runs the session the station accepts
// until it ends. stable reports the session lasted long enough to reset the
// reconnect backoff: a peer that drops every session at once would otherwise
// turn the exponential curve into a tight loop.
func (client *Client) connectOnce(ctx context.Context) (stable bool, err error) {
	client.probeAvailability(ctx)
	conn, err := client.dial(ctx)
	if err != nil {
		return false, err
	}
	if conn.Subprotocol() != Subprotocol {
		_ = conn.Close(websocket.StatusPolicyViolation, "unsupported protocol")
		return false, errStationTooOld
	}
	conn.SetReadLimit(maxAuthFrameBytes)

	hello := client.buildHello(ctx)
	hsCtx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	ch, err := authenticate(hsCtx, conn, client.config.StationToken)
	var welcome protocol.Welcome
	if err == nil {
		// Plus the GCM tag: the limit is the plaintext's.
		conn.SetReadLimit(maxInboundFrameBytes + psk.TagBytes)
		welcome, err = handshake(hsCtx, ch, hello)
	}
	cancel()
	if err != nil {
		_ = conn.Close(websocket.StatusNormalClosure, "")
		return false, err
	}

	client.syncMu.Lock()
	if welcome.TasksSync == protocol.TasksSyncModeNone {
		client.syncedHash = hello.TasksHash
	} else {
		client.syncedHash = ""
	}
	client.syncMu.Unlock()

	sess := newSession(ctx, client, ch, welcome, hello)
	start := time.Now()
	err = sess.run(ctx)
	return time.Since(start) >= minStableSessionDuration, err
}

// dial opens the socket. It carries no credentials: the token never leaves
// the daemon (see authenticate).
func (client *Client) dial(ctx context.Context) (*websocket.Conn, error) {
	dialCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	conn, _, err := websocket.Dial(dialCtx, client.config.WebSocketURL(), &websocket.DialOptions{
		Subprotocols: []string{Subprotocol},
		// Encrypted frames don't compress. ponytail: log batches travel
		// about 5x larger than with permessage-deflate; compress before
		// sealing if that bandwidth matters.
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		return nil, fmt.Errorf("websocket dial failed: %w", err)
	}
	return conn, nil
}

// handshake sends hello and waits for the station's welcome, both encrypted.
// A goodbye comes back as a *goodbyeError; an unencrypted one is only ever
// retried (see unverifiedGoodbye).
func handshake(ctx context.Context, ch *channel, hello protocol.Hello) (protocol.Welcome, error) {
	frame, err := encodeFrame(protocol.Envelope{Type: typeHello}, hello)
	if err != nil {
		return protocol.Welcome{}, err
	}
	if err := ch.Write(ctx, frame); err != nil {
		return protocol.Welcome{}, fmt.Errorf("send hello: %w", err)
	}
	for {
		payload, err := ch.Read(ctx)
		if plain, ok := errors.AsType[*errPlaintext](err); ok {
			return protocol.Welcome{}, unverifiedGoodbye(plain.payload)
		}
		if err != nil {
			return protocol.Welcome{}, fmt.Errorf("wait for welcome: %w", err)
		}
		var env protocol.Envelope
		if err := json.Unmarshal(payload, &env); err != nil {
			return protocol.Welcome{}, fmt.Errorf("malformed frame before welcome: %w", err)
		}
		switch env.Type {
		case typeWelcome:
			return decodeData[protocol.Welcome](env)
		case typeGoodbye:
			g, err := decodeData[protocol.Goodbye](env)
			if err != nil {
				return protocol.Welcome{}, err
			}
			return protocol.Welcome{}, &goodbyeError{g}
		default:
			// Nothing else may precede welcome; skip it rather than guess.
			slog.Debug("ignoring frame before welcome", "type", env.Type)
		}
	}
}

const (
	// availabilityProbeTimeout bounds the container engine checks before hello.
	availabilityProbeTimeout = 2 * time.Second
	// availabilityReprobeInterval is how often a session re-checks an
	// unavailable container engine (see session.probeLoop).
	availabilityReprobeInterval = time.Minute
)

// probeAvailability re-checks the container engines, so hello reports
// exec.container and exec.compose unavailable on a host without Docker.
func (client *Client) probeAvailability(ctx context.Context) {
	if client.deps.ProbeAvailability == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, availabilityProbeTimeout)
	defer cancel()
	client.handler.setAvailability(client.deps.ProbeAvailability(ctx))
}

// buildHello describes this daemon: identity, features, catalog hash, the
// station-declared services it holds and every execution it still owns.
func (client *Client) buildHello(ctx context.Context) protocol.Hello {
	hash := client.taskCatalog().Hash
	return protocol.Hello{
		InstallID:  client.config.InstallID,
		Agent:      client.agentInfo(),
		Features:   client.features(),
		TasksHash:  hash,
		Services:   client.stationServices(),
		Executions: client.tracker.Inventory(client.outbox.executions(ctx)),
	}
}

// attach makes sess the session live sends go to.
func (client *Client) attach(sess *session) {
	client.mu.Lock()
	first := !client.everSeen
	client.session, client.everSeen = sess, true
	client.mu.Unlock()
	if first && client.deps.OnConnected != nil {
		client.deps.OnConnected()
	}
	if client.deps.OnWelcome != nil {
		client.deps.OnWelcome(sess.params.runnerID)
	}
}

func (client *Client) detach(sess *session) {
	client.mu.Lock()
	defer client.mu.Unlock()
	if client.session == sess {
		client.session = nil
	}
}

// current returns the attached session, nil while disconnected.
func (client *Client) current() *session {
	client.mu.Lock()
	defer client.mu.Unlock()
	return client.session
}

// requestUploads asks the station for upload targets over the attached
// session. It fails at once with errSessionClosed while disconnected; the
// caller retries after the next welcome.
func (client *Client) requestUploads(ctx context.Context, req protocol.UploadRequest) (protocol.UploadRequestResult, error) {
	sess := client.current()
	if sess == nil {
		return protocol.UploadRequestResult{}, errSessionClosed
	}
	env, err := sess.command(ctx, typeUploadRequest, req)
	if err != nil {
		return protocol.UploadRequestResult{}, err
	}
	return decodeResult[protocol.UploadRequestResult](env)
}

// watchReloads reacts to tasks.changed (a `runwisp reload`, or a service
// starting or stopping): it re-syncs the catalog when its hash changed and
// tells the station about changed features or name. Returns the stop func.
func (client *Client) watchReloads(ctx context.Context) (stop func()) {
	unsubscribe := client.deps.EventBus.Subscribe(events.EventTasksChanged, func(events.Event) {
		select {
		case client.reloadCh <- struct{}{}:
		default: // one is already pending; it reads the latest state
		}
	})
	loopCtx, cancel := context.WithCancel(ctx)
	go func() {
		defer crashguard.Guard()
		for {
			select {
			case <-loopCtx.Done():
				return
			case <-client.reloadCh:
				if sess := client.current(); sess != nil {
					sess.sendAgentUpdateIfChanged()
					sess.rescanServices()
					client.syncTasks(sess)
				}
			}
		}
	}()
	return func() {
		unsubscribe()
		cancel()
	}
}

// syncTasks sends tasks:sync when the catalog differs from the one the
// station has. A retryable failure (or no result in time) is retried with
// backoff while the session lasts, each try with the catalog as it is then.
// Any other failure is only logged: the next hello carries the hash again and
// the station asks for the catalog then.
func (client *Client) syncTasks(sess *session) {
	retry := newTasksSyncBackoff()
	for {
		again, err := client.trySyncTasks(sess)
		if !again {
			if err != nil && sess.ctx.Err() == nil {
				slog.Warn("task sync failed; the next reconnect retries", "error", err.Error())
			}
			return
		}
		delay := retry.Next()
		slog.Warn("task sync failed; retrying", "error", err.Error(), "retryIn", delay.String())
		select {
		case <-sess.ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// trySyncTasks sends the catalog once, unless the station has it. again
// reports a failure worth retrying in this session.
func (client *Client) trySyncTasks(sess *session) (again bool, err error) {
	client.syncMu.Lock()
	defer client.syncMu.Unlock()
	catalog := client.taskCatalogLocked()
	if catalog.Hash == client.syncedHash {
		return false, nil
	}
	warnPastBounds(catalog.Tasks)
	ctx, cancel := context.WithTimeout(sess.ctx, tasksSyncTimeout)
	defer cancel()
	env, err := sess.command(ctx, typeTasksSync, catalog)
	if err == nil {
		var summary protocol.TasksSyncResult
		if summary, err = decodeResult[protocol.TasksSyncResult](env); err == nil {
			client.syncedHash = catalog.Hash
			slog.Info("task catalog synced", "added", summary.Added, "updated", summary.Updated, "removed", summary.Removed, "total", summary.Total)
			return false, nil
		}
	}
	se, isStation := errors.AsType[*StationError](err)
	return isStation && se.Retryable && sess.ctx.Err() == nil, err
}

// taskCatalog returns the tasks:sync payload.
func (client *Client) taskCatalog() protocol.TasksSync {
	client.syncMu.Lock()
	defer client.syncMu.Unlock()
	return client.taskCatalogLocked()
}

func (client *Client) taskCatalogLocked() protocol.TasksSync {
	catalog := protocol.TasksSync{Tasks: buildTaskDefinitions(client.snapshotForSync(), client.daemonZone())}
	catalog.Hash = tasksHash(catalog)
	return catalog
}

// daemonZone is the zone tasks without their own timezone are synced in. The
// station loads it with time.LoadLocation, so an empty or unloadable name
// (never produced by config load, which resolves the host zone to an IANA
// name) falls back to UTC, with one warning per distinct bad value. Callers
// hold syncMu.
func (client *Client) daemonZone() string {
	if client.deps.Timezone == nil {
		return "UTC"
	}
	name := client.deps.Timezone()
	if _, err := time.LoadLocation(name); err == nil && name != "" && name != "Local" {
		return name
	}
	if client.warnedZone != name {
		client.warnedZone = name
		slog.Warn("daemon timezone is not an IANA name the station can load; syncing schedules in UTC", "timezone", name)
	}
	return "UTC"
}

// snapshotForSync builds what tasks:sync reports: the TOML tasks plus every
// supervised service the task manager holds that the TOML doesn't cover.
// Station-declared services (service:apply) are not catalog: hello reports
// them (stationServices), so applying one never changes the catalog hash.
// One-shot station executions are left out by the ListServiceTasks filter:
// they are never a live task on this runner.
func (client *Client) snapshotForSync() map[string]*model.Task {
	snapshot := map[string]*model.Task{}
	if client.deps.LocalTasks != nil {
		for name, task := range client.deps.LocalTasks.Snapshot() {
			if task != nil {
				snapshot[name] = task
			}
		}
	}
	for _, svc := range client.deps.TaskManager.ListServiceTasks() {
		if svc == nil || svc.StationTaskID != "" {
			continue
		}
		if _, ok := snapshot[svc.Name]; !ok {
			snapshot[svc.Name] = svc
		}
	}
	return snapshot
}

// stationServices is the taskId of every station-declared service this
// install holds, sorted, for hello: the station removes the ones it no
// longer has.
func (client *Client) stationServices() []string {
	services := []string{}
	for _, svc := range client.deps.TaskManager.ListServiceTasks() {
		if svc != nil && svc.StationTaskID != "" {
			services = append(services, svc.StationTaskID)
		}
	}
	slices.Sort(services)
	return services
}

// serviceRef is how a service is named on the wire: exactly one of taskID (a
// service the station declared) and taskName (one from runwisp.toml).
type serviceRef struct{ taskID, taskName string }

// serviceRefOf names the service registered as name. A station-declared
// service isn't registered again until the station re-applies it after a
// daemon restart, so an update for its run read back from before then has
// only the "station-" name (stationTaskName) to go by, and that prefix is
// taken off.
func (client *Client) serviceRefOf(name string) serviceRef {
	if task, ok := client.deps.TaskManager.GetTask(name); ok {
		if task.StationTaskID != "" {
			return serviceRef{taskID: task.StationTaskID}
		}
		return serviceRef{taskName: name}
	}
	if id, ok := strings.CutPrefix(name, stationTaskPrefix); ok {
		return serviceRef{taskID: id}
	}
	return serviceRef{taskName: name}
}

// appendUpdate stores an execution update for delivery, naming a service
// run's task the way the station knows it.
func (client *Client) appendUpdate(update *protocol.ExecutionUpdate) {
	if update != nil && update.TaskName != "" {
		ref := client.serviceRefOf(update.TaskName)
		update.TaskID, update.TaskName = ref.taskID, ref.taskName
	}
	client.outbox.append(update)
}

// goodbyeError ends a session the station closed with goodbye.
type goodbyeError struct{ protocol.Goodbye }

func (g *goodbyeError) Error() string {
	return fmt.Sprintf("station said goodbye: %s: %s", g.Code, g.Message)
}

// maxRetryAfter caps a goodbye's retryAfterMs, the spec's maximum.
const maxRetryAfter = time.Hour

// delay is how long to wait before reconnecting: retryAfterMs (at most
// maxRetryAfter) plus jitter, or with retrySpread a random time in [0,
// retryAfterMs] so a fleet spreads out. 0 means the station named no wait;
// the normal backoff applies.
func (g *goodbyeError) delay() time.Duration {
	after := min(time.Duration(g.RetryAfterMs)*time.Millisecond, maxRetryAfter)
	if after <= 0 {
		return 0
	}
	if g.RetrySpread {
		return rand.N(after + 1)
	}
	return after + rand.N(time.Duration(float64(after)*reconnectJitterFraction)+1)
}
