// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime"
	"github.com/runwisp/runwisp/apps/runwisp/internal/station/psk"
	"github.com/runwisp/runwisp/apps/runwisp/internal/station/stationtest"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil/await"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSession_HelloDescribesTheDaemon(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	h.runner.tasks["station-svc1"] = &model.Task{Name: "station-svc1", StationTaskID: "svc1", Kind: model.KindService, Run: "serve"}
	h.run(t)

	hello := stationtest.Decode[protocol.Hello](t, st, "hello", nil)
	assert.Equal(t, []string{"svc1"}, hello.Services)
	assert.Equal(t, []string{""}, st.Tokens(), "the token never crosses the wire")
	init := stationtest.Decode[protocol.AuthInit](t, st, "auth:init", nil)
	assert.Equal(t, "org1", init.Org)
	assert.Equal(t, "org1", st.OrgHeader())
	assert.Equal(t, psk.TokenHash(stationtest.Token), init.Token)
	assert.Empty(t, st.Extensions(), "encrypted frames do not compress")
	assert.Equal(t, "install-1", hello.InstallID)
	assert.Equal(t, "1.2.3", hello.Agent.Version)
	assert.NotEmpty(t, hello.Agent.Os)
	assert.Equal(t, []protocol.InventoryEntry{}, hello.Executions)
	assert.NotEmpty(t, hello.TasksHash)
	assert.Equal(t, &protocol.FeatureStatus{State: protocol.FeatureStateAvailable}, hello.Features["exec.shell"])
	assert.Equal(t, protocol.FeatureStateUnavailable, hello.Features["exec.container"].State)
	assert.Equal(t, protocol.FeatureStateUnavailable, hello.Features["agent.restart"].State)
	assert.Equal(t, protocol.FeatureStateUnavailable, hello.Features["agent.upgrade"].State)
	assert.Equal(t, &protocol.FeatureStatus{State: protocol.FeatureStateAvailable}, hello.Features["exec.secrets"])
	assert.Len(t, hello.Features, 8)
}

// Container engines are probed before hello: a host without Docker reports
// exec.container unavailable with the reason, and dispatch follows suit.
func TestSession_HelloReportsProbedContainerEngines(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	h.client.deps.ProbeAvailability = func(context.Context) executor.Availability {
		return executor.Availability{
			Shell:     executor.BackendStatus{Available: true},
			Container: executor.BackendStatus{Reason: "docker backend unavailable: no Docker or Podman daemon found"},
			Compose:   executor.BackendStatus{Available: true},
		}
	}
	h.run(t)

	hello := stationtest.Decode[protocol.Hello](t, st, "hello", nil)
	assert.Equal(t, &protocol.FeatureStatus{State: protocol.FeatureStateUnavailable, Reason: "docker backend unavailable: no Docker or Podman daemon found"}, hello.Features["exec.container"])
	assert.Equal(t, &protocol.FeatureStatus{State: protocol.FeatureStateAvailable}, hello.Features["exec.compose"])
	assert.False(t, h.client.handler.liveAvailability().Container.Available)
}

// A container engine that comes up after the daemon is picked up within the
// session and reported with agent:update.
func TestSession_UnavailableEngineIsReprobed(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	var up atomic.Bool
	h.client.reprobeEvery = 10 * time.Millisecond
	h.client.deps.ProbeAvailability = func(context.Context) executor.Availability {
		avail := executor.Availability{Shell: executor.BackendStatus{Available: true}, Compose: executor.BackendStatus{Policy: true}}
		avail.Container = executor.BackendStatus{Available: up.Load(), Reason: "no Docker"}
		return avail
	}
	h.start(t)
	assert.Equal(t, protocol.FeatureStateUnavailable, h.client.features()["exec.container"].State)

	up.Store(true)
	update := stationtest.Decode[protocol.AgentUpdate](t, st, "agent:update", nil)
	assert.Equal(t, protocol.FeatureStateAvailable, update.Features["exec.container"].State)
}

func TestSession_StationWithoutV1IsTooOld(t *testing.T) {
	st := stationtest.New(t)
	st.NoSubprotocol = true
	h := newHarness(t, st, nil)

	_, err := h.client.connectOnce(t.Context())
	require.ErrorIs(t, err, errStationTooOld)
	assert.Zero(t, st.Count("hello"), "nothing is sent to a station that doesn't speak v1")
}

