// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"encoding/json"
	"errors"
	"fmt"
	"syscall"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func enumStrings[T ~string](vals []T) []string {
	out := make([]string, len(vals))
	for i, v := range vals {
		out[i] = string(v)
	}
	return out
}

// The wire enums are mirrored by hand against the daemon's model constants;
// nothing generated links them. A rename on one side alone would send values
// the station can't map, so these pin each pair.
func TestProtocolEnumsMatchModel(t *testing.T) {
	assert.ElementsMatch(t,
		[]string{string(model.BackoffConstant), string(model.BackoffLinear), string(model.BackoffExponential)},
		enumStrings(protocol.BackoffValues))
	assert.ElementsMatch(t,
		[]string{string(model.PolicyQueue), string(model.PolicySkip), string(model.PolicyKill)},
		enumStrings(protocol.OverlapPolicyValues))
	assert.ElementsMatch(t,
		// removed is wire-only: the model has no state for a service that's gone.
		[]string{model.ServiceRunning, model.ServiceDegraded, model.ServiceStopped, model.ServiceFatal, string(protocol.ServiceStateRemoved)},
		enumStrings(protocol.ServiceStateValues))
	assert.ElementsMatch(t,
		[]string{model.ServiceInstanceRunning, model.ServiceInstanceRestarting, model.ServiceInstanceStopped, model.ServiceInstanceFatal},
		enumStrings(protocol.ServiceInstanceStateValues))
	assert.ElementsMatch(t,
		[]string{logutil.StreamStdout, logutil.StreamStderr, logutil.StreamSystem},
		enumStrings(protocol.LogStreamValues))
	reasons := []string{}
	for _, r := range model.AllEndReasons {
		reasons = append(reasons, string(r))
	}
	assert.ElementsMatch(t, reasons, enumStrings(protocol.EndReasonValues))
	assert.ElementsMatch(t,
		[]string{string(model.RestartNever), string(model.RestartOnFailure), string(model.RestartAlways)},
		enumStrings(protocol.RestartPolicyValues))
	assert.ElementsMatch(t,
		[]string{string(model.ParamEnv), string(model.ParamArg), string(model.ParamOption), string(model.ParamFlag)},
		enumStrings(protocol.ParamKindValues))
	assert.ElementsMatch(t, []string{model.ParamTypeString, model.ParamTypeNumber}, enumStrings(protocol.ParamTypeValues))
	assert.ElementsMatch(t, []string{string(model.EnvBaseInherit), string(model.EnvBaseClean)}, enumStrings(protocol.EnvBaseValues))
	assert.ElementsMatch(t,
		[]string{model.LogOverflowDropNew, model.LogOverflowDropOld, model.LogOverflowKill},
		enumStrings(protocol.LogOnFullValues))
	assert.ElementsMatch(t,
		[]string{model.ComposeModeRun, model.ComposeModeStack, model.ComposeModeExec},
		enumStrings(protocol.ComposeModeValues))
	assert.ElementsMatch(t,
		[]string{model.ComposePullMissing, model.ComposePullAlways, model.ComposePullNever},
		enumStrings(protocol.ComposePullValues))
}

func TestErrorInfo_CarriesCodeAndRetryable(t *testing.T) {
	frame, err := encodeFrame(protocol.Envelope{Type: "result", ReplyTo: "s1", Error: errorInfo(newError(protocol.ErrorCodeNotFound, "execution %s not found", "e1"))}, nil)
	require.NoError(t, err)
	assert.JSONEq(t, `{"type":"result","replyTo":"s1","error":{"code":"not_found","message":"execution e1 not found","retryable":false}}`, string(frame))

	// Anything that isn't a StationError is an internal, retryable failure.
	assert.Equal(t, &protocol.ErrorInfo{Code: protocol.ErrorCodeInternal, Message: "disk on fire", Retryable: true}, errorInfo(errors.New("disk on fire")))
}

func TestDecodeResult_MapsRefusalToStationError(t *testing.T) {
	env := protocol.Envelope{Type: "result", Error: &protocol.ErrorInfo{Code: protocol.ErrorCodeBusy, Message: "later", Retryable: true}}
	_, err := decodeResult[protocol.UploadRequestResult](env)
	se, ok := errors.AsType[*StationError](err)
	require.True(t, ok)
	assert.Equal(t, protocol.ErrorCodeBusy, se.Code)
	assert.True(t, se.Retryable)

	env.Error, env.Data = nil, json.RawMessage(`{"uploads":[{"url":"https://u","method":"PUT","key":"k"}]}`)
	res, err := decodeResult[protocol.UploadRequestResult](env)
	require.NoError(t, err)
	require.Len(t, res.Uploads, 1)
	assert.Equal(t, "k", res.Uploads[0].Key)
}

