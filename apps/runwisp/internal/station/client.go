// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package station is the optional outbound control plane, off by default. It
// reconnects with backoff, never blocks a run, and speaks only the generated
// protocol types. The station can run TOML tasks; ad-hoc runs need
// RUNWISP_ALLOW=station-dispatch and upgrades station-upgrade.
package station

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/http"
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
	handshakeTimeout = 20 * time.Second
	// stationTooOldRetry is how long the daemon waits before trying again a
	// station that doesn't speak this protocol: it won't until it's upgraded.
	stationTooOldRetry = 5 * time.Minute
	tasksSyncTimeout   = 30 * time.Second
)

var errStationTooOld = errors.New("station too old for this daemon: it does not speak protocol " + Subprotocol)

type Dependencies struct {
	TaskManager       TaskRunner
	RunRepo           ExternalRunGetter
	PendingUploadRepo storage.PendingLogUploadRepository
	Outbox            storage.StationOutboxRepository
	EventBus          events.Subscriber
	LocalTasks        *runtime.TaskRegistry
	LogDir            string
	Availability      executor.Availability
	// ProbeAvailability is Availability with the container engines checked again;
	// nil keeps Availability.
	ProbeAvailability func(ctx context.Context) executor.Availability
	OnConnected       func()
	// OnWelcome gets the station's id for this runner on every welcome
	// (empty when the station left it out).
	OnWelcome func(runnerID string)
	// Timezone returns the live [daemon] timezone (an IANA name), the zone synced
	// schedules default to. nil or an unloadable name falls back to UTC.
	Timezone func() string
	// RequestRestart answers agent:restart. nil means the daemon can't restart
	// itself.
	RequestRestart func() error
	// CanRestart reports why agent:restart would be refused, nil when it wouldn't.
	CanRestart func() error
	// Upgrade installs a release tag over the running binary and returns the
	// restart onto it, run once the result is on the wire.
	Upgrade func(ctx context.Context, tag string) (restart func(), err error)
	// CanUpgrade reports why agent:upgrade would be refused, nil when it wouldn't.
	// A nil func means upgrades are unsupported.
	CanUpgrade func() error
	// UsageChunks returns a run's CPU and memory history so far; it only ever grows
	// at the end. nil means the feature is unsupported.
	UsageChunks func(ctx context.Context, runID string) ([]model.UsageChunk, error)
	// UsageHistory is the machine history; nil means the feature is unsupported.
	UsageHistory UsageHistory
	SystemStats  func() model.SystemStats
	InstanceName func() string
	Now          func() time.Time
}