// A goodbye that arrives before the channel is keyed is unauthenticated:
// whatever it asks, the daemon retries on its own backoff, so a man in the
// middle can't stop it for good.
func TestSession_UnencryptedGoodbyeIsOnlyRetried(t *testing.T) {
	st := stationtest.New(t)
	st.PlainGoodbye = &protocol.Goodbye{Code: protocol.GoodbyeCodeDisabled, Retry: false, RetryAfterMs: 3_600_000}
	h := newHarness(t, st, nil)

	_, err := h.client.connectOnce(t.Context())
	goodbye, ok := errors.AsType[*goodbyeError](err)
	require.True(t, ok, "got %v", err)
	assert.True(t, goodbye.Retry)
	assert.Zero(t, goodbye.RetryAfterMs)
	delay, err := reconnectDelay(err, newReconnectBackoff())
	require.NoError(t, err, "the integration keeps going")
	assert.Less(t, delay, time.Hour)
	assert.Zero(t, st.Count("hello"), "hello never went out unencrypted")
}

// A daemon holding the wrong token can't prove it: the station refuses it
// and no hello reaches it.
func TestSession_WrongTokenIsRefused(t *testing.T) {
	st := stationtest.New(t)
	st.Token = "rwrun_MPX3UVciPCTw0uZzfgC2lC0vvMRP3kndjYl9UhxyVha6QA"
	h := newHarness(t, st, nil)

	_, err := h.client.connectOnce(t.Context())
	goodbye, ok := errors.AsType[*goodbyeError](err)
	require.True(t, ok, "got %v", err)
	assert.Equal(t, protocol.GoodbyeCodeUnauthorized, goodbye.Code)
	assert.Zero(t, st.Count("hello"))
}

// A malformed token can't authenticate: nothing is sent, and the
// integration stops.
func TestSession_MalformedTokenStopsTheIntegration(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	h.client.config.StationToken = "rwrun_org1.runner1.secret"

	_, err := h.client.connectOnce(t.Context())
	require.ErrorIs(t, err, errMalformedToken)
	assert.Zero(t, st.Count("auth:init"))
	_, err = reconnectDelay(err, newReconnectBackoff())
	assert.ErrorIs(t, err, errMalformedToken)
}

func TestSession_UnknownCommandIsUnsupported(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	h.start(t)

	// A non-command type the daemon doesn't know is ignored, and the session
	// carries on.
	st.Send(t, "future:notice", "", map[string]any{"x": 1})
	id := st.Command(t, "future:command", map[string]any{})
	res := st.Result(t, id, nil)
	assert.False(t, res.Ok)
	require.NotNil(t, res.Error)
	assert.Equal(t, protocol.ErrorCodeUnsupported, res.Error.Code)
	assert.False(t, res.Error.Retryable)

	id = st.Command(t, "service:control", protocol.ServiceControl{TaskID: "web", Action: protocol.ServiceActionStart})
	assert.True(t, st.Result(t, id, nil).Ok, "the session carries on")
}

// A command whose id is past the spec's 128 bytes gets no result (it would
// have to echo the id); the session carries on.
func TestSession_OversizedCommandIDIsDropped(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	h.start(t)

	st.Send(t, "future:command", strings.Repeat("x", 129), map[string]any{})
	id := st.Command(t, "future:command", map[string]any{})
	// Frames are handled in order, so a result for the first would come first.
	assert.Equal(t, id, st.Wait(t, "result", nil).ReplyTo, "the first result answers the second command")
}

func TestSession_RequiresMissingFeatureIsUnsupported(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	h.start(t)

	dispatch := protocol.ExecutionDispatch{ExecutionID: "e1", Spec: []byte(`{"type":"container","script":"echo hi","baseImage":"alpine"}`)}
	for _, feature := range []string{"exec.container", "exec.teleport"} {
		id := st.Command(t, "execution:dispatch", dispatch, feature)
		res := st.Result(t, id, nil)
		require.NotNil(t, res.Error, feature)
		assert.Equal(t, protocol.ErrorCodeUnsupported, res.Error.Code, feature)
		assert.Contains(t, res.Error.Message, feature)
	}
	assert.Empty(t, h.runner.triggered, "a refused command does nothing")
}

