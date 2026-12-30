// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const minimalCfgEmpty = `# minimal runwisp.toml with no tasks
`

const minimalCfgOneTask = `
[tasks.hello]
cron = "* * * * *"
run = "echo hi"
description = "say hello"
`

const minimalCfgServiceTask = `
[services.worker]
instances = 3
run = "/usr/bin/worker"
`

const minimalCfgLongDescription = `
[tasks.longdesc]
cron = "0 * * * *"
run = "true"
description = "this is a very long description that should be truncated when rendered as a table row because it exceeds fifty characters"
`

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "runwisp.toml")
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	return path
}

func runListString(t *testing.T, f Flags) string {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, runList(t.Context(), &buf, f, remoteFlags{}, false))
	return buf.String()
}

func TestRunList_NoTasks(t *testing.T) {
	f := Flags{CfgFile: writeConfig(t, minimalCfgEmpty)}
	assert.Contains(t, runListString(t, f), "No tasks configured")
}

func TestRunList_OneCronTask(t *testing.T) {
	f := Flags{CfgFile: writeConfig(t, minimalCfgOneTask)}
	out := runListString(t, f)
	assert.Contains(t, out, "hello")
	assert.Contains(t, out, "* * * * *")
	assert.Contains(t, out, "say hello")
}

func TestRunList_ServiceTaskShowsInstances(t *testing.T) {
	f := Flags{CfgFile: writeConfig(t, minimalCfgServiceTask)}
	out := runListString(t, f)
	assert.Contains(t, out, "worker")
	assert.Contains(t, out, "(service x3)")
}

func TestRunList_PipedDescriptionIsWhole(t *testing.T) {
	f := Flags{CfgFile: writeConfig(t, minimalCfgLongDescription)}
	assert.Contains(t, runListString(t, f), "because it exceeds fifty characters\n")
}

// The limit counts characters, not bytes, so an accented description is never
// cut early or through a multi-byte rune.
func TestShortDescription(t *testing.T) {
	short := strings.Repeat("ž", 50)
	assert.Equal(t, short, shortDescription(short))
	assert.Equal(t, strings.Repeat("ž", 47)+"...", shortDescription(short+"ž"))
}

func TestRunList_ShowsNextRunFromTheDaemon(t *testing.T) {
	next := time.Date(2026, 7, 16, 3, 0, 0, 0, time.Local)
	hello := model.TaskResponse{Task: model.Task{Name: "hello", Kind: model.KindTask}, NextRunAt: &next}
	f := serveStatusSocket(t, serveTasks(http.NewServeMux(), hello))
	f.CfgFile = writeConfig(t, minimalCfgOneTask)
	assert.Contains(t, runListString(t, f), "2026-07-16 03:00   say hello")

	var buf bytes.Buffer
	require.NoError(t, runList(t.Context(), &buf, f, remoteFlags{}, true))
	assert.Contains(t, buf.String(), `"nextRunAt"`)

	hello.PausedAt, hello.NextRunAt = &next, nil
	f = serveStatusSocket(t, serveTasks(http.NewServeMux(), hello))
	f.CfgFile = writeConfig(t, minimalCfgOneTask)
	assert.Contains(t, runListString(t, f), "paused     say hello")
}

func TestRunList_MissingConfigFile(t *testing.T) {
	t.Parallel()
	f := Flags{CfgFile: filepath.Join(t.TempDir(), "absent.toml")}

	var buf bytes.Buffer
	err := runList(t.Context(), &buf, f, remoteFlags{}, false)
	require.ErrorContains(t, err, "no runwisp.toml found at")
}

func TestRunList_JSONServiceAndCron(t *testing.T) {
	body := minimalCfgOneTask + minimalCfgServiceTask
	f := Flags{CfgFile: writeConfig(t, body)}

	var buf bytes.Buffer
	require.NoError(t, runList(t.Context(), &buf, f, remoteFlags{}, true))

	var doc listJSONDoc
	require.NoError(t, json.Unmarshal(buf.Bytes(), &doc))
	assert.Equal(t, jsonSchemaVersion, doc.SchemaVersion)
	require.Len(t, doc.Tasks, 2)

	byName := map[string]listTaskJSON{}
	for _, tk := range doc.Tasks {
		byName[tk.Name] = tk
	}
	assert.Equal(t, "task", byName["hello"].Kind)
	assert.Equal(t, "* * * * *", byName["hello"].Schedule)
	assert.Equal(t, "service", byName["worker"].Kind)
	assert.Equal(t, 3, byName["worker"].Instances)

	// max_concurrent and on_overlap are real settings for tasks but not
	// services — a service's copy count is `instances`, and it never runs a
	// second overlapping instance. They must be present for the task and
	// omitted (nil) for the service, never fabricated. manual_trigger applies
	// to both kinds (run-triggering vs. manual stop/restart/start), so it is
	// always present and defaults true for both.
	require.NotNil(t, byName["hello"].MaxConcurrent)
	assert.Nil(t, byName["worker"].MaxConcurrent)
	require.NotNil(t, byName["hello"].OnOverlap)
	assert.Nil(t, byName["worker"].OnOverlap)
	assert.True(t, byName["hello"].ManualTrigger)
	assert.True(t, byName["worker"].ManualTrigger)
}

func TestRunList_JSONMissingConfigEmitsErrorDoc(t *testing.T) {
	f := Flags{CfgFile: filepath.Join(t.TempDir(), "absent.toml")}

	var buf bytes.Buffer
	err := runList(t.Context(), &buf, f, remoteFlags{}, true)
	require.Error(t, err)

	var doc listJSONDoc
	require.NoError(t, json.Unmarshal(buf.Bytes(), &doc), "stdout must still be valid JSON on failure")
	assert.Equal(t, jsonSchemaVersion, doc.SchemaVersion)
	assert.NotEmpty(t, doc.Error)

	// The error doc must emit tasks as an empty array, not null, so consumers
	// can always `.tasks[]` without a null-guard, matching the status/validate
	// error docs. json.Unmarshal decodes `[]` to a non-nil empty
	// slice and `null` to nil, so NotNil distinguishes the two.
	require.NotNil(t, doc.Tasks, "tasks must serialize as [] on the error path, never null")
	assert.Empty(t, doc.Tasks)
}

// list showed only "(service x1)" for a service that had gone FATAL. With a
// daemon on the data dir it shows the live state, in the table and --json.
func TestRunList_ShowsLiveServiceState(t *testing.T) {
	worker := fatalWorker()
	worker.Instances = 3
	f := serveStatusSocket(t, serveTasks(http.NewServeMux(), worker))
	f.CfgFile = writeConfig(t, minimalCfgServiceTask)

	assert.Contains(t, runListString(t, f), "(service x3) FATAL")

	var buf bytes.Buffer
	require.NoError(t, runList(t.Context(), &buf, f, remoteFlags{}, true))
	var doc listJSONDoc
	require.NoError(t, json.Unmarshal(buf.Bytes(), &doc))
	require.Len(t, doc.Tasks, 1)
	assert.Equal(t, "fatal", doc.Tasks[0].State)
}

// From a laptop, list read whatever runwisp.toml sat in the cwd. With --url
// it lists the remote daemon's tasks.
func TestRunListURLReadsTheDaemonNotTheLocalFile(t *testing.T) {
	useTempCacheDir(t)
	remote := model.TaskResponse{Task: model.Task{Name: "deploy", Cron: "0 4 * * *", MaxConcurrent: 1, OnOverlap: model.PolicySkip}}
	var logins atomic.Int32
	srv := httptest.NewServer(remoteAuth(serveTasks(http.NewServeMux(), remote), &logins))
	defer srv.Close()

	f := Flags{CfgFile: writeConfig(t, minimalCfgOneTask)}
	var buf bytes.Buffer
	require.NoError(t, runList(t.Context(), &buf, f, remoteFlags{URL: srv.URL, Password: "pw"}, false))
	out := buf.String()
	assert.Contains(t, out, "deploy")
	assert.Contains(t, out, "0 4 * * *")
	assert.NotContains(t, out, "hello", "the local runwisp.toml is not read")
}

// serveAppDaemon answers as a daemon whose config an app supplies, with one task.
func serveAppDaemon(t *testing.T) Flags {
	t.Helper()
	mux := serveTasks(http.NewServeMux(), model.TaskResponse{
		Task: model.Task{Name: "app:digest", Cron: "0 8 * * *", MaxConcurrent: 1, ManualTrigger: true},
	})
	mux.HandleFunc("/api/daemon/identity", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(model.InstanceInfo{ConfigSource: "app"})
	})
	f := serveStatusSocket(t, mux)
	f.CfgFile = filepath.Join(t.TempDir(), "runwisp.toml") // never written: an app has none
	return f
}

func TestRunList_WithoutTomlListsTheConnectedApp(t *testing.T) {
	f := serveAppDaemon(t)

	out := runListString(t, f)
	assert.Contains(t, out, "Tasks from the connected app")
	assert.Contains(t, out, "app:digest")

	var buf bytes.Buffer
	require.NoError(t, runList(t.Context(), &buf, f, remoteFlags{}, true))
	assert.NotContains(t, buf.String(), "connected app", "--json stays a bare document")
	assert.Contains(t, buf.String(), "app:digest")
}

func TestRunList_WithoutTomlListsTheStationDaemon(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/daemon", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(model.DaemonInfo{StationEnabled: true})
	})
	f := serveStatusSocket(t, serveTasks(mux))
	f.CfgFile = filepath.Join(t.TempDir(), "missing.toml")

	var out bytes.Buffer
	require.NoError(t, runList(t.Context(), &out, f, remoteFlags{}, false))
	assert.Contains(t, out.String(), "No tasks configured.")
}

func TestRunList_WithoutTomlOrDaemonStillFails(t *testing.T) {
	f := Flags{DataDir: testutil.ShortTempDir(t), CfgFile: filepath.Join(t.TempDir(), "runwisp.toml")}
	err := runList(t.Context(), &bytes.Buffer{}, f, remoteFlags{}, false)
	require.ErrorContains(t, err, "no runwisp.toml found at")
}

// list reads the files, so after `crontab -e` it already shows the edit while
// the daemon runs the old crontab. The footer says so and how to apply it.
func TestRunList_CronChangedFooter(t *testing.T) {
	t.Setenv("SUDO_USER", "")
	mux := http.NewServeMux()
	mux.HandleFunc("/api/tasks", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"items":[]}`))
	})
	mux.HandleFunc("/api/daemon", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(model.DaemonInfo{ConfigStale: true, CronChanged: []string{"/etc/cron.d/app"}})
	})
	f := serveStatusSocket(t, mux)
	f.CfgFile = writeConfig(t, minimalCfgOneTask)

	out := runListString(t, f)
	assert.Contains(t, out, "⚠ A crontab changed: /etc/cron.d/app. Run `runwisp reload` to apply it.")
}