func TestExecutionUpdate_FinishedCarriesOutcome(t *testing.T) {
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	ended := started.Add(time.Minute)
	reason := model.ReasonTimeout
	run := &model.Run{ExecutionID: new("e1"), Status: model.PhaseEnded, EndReason: &reason, IsFailure: true, Exit: new(-1), StartedAt: &started, EndedAt: &ended}

	u := executionUpdate(run)
	require.NotNil(t, u)
	assert.Equal(t, protocol.ExecutionStatusFinished, u.Status)
	assert.Equal(t, protocol.EndReasonTimeout, u.Reason, "the reason goes out as the daemon's EndReason")
	assert.Equal(t, new(true), u.IsFailure)
	assert.Nil(t, u.ExitCode, "a run that never exited on its own has no exit code")
	assert.Empty(t, u.Signal)
	assert.Equal(t, ended.UnixMilli(), u.FinishedAt)

	run.Exit = new(3)
	assert.Equal(t, new(3), executionUpdate(run).ExitCode)

	// A process a signal killed has the signal and no exit code.
	run.Exit, run.Signal = new(-1), 15
	u = executionUpdate(run)
	assert.Nil(t, u.ExitCode)
	assert.Equal(t, "SIGTERM", u.Signal, "the signal goes out by name, numbers differ between platforms")
	run.Signal = 9
	assert.Equal(t, "SIGKILL", executionUpdate(run).Signal)
	run.Signal = 200
	assert.Equal(t, "SIG200", executionUpdate(run).Signal, "a signal with no name goes out as SIG<n>")

	run.Status, run.EndReason = model.PhaseRunning, nil
	u = executionUpdate(run)
	assert.Equal(t, protocol.ExecutionStatusRunning, u.Status)
	assert.Nil(t, u.IsFailure)

	u = executionUpdate(&model.Run{ID: "r1", TaskName: "web", InstanceIndex: 2, Status: model.PhaseRunning})
	assert.Equal(t, &protocol.ExecutionUpdate{ExecutionID: "r1", TaskName: "web", Instance: new(2), Status: protocol.ExecutionStatusRunning}, u,
		"a service instance's run goes by its run id, naming its task and instance")
}

func TestTracker_InventoryCoversLiveAndUnacked(t *testing.T) {
	tr := NewExecutionTracker()
	require.True(t, tr.Reserve("accepted"))
	require.True(t, tr.Reserve("running"))
	tr.TrackRunning("running")
	assert.False(t, tr.Reserve("running"), "a known execution can't be reserved twice")

	inv := tr.Inventory([]storage.OutboxExecution{{ExecutionID: "done", Finished: true}, {ExecutionID: "running"}, {ExecutionID: "lost"}})
	assert.Equal(t, []protocol.InventoryEntry{
		{ExecutionID: "accepted", Status: protocol.ExecutionStatusAccepted},
		{ExecutionID: "running", Status: protocol.ExecutionStatusRunning},
		{ExecutionID: "done", Status: protocol.ExecutionStatusFinished},
	}, inv, "live first; one neither live nor finished was lost, so it is left out")
	assert.NotNil(t, NewExecutionTracker().Inventory(nil), "an empty inventory is [] on the wire")
}

// A hello past maxInventory keeps every live execution and the oldest
// finished ones.
func TestTracker_InventoryBounded(t *testing.T) {
	tr := NewExecutionTracker()
	require.True(t, tr.Reserve("zz-live"))
	outbox := make([]storage.OutboxExecution, maxInventory+10)
	for i := range outbox {
		outbox[i] = storage.OutboxExecution{ExecutionID: fmt.Sprintf("f%05d", len(outbox)-i), Finished: true} // oldest first, ids descending
	}
	inv := tr.Inventory(outbox)
	require.Len(t, inv, maxInventory)
	assert.Equal(t, protocol.InventoryEntry{ExecutionID: "zz-live", Status: protocol.ExecutionStatusAccepted}, inv[0])
	assert.Equal(t, outbox[0].ExecutionID, inv[1].ExecutionID, "the outbox's order, not the ids'")
	assert.Equal(t, outbox[maxInventory-2].ExecutionID, inv[maxInventory-1].ExecutionID)
}

// encodeFrame's spliced envelope is the one json.Marshal builds.
func TestEncodeFrame_MatchesMarshal(t *testing.T) {
	for _, c := range []struct {
		env  protocol.Envelope
		data any
	}{
		{protocol.Envelope{Type: "ping"}, nil},
		{protocol.Envelope{Type: "result", ReplyTo: "s<1>"}, protocol.UploadRequestResult{Uploads: []protocol.UploadTarget{}}},
		{protocol.Envelope{Type: "result", ReplyTo: "s9", Error: &protocol.ErrorInfo{Code: protocol.ErrorCodeBusy}}, nil},
		{protocol.Envelope{Type: "log:lines", ReplyTo: "s2"}, protocol.LogLines{Lines: []protocol.LogLine{{N: 1, Text: "a \"b\"  "}}}},
		{protocol.Envelope{Type: "execution:stop", ID: "d\"3"}, (*protocol.ExecutionStop)(nil)},
	} {
		got, err := encodeFrame(c.env, c.data)
		require.NoError(t, err)
		want := c.env
		if c.data != nil {
			want.Data, _ = json.Marshal(c.data)
		}
		wantRaw, _ := json.Marshal(want)
		assert.Equal(t, string(wantRaw), string(got), c.env.Type)
	}
}