func TestSession_DispatchIsIdempotent(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	h.runner.trigRun = &model.Run{ID: "r1"}
	h.start(t)

	spec := []byte(`{"type":"shell","script":"echo hi"}`)
	id := st.Command(t, "execution:dispatch", protocol.ExecutionDispatch{ExecutionID: "e1", TaskID: "t1", Spec: spec, LogUpload: protocol.LogUploadArchive}, "exec.shell")
	assert.True(t, st.Result(t, id, nil).Ok)
	assert.Equal(t, []string{"e1"}, h.runner.triggeredIDs())

	// A re-sent dispatch is accepted again without a second run.
	id = st.Command(t, "execution:dispatch", protocol.ExecutionDispatch{ExecutionID: "e1", TaskID: "t1", Spec: spec, LogUpload: protocol.LogUploadArchive})
	assert.True(t, st.Result(t, id, nil).Ok)
	assert.Equal(t, []string{"e1"}, h.runner.triggeredIDs())
}

func TestSession_TasksSyncWhenStationLacksTheCatalog(t *testing.T) {
	st := stationtest.New(t)
	st.Welcome.TasksSync = protocol.TasksSyncModeFull
	h := newHarness(t, st, nil)
	h.start(t)

	sync := stationtest.Decode[protocol.TasksSync](t, st, "tasks:sync", nil)
	assert.NotEmpty(t, sync.Hash)
	assert.Equal(t, []protocol.TaskDefinition{}, sync.Tasks)
}

func TestSession_ReloadSendsAgentUpdateAndTasksSync(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	registry := runtime.NewTaskRegistry(nil)
	h.client.deps.LocalTasks = registry
	h.client.handler.localTasks = registry
	h.start(t)

	registry.Set(&model.Task{Name: "backup", Run: "echo backup", ManualTrigger: true})
	h.bus.Publish(events.EventTasksChanged, nil)

	update := stationtest.Decode[protocol.AgentUpdate](t, st, "agent:update", nil)
	assert.Equal(t, protocol.FeatureStateAvailable, update.Features["exec.config"].State, "the first TOML task makes config dispatch available")
	sync := stationtest.Decode[protocol.TasksSync](t, st, "tasks:sync", nil)
	require.Len(t, sync.Tasks, 1)
	assert.Equal(t, "backup", sync.Tasks[0].Name)
}

func TestSession_ServiceStatusAfterWelcome(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	h.runner.tasks["web"] = &model.Task{Name: "web", Kind: model.KindService, Run: "serve"}
	h.runner.snapshot = model.ServiceSnapshot{TaskName: "web", State: model.ServiceRunning, DesiredInstances: 1, RunningInstances: 1,
		Instances: []model.ServiceInstanceStatus{{Index: 0, State: model.ServiceInstanceRunning, RunID: "r1"}}}
	h.runner.snapshotOK = true
	h.start(t)

	status := stationtest.Decode[protocol.ServiceStatus](t, st, "service:status", nil)
	assert.Equal(t, "web", status.TaskName)
	assert.Empty(t, status.TaskID)
	assert.Equal(t, protocol.ServiceStateRunning, status.State)
	assert.Equal(t, []protocol.ServiceInstance{{Instance: 0, State: protocol.ServiceInstanceStateRunning, ExecutionID: "r1"}}, status.Instances)
}

// A service the station removes gets one last status, removed, so the
// station stops showing its last state.
func TestSession_ServiceStatusRemoved(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	name := "station-svc1"
	h.runner.tasks[name] = &model.Task{Name: name, StationTaskID: "svc1", Kind: model.KindService, Run: "serve"}
	h.runner.snapshot = model.ServiceSnapshot{TaskName: name, State: model.ServiceStopped, DesiredInstances: 1,
		Instances: []model.ServiceInstanceStatus{{Index: 0, State: model.ServiceInstanceStopped}}}
	h.runner.snapshotOK = true
	h.start(t)
	require.Equal(t, protocol.ServiceStateStopped, stationtest.Decode[protocol.ServiceStatus](t, st, "service:status", nil).State)

	id := st.Command(t, "service:remove", protocol.ServiceRemove{TaskID: "svc1"})
	require.Nil(t, st.Result(t, id, nil).Error)
	status := stationtest.Decode(t, st, "service:status", func(s protocol.ServiceStatus) bool { return s.State != protocol.ServiceStateStopped })
	assert.Equal(t, protocol.ServiceStatus{TaskID: "svc1", State: protocol.ServiceStateRemoved, Instances: []protocol.ServiceInstance{}}, status)
}