type Client struct {
	config Config
	deps   Dependencies

	handler      *InboundHandler
	tracker      *ExecutionTracker
	outbox       *outbox
	uploader     *LogUploader
	bridge       *EventBridge
	startedAt    time.Time
	reprobeEvery time.Duration

	mu       sync.Mutex
	session  *session // the session past welcome; nil while disconnected
	everSeen bool     // a session reached welcome at least once

	// syncMu serialises task syncs, so a stale catalog never lands after a newer
	// one. It guards syncedHash, the catalog the station has.
	syncMu     sync.Mutex
	syncedHash string
	warnedZone string // last invalid daemon zone already warned about; guarded by syncMu
	reloadCh   chan struct{}
	upgradeMu  sync.Mutex
	// resumeMu orders the bridge's updates after Recover's for a resumed run.
	resumeMu  sync.Mutex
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

// StartBridge stores run events in the outbox, connected or not, until stop or
// until a session ends for good. Start it before Recover and stop it only after
// the shutdown drain, so runs ending then still get their finished update. ctx
// bounds log uploads.
func (client *Client) StartBridge(ctx context.Context) (stop func()) {
	client.bridge.Start(ctx)
	return client.bridge.Shutdown
}

// Recover settles at boot, before Run, the station runs the previous daemon
// left behind. unfinished are the runs left running or pending, read before
// boot marked them crashed or resumed them. Ended ones get a finished update
// unless the outbox holds one; resumed ones are tracked, so hello lists them.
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

// resumed tracks a run boot resumed, and returns it only if it has ended since.
// Tracked before the re-read, so an end the bridge sees in between isn't
// missed. resumeMu holds back the finished update until the running one is
// stored.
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
			// Nothing would deliver what the bridge stores from here on.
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

// connectOnce runs one session until it ends. stable means it lasted long
// enough to reset the reconnect backoff; otherwise a peer that drops every
// session at once would turn the backoff into a tight loop.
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

// orgHeader names the org on the upgrade request. Nothing vouches for it:
// auth:init is what counts.
const orgHeader = "RunWisp-Org"

// dial opens the socket. It carries no credentials: the token never leaves the
// daemon.
func (client *Client) dial(ctx context.Context) (*websocket.Conn, error) {
	dialCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	header := http.Header{}
	if org, ok := psk.TokenOrg(client.config.StationToken); ok {
		header.Set(orgHeader, org)
	}
	conn, _, err := websocket.Dial(dialCtx, client.config.WebSocketURL(), &websocket.DialOptions{
		HTTPHeader:   header,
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

// handshake sends hello and waits for welcome, both encrypted. A goodbye comes
// back as a *goodbyeError.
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
	availabilityProbeTimeout    = 2 * time.Second
	availabilityReprobeInterval = time.Minute
)

func (client *Client) probeAvailability(ctx context.Context) {
	if client.deps.ProbeAvailability == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, availabilityProbeTimeout)
	defer cancel()
	client.handler.setAvailability(client.deps.ProbeAvailability(ctx))
}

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

func (client *Client) current() *session {
	client.mu.Lock()
	defer client.mu.Unlock()
	return client.session
}

// requestUploads asks the station for upload targets. While disconnected it
// fails at once with errSessionClosed; the caller retries after the next
// welcome.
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

// watchReloads re-syncs the catalog when a reload or a service change altered
// its hash, and tells the station about changed features or name.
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

// syncTasks sends the catalog when the station's differs. A retryable failure
// is retried with backoff while the session lasts, each time with the current
// catalog. Any other is only logged: the next hello carries the hash again.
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

// trySyncTasks sends the catalog once, unless the station has it. again means
// the failure is worth retrying in this session.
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

// daemonZone is the zone tasks without their own timezone sync in. The station
// uses time.LoadLocation, so a name that doesn't load falls back to UTC, with
// one warning per bad value. Callers hold syncMu.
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

// snapshotForSync returns the TOML tasks plus the supervised services the TOML
// doesn't cover. Station-declared services are left out, so applying one never
// changes the catalog hash.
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

// stationServices lists, sorted, the taskId of every station-declared service
// held here. The station removes the ones it no longer has.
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

// serviceRef names a service on the wire by exactly one of taskID (declared by
// the station) and taskName (from runwisp.toml).
type serviceRef struct{ taskID, taskName string }

// serviceRefOf names a service for the station. After a restart a
// station-declared service isn't registered until it is applied again, so its
// old runs are recognised by the "station-" prefix of their name.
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

func (client *Client) appendUpdate(update *protocol.ExecutionUpdate) {
	if update != nil && update.TaskName != "" {
		ref := client.serviceRefOf(update.TaskName)
		update.TaskID, update.TaskName = ref.taskID, ref.taskName
	}
	client.outbox.append(update)
}

type goodbyeError struct{ protocol.Goodbye }

func (g *goodbyeError) Error() string {
	return fmt.Sprintf("station said goodbye: %s: %s", g.Code, g.Message)
}

const maxRetryAfter = time.Hour

// delay is how long to wait before reconnecting: retryAfterMs plus jitter, or
// with retrySpread a random part of it so a fleet spreads out. 0 means the
// station named no wait and the normal backoff applies.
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