// "(manual)" for a task that starts itself sends people looking for a bug.
func TestRunList_RunOnStart(t *testing.T) {
	out := runListString(t, Flags{CfgFile: writeConfig(t, `
[tasks.every]
run = "true"
run_on_start = "daemon"

[tasks.boot]
run = "true"
run_on_start = "boot"

[tasks.hand]
run = "true"
`)})
	for task, when := range map[string]string{"every": "(at daemon start)", "boot": "(at boot)", "hand": "(manual)"} {
		assert.Regexp(t, `(?m)^`+task+`\s.*`+regexp.QuoteMeta(when), out)
	}
}

func TestRunList_SaysWhenNoDaemonAnswers(t *testing.T) {
	f := Flags{DataDir: testutil.ShortTempDir(t), CfgFile: writeConfig(t, minimalCfgOneTask)}
	assert.Contains(t, runListString(t, f), "No daemon answered at "+localAPISocketPath(f))

	var buf bytes.Buffer
	require.NoError(t, runList(t.Context(), &buf, f, remoteFlags{}, true))
	assert.Contains(t, buf.String(), `"daemonAnswered": false`)
}

// `docker exec` lacks the variables the entrypoint gave the daemon.
func TestRunList_UnsetVariableFallsBackToTheDaemon(t *testing.T) {
	cfg := writeConfig(t, "[daemon]\nexternal_url = \"${RW_TEST_NOT_SET}\"\n")
	hello := model.TaskResponse{Task: model.Task{Name: "hello", Kind: model.KindTask}}
	f := serveStatusSocket(t, serveTasks(http.NewServeMux(), hello))
	f.CfgFile = cfg
	out := runListString(t, f)
	assert.Contains(t, out, "hello")
	assert.Contains(t, out, "RW_TEST_NOT_SET")

	err := runList(t.Context(), &bytes.Buffer{}, Flags{DataDir: testutil.ShortTempDir(t), CfgFile: cfg}, remoteFlags{}, false)
	require.ErrorContains(t, err, "RW_TEST_NOT_SET")
}