func TestSession_StatsFollowWelcome(t *testing.T) {
	st := stationtest.New(t)
	st.Welcome.StatsIntervalMs = 10
	h := newHarness(t, st, nil)
	h.client.deps.SystemStats = func() model.SystemStats { return model.SystemStats{CPUCores: 4, MemTotal: 1 << 20, MemUsed: 1 << 19} }
	h.start(t)

	stats := stationtest.Decode[protocol.AgentStats](t, st, "agent:stats", nil)
	require.NotNil(t, stats.Host)
	require.NotNil(t, stats.Daemon)
	assert.Equal(t, 4, stats.Host.CpuCores)
	// No host backend: the memory is the daemon's heap, so none is sent.
	assert.Nil(t, stats.Host.Load1)
	assert.Nil(t, stats.Host.CpuPercent)
	assert.Zero(t, stats.Host.MemTotalBytes)
}

// The outbox survives a daemon restart: an update the station never acked is
// reported in hello and sent again with the same seq, and seqs keep growing
// after the acked rows are gone.
func TestOutbox_ResentAfterRestartUntilAcked(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "runwisp.db")
	db := openDB(t, dbPath)

	st := stationtest.New(t)
	h := newHarness(t, st, db)
	h.start(t)
	publishRun(h.bus, events.EventRunCompleted, finishedRun("e1", "t"))
	first := stationtest.Decode[protocol.ExecutionUpdate](t, st, "execution:update", nil)
	assert.Equal(t, int64(1), first.Seq)
	assert.Equal(t, protocol.ExecutionStatusFinished, first.Status)
	h.stop()
	require.NoError(t, db.Close())

	// The daemon restarts on the same database; the station acks this time.
	db = openDB(t, dbPath)
	st2 := stationtest.New(t)
	st2.AutoAck = true
	h2 := newHarness(t, st2, db)
	h2.run(t)
	hello := stationtest.Decode[protocol.Hello](t, st2, "hello", nil)
	assert.Equal(t, []protocol.InventoryEntry{{ExecutionID: "e1", Status: protocol.ExecutionStatusFinished}}, hello.Executions)

	again := stationtest.Decode[protocol.ExecutionUpdate](t, st2, "execution:update", nil)
	assert.Equal(t, first, again)
	require.Eventually(t, func() bool {
		rows, err := db.ListOutboxUpdates(context.Background(), 0, 10)
		return err == nil && len(rows) == 0
	}, stationtest.WaitTimeout, 10*time.Millisecond, "the ack deletes the update")

	publishRun(h2.bus, events.EventRunCompleted, finishedRun("e2", "t"))
	next := stationtest.Decode[protocol.ExecutionUpdate](t, st2, "execution:update", func(u protocol.ExecutionUpdate) bool { return u.ExecutionID == "e2" })
	assert.Equal(t, int64(2), next.Seq)
}

func TestGoodbye_NoRetryStopsTheIntegration(t *testing.T) {
	st := stationtest.New(t)
	st.Goodbye = &protocol.Goodbye{Code: protocol.GoodbyeCodeRevoked, Message: "token revoked", Retry: false}
	h := newHarness(t, st, nil)

	h.client.StartBridge(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.client.Run(t.Context()) }()
	err := await.Recv(t, done, stationtest.WaitTimeout, "Run kept going after goodbye{retry:false}")
	g, ok := errors.AsType[*goodbyeError](err)
	require.True(t, ok, "Run returns the goodbye: %v", err)
	assert.Equal(t, protocol.GoodbyeCodeRevoked, g.Code)
	// The station records hello after reacting to it: wait for the record.
	st.Wait(t, "hello", nil)
	assert.Equal(t, 1, st.Count("hello"), "no reconnect")

	publishRun(h.bus, events.EventRunCompleted, finishedRun("e1", "job"))
	assert.Empty(t, outboxed(t, h), "the outbox no longer grows")
}