// The station knows a service it declared by its own taskId and a TOML one by
// its name, in service:status, execution:update, hello and tasks:sync alike.
func TestServiceRefOf(t *testing.T) {
	declared := &model.Task{Name: "station-01JC8Y7W", Kind: model.KindService, StationTaskID: "01JC8Y7W"}
	toml := &model.Task{Name: "station-web", Kind: model.KindService}
	client := &Client{deps: Dependencies{TaskManager: &fakeTaskRunner{tasks: map[string]*model.Task{declared.Name: declared, toml.Name: toml}}}}

	assert.Equal(t, serviceRef{taskID: "01JC8Y7W"}, client.serviceRefOf("station-01JC8Y7W"))
	assert.Equal(t, serviceRef{taskName: "station-web"}, client.serviceRefOf("station-web"), "a TOML service keeps its name, prefix or not")
	assert.Equal(t, serviceRef{taskID: "01JC8Y9A"}, client.serviceRefOf("station-01JC8Y9A"), "one not re-declared since a restart")
	assert.Equal(t, serviceRef{taskName: "web"}, client.serviceRefOf("web"))

	assert.Equal(t, []string{"01JC8Y7W"}, client.stationServices())
	tasks := client.snapshotForSync()
	assert.Contains(t, tasks, "station-web")
	assert.NotContains(t, tasks, "station-01JC8Y7W")
}

// Declaring or removing a station service leaves the catalog hash alone, so
// a service:apply never costs a tasks:sync; hello reports the services.
func TestCatalogHash_IgnoresStationServices(t *testing.T) {
	runner := &fakeTaskRunner{tasks: map[string]*model.Task{"web": {Name: "web", Kind: model.KindService}}}
	client := &Client{deps: Dependencies{TaskManager: runner}}
	before := client.taskCatalog().Hash

	runner.tasks["station-01JC8Y7W"] = &model.Task{Name: "station-01JC8Y7W", Kind: model.KindService, StationTaskID: "01JC8Y7W"}
	assert.Equal(t, before, client.taskCatalog().Hash)
	assert.Equal(t, []string{"01JC8Y7W"}, client.stationServices())
}

func TestToAgentStats_HostMetricsOnly(t *testing.T) {
	stats := toAgentStats(model.SystemStats{HostMetrics: true, CPUUsage: 31.5, Load1: 2.5, MemTotal: 100, MemUsed: 40, CPUCores: 2}, time.Second)
	assert.Equal(t, protocol.AgentStats{
		Host:   &protocol.HostStats{Load1: new(2.5), CpuPercent: new(31.5), MemTotalBytes: 100, MemUsedBytes: 40, CpuCores: 2},
		Daemon: &protocol.DaemonStats{UptimeMs: 1000},
	}, stats)
}

// A feature the operator turned off reads disabled; one the host can't
// provide reads unavailable.
func TestFeatureState(t *testing.T) {
	assert.Equal(t, protocol.FeatureStateAvailable, featureStatus(nil).State)
	assert.Equal(t, protocol.FeatureStateDisabled, featureStatus(fmt.Errorf("wrapped: %w", DisabledError{Reason: "off"})).State)
	assert.Equal(t, protocol.FeatureStateUnavailable, featureStatus(errors.New("no service manager")).State)

	assert.Equal(t, protocol.FeatureStateAvailable, backendFeature(executor.BackendStatus{Available: true}).State)
	assert.Equal(t, &protocol.FeatureStatus{State: protocol.FeatureStateDisabled, Reason: "off"}, backendFeature(executor.BackendStatus{Reason: "off", Policy: true}))
	assert.Equal(t, protocol.FeatureStateUnavailable, backendFeature(executor.BackendStatus{Reason: "no docker"}).State)
}

func TestNewServiceStatus_SignalledInstance(t *testing.T) {
	status := newServiceStatus(serviceRef{taskName: "web"}, model.ServiceSnapshot{State: model.ServiceDegraded, Instances: []model.ServiceInstanceStatus{
		{Index: 0, State: model.ServiceInstanceRestarting, RestartCount: 1, LastSignal: int(syscall.SIGKILL)},
		{Index: 1, State: model.ServiceInstanceRestarting, RestartCount: 2, LastExitCode: new(3)},
	}})
	assert.Equal(t, "SIGKILL", status.Instances[0].LastSignal)
	assert.Nil(t, status.Instances[0].LastExitCode)
	assert.Empty(t, status.Instances[1].LastSignal)
	assert.Equal(t, 3, *status.Instances[1].LastExitCode)
}