func TestGoodbye_Delay(t *testing.T) {
	for range 50 {
		d := (&goodbyeError{protocol.Goodbye{Code: protocol.GoodbyeCodeDraining, Retry: true, RetrySpread: true, RetryAfterMs: 1000}}).delay()
		assert.True(t, d >= 0 && d <= time.Second, "retrySpread spreads reconnects over [0, retryAfterMs]: %s", d)

		d = (&goodbyeError{protocol.Goodbye{Code: protocol.GoodbyeCodeDraining, Retry: true, RetryAfterMs: 1000}}).delay()
		assert.True(t, d >= time.Second && d <= 1200*time.Millisecond, "without retrySpread, draining waits at least retryAfterMs: %s", d)

		d = (&goodbyeError{protocol.Goodbye{Code: protocol.GoodbyeCodeDuplicateInstall, Retry: true, RetryAfterMs: 1000}}).delay()
		assert.True(t, d >= time.Second && d <= 1200*time.Millisecond, "other codes wait at least retryAfterMs: %s", d)
	}
	assert.Zero(t, (&goodbyeError{protocol.Goodbye{Code: "brand_new_code", Retry: true}}).delay(), "no retryAfterMs: the normal backoff applies")
	d := (&goodbyeError{protocol.Goodbye{Code: protocol.GoodbyeCodeOverloaded, Retry: true, RetryAfterMs: 1 << 40}}).delay()
	assert.True(t, d >= maxRetryAfter && d <= maxRetryAfter*6/5, "capped at an hour: %s", d)
}

// Intervals under the spec's minimum are raised to it.
func TestParamsFromWelcome_RaisesSmallIntervals(t *testing.T) {
	p := paramsFromWelcome(protocol.Welcome{StatsIntervalMs: 5, Heartbeat: &protocol.Heartbeat{IntervalMs: 1, TimeoutMs: 10}})
	assert.Equal(t, minInterval, p.statsInterval)
	assert.Equal(t, minInterval, p.heartbeatInterval)
	assert.Equal(t, minInterval, p.heartbeatTimeout)
	assert.Zero(t, paramsFromWelcome(protocol.Welcome{}).statsInterval, "absent: no stats")
}

func TestAgentRestart_ReplyThenRestart(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	restarted := make(chan struct{})
	h.client.deps.RequestRestart = func() error { close(restarted); return nil }
	var allowed atomic.Bool
	h.client.deps.CanRestart = func() error {
		if !allowed.Load() {
			return errors.New("not under a service manager")
		}
		return nil
	}
	h.start(t)

	id := st.Command(t, "agent:restart", struct{}{})
	res := st.Result(t, id, nil)
	require.NotNil(t, res.Error)
	assert.Equal(t, protocol.ErrorCodeUnsupported, res.Error.Code, "the host can't, so unsupported")
	assert.Contains(t, res.Error.Message, "service manager")

	allowed.Store(true)
	id = st.Command(t, "agent:restart", struct{}{}, "agent.restart")
	assert.True(t, st.Result(t, id, nil).Ok)
	await.Recv(t, restarted, stationtest.WaitTimeout, "no restart after the ok")
}

func TestAgentUpgrade(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	installed := make(chan string, 1)
	restarted := make(chan struct{})
	h.client.deps.Upgrade = func(_ context.Context, tag string) (func(), error) {
		installed <- tag
		return func() { close(restarted) }, nil
	}
	var optedIn atomic.Bool
	h.client.deps.CanUpgrade = func() error {
		if !optedIn.Load() {
			return DisabledError{Reason: "station upgrades disabled"}
		}
		return nil
	}
	h.start(t)

	id := st.Command(t, "agent:upgrade", protocol.AgentUpgrade{Version: "v1.3.0"})
	res := st.Result(t, id, nil)
	require.NotNil(t, res.Error)
	assert.Equal(t, protocol.ErrorCodeForbidden, res.Error.Code)

	optedIn.Store(true)
	id = st.Command(t, "agent:upgrade", protocol.AgentUpgrade{Version: "main"})
	res = st.Result(t, id, nil)
	require.NotNil(t, res.Error)
	assert.Equal(t, protocol.ErrorCodeInvalid, res.Error.Code)

	// The tag lands in the download path, so only a full semver may pass.
	id = st.Command(t, "agent:upgrade", protocol.AgentUpgrade{Version: "1.0.0-x/../../../evil/repo/releases/download/v9"})
	res = st.Result(t, id, nil)
	require.NotNil(t, res.Error)
	assert.Equal(t, protocol.ErrorCodeInvalid, res.Error.Code)

	id = st.Command(t, "agent:upgrade", protocol.AgentUpgrade{Version: "1.3.0"}, "agent.upgrade")
	assert.True(t, st.Result(t, id, nil).Ok)
	await.Recv(t, restarted, stationtest.WaitTimeout, "no restart after the upgrade")
	assert.Equal(t, "v1.3.0", <-installed)
}

func TestMissingFeatures(t *testing.T) {
	h := newHarness(t, stationtest.New(t), nil)
	h.client.handler.availability = executor.Availability{Shell: executor.BackendStatus{Available: true}}
	h.client.handler.availability.Container = executor.BackendStatus{Policy: true, Reason: "station dispatch disabled"}
	require.NoError(t, h.client.missingFeatures(nil))
	require.NoError(t, h.client.missingFeatures([]string{"exec.shell"}))
	code := func(requires ...string) protocol.ErrorCode {
		se, ok := errors.AsType[*StationError](h.client.missingFeatures(requires))
		require.True(t, ok)
		return se.Code
	}
	assert.Equal(t, protocol.ErrorCodeUnsupported, code("exec.shell", "exec.http"), "unavailable")
	assert.Equal(t, protocol.ErrorCodeUnsupported, code("exec.future"), "unknown")
	assert.Equal(t, protocol.ErrorCodeForbidden, code("exec.container"), "disabled by the operator")
	assert.Equal(t, protocol.ErrorCodeUnsupported, code("exec.container", "exec.http"))
}

func TestGoodbye_SentOnShutdown(t *testing.T) {
	st := stationtest.New(t)
	h := newHarness(t, st, nil)
	h.start(t)

	h.stop()
	bye := stationtest.Decode[protocol.Goodbye](t, st, "goodbye", nil)
	assert.Equal(t, protocol.Goodbye{Code: protocol.GoodbyeCodeShutdown, Message: "daemon shutting down", Retry: true}, bye)
}

// A frame over the station's limit is refused before the station would close
// the socket on it; a command's oversized result goes out as an error.
func TestSession_RefusesFrameOverStationLimit(t *testing.T) {
	s := &session{ctx: context.Background(), out: make(chan outFrame, 2), params: sessionParams{maxFrameBytes: 200}}
	big := map[string]string{"a": strings.Repeat("x", 300)}
	require.Error(t, s.send("x", "", "", big))

	s.reply("c1", big, nil, false)
	var env protocol.Envelope
	require.NoError(t, json.Unmarshal((<-s.out).data, &env))
	assert.Equal(t, "c1", env.ReplyTo)
	require.NotNil(t, env.Error)
	assert.Equal(t, protocol.ErrorCodeInternal, env.Error.Code)
}

// An update the station can't take is skipped, so it doesn't hold back the
// ones after it.
func TestSession_UnsendableUpdateIsSkipped(t *testing.T) {
	s := &session{ctx: context.Background(), out: make(chan outFrame, 2), params: sessionParams{maxFrameBytes: 200}}
	big := protocol.ExecutionUpdate{Seq: 1, ExecutionID: strings.Repeat("x", 300), Status: protocol.ExecutionStatusFinished}
	small := protocol.ExecutionUpdate{Seq: 2, ExecutionID: "e2", Status: protocol.ExecutionStatusFinished}
	_, ok := s.sendUpdates([]protocol.ExecutionUpdate{big, small}, nil)
	require.True(t, ok, "the session goes on")
	require.Len(t, s.out, 1)
	var env protocol.Envelope
	require.NoError(t, json.Unmarshal((<-s.out).data, &env))
	var u protocol.ExecutionUpdate
	require.NoError(t, json.Unmarshal(env.Data, &u))
	assert.Equal(t, int64(2), u.Seq)
}
