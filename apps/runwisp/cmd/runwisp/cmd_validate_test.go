// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeValidateConfig(t *testing.T, content string) Flags {
	t.Helper()
	path := filepath.Join(t.TempDir(), "runwisp.toml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return Flags{CfgFile: path}
}

func TestRunValidatePrintsWarnings(t *testing.T) {
	t.Parallel()
	f := writeValidateConfig(t, `
[daemon]
shutdown_timeout = "5s"

[tasks.slowpoke]
run = "echo hi"
graceful_stop = "30s"
`)
	var out strings.Builder
	require.NoError(t, runValidate(&out, f, validateOpts{}))
	assert.Contains(t, out.String(), "is valid")
	assert.Contains(t, out.String(), "! ")
	assert.Contains(t, out.String(), "graceful_stop")
}

func TestRunValidateNoWarnings(t *testing.T) {
	t.Parallel()
	f := writeValidateConfig(t, "[tasks.t]\nrun = \"echo hi\"\n")
	var out strings.Builder
	require.NoError(t, runValidate(&out, f, validateOpts{}))
	assert.Contains(t, out.String(), "is valid")
	assert.NotContains(t, out.String(), "! ")
}

func TestRunValidateRejectsBadCron(t *testing.T) {
	t.Parallel()
	f := writeValidateConfig(t, "[tasks.t]\nrun = \"echo hi\"\ncron = \"61 * * * *\"\n")
	var out strings.Builder
	err := runValidate(&out, f, validateOpts{})
	require.ErrorContains(t, err, "invalid cron")
	assert.Contains(t, err.Error(), "expected 5 fields")
}

func TestRunValidate_ValidEmpty(t *testing.T) {
	t.Parallel()
	f := writeValidateConfig(t, "# empty\n")
	var buf bytes.Buffer
	require.NoError(t, runValidate(&buf, f, validateOpts{}))
	out := buf.String()
	assert.Contains(t, out, "is valid")
	assert.Contains(t, out, "tasks:    0")
	assert.Contains(t, out, "services: 0")
	assert.Contains(t, out, "timezone:")
}

func TestRunValidate_CountsTasksAndServices(t *testing.T) {
	t.Parallel()
	f := writeValidateConfig(t, `
[tasks.backup]
cron = "0 3 * * *"
run = "true"

[tasks.cleanup]
cron = "*/15 * * * *"
run = "true"

[services.web]
run = "exec /usr/bin/web"
`)
	var buf bytes.Buffer
	require.NoError(t, runValidate(&buf, f, validateOpts{}))
	out := buf.String()
	assert.Contains(t, out, "tasks:    2")
	assert.Contains(t, out, "services: 1")
}

func TestRunValidate_InvalidTOMLReturnsUserFacingError(t *testing.T) {
	t.Parallel()
	f := writeValidateConfig(t, "this is not = valid toml ===\n")
	var buf bytes.Buffer

	err := runValidate(&buf, f, validateOpts{})
	require.Error(t, err)

	var ufe *userFacingError
	require.True(t, errors.As(err, &ufe), "expected *userFacingError, got %T", err)
	assert.Contains(t, ufe.title, "is not valid")
	assert.NotEmpty(t, ufe.details)
	assert.Empty(t, buf.String(), "no success summary on error")
}

func TestRunValidate_MissingFileReturnsUserFacingError(t *testing.T) {
	t.Parallel()
	f := Flags{CfgFile: filepath.Join(t.TempDir(), "absent.toml")}

	var buf bytes.Buffer
	err := runValidate(&buf, f, validateOpts{})
	require.Error(t, err)

	var ufe *userFacingError
	require.True(t, errors.As(err, &ufe))
	assert.Contains(t, ufe.title, "no runwisp.toml found at")
}

// validate --json must report every configuration problem, not just the first.
// A config with two unknown keys must yield two errors[] entries, each with its
// own source location.
func TestRunValidate_JSONReportsEveryUnknownKey(t *testing.T) {
	t.Parallel()
	f := writeValidateConfig(t, `
[tasks.t]
run = "echo hi"
boguskey = 1
anotherbogus = 2
`)
	var buf bytes.Buffer
	err := runValidate(&buf, f, validateOpts{JSON: true})
	require.Error(t, err)

	var doc validateJSONDoc
	require.NoError(t, json.Unmarshal(buf.Bytes(), &doc), "stdout must be valid JSON on failure")
	assert.False(t, doc.Valid)
	require.GreaterOrEqual(t, len(doc.Errors), 2, "each unknown key must get its own errors[] entry")
	assert.NotEqual(t, doc.Errors[0].Line, doc.Errors[1].Line, "each error must carry its own source location")
}

// Only what writes to the data dir makes one. The SDK validates on every
// schedule() from the app's working directory, which may be read-only, and
// `list` or `status` in some folder must not leave a .runwisp behind.
func TestPreRunCreatesNoDataDir(t *testing.T) {
	saved := flags
	t.Cleanup(func() { flags = saved })
	flags.DataDir = filepath.Join(t.TempDir(), "data")

	require.NoError(t, rootCmd.PersistentPreRunE(validateCmd, nil))
	assert.NoDirExists(t, flags.DataDir)
}

const explainConfig = `
[daemon]
timezone = "Europe/Bratislava"

[tasks.backup]
run = "echo hi"
cron = "30 2 * * *"
jitter = "5m"

[tasks.report]
run = "echo hi"
cron = "@every 90m"
`

// 2027-03-27 12:00 UTC: the next backup tick falls in Europe/Bratislava's
// spring-forward gap.
var explainNow = time.Date(2027, 3, 27, 12, 0, 0, 0, time.UTC)

func TestRunValidateExplainText(t *testing.T) {
	t.Parallel()
	f := writeValidateConfig(t, explainConfig)
	var out strings.Builder
	require.NoError(t, runValidate(&out, f, validateOpts{Explain: true, Now: explainNow}))
	got := out.String()
	assert.Contains(t, got, "backup  30 2 * * *  (Europe/Bratislava)\n  At 02:30\n")
	assert.Contains(t, got, "starts up to 5m late when other tasks are running")
	assert.Contains(t, got, "Sun 2027-03-28 03:30 CEST  DST: the scheduled time does not exist")
	assert.Contains(t, got, "Mon 2027-03-29 02:30 CEST\n")
	assert.Contains(t, got, "report  @every 90m  (Europe/Bratislava)\n  Every 1 hour 30 minutes\n  counted from when the daemon starts\n")
	assert.Len(t, regexp.MustCompile(`(?m)^  \w{3} 2027-`).FindAllString(got, -1), 3, "three firings for the cron task, none for @every")
}

func TestRunValidateExplainJSON(t *testing.T) {
	t.Parallel()
	f := writeValidateConfig(t, explainConfig)
	var buf bytes.Buffer
	require.NoError(t, runValidate(&buf, f, validateOpts{JSON: true, Explain: true, Now: explainNow}))
	var doc struct {
		Schedules []struct {
			Task, Description string
			FromStart         bool
			Next              []struct {
				At         string
				DSTShifted bool
			}
		}
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &doc))
	require.Len(t, doc.Schedules, 2)
	assert.Equal(t, "backup", doc.Schedules[0].Task)
	assert.Equal(t, "At 02:30", doc.Schedules[0].Description)
	require.Len(t, doc.Schedules[0].Next, 3)
	assert.True(t, doc.Schedules[0].Next[0].DSTShifted)
	assert.Equal(t, "2027-03-28T03:30:00+02:00", doc.Schedules[0].Next[0].At)
	assert.Empty(t, doc.Schedules[1].Next, "@every has no previewable times")
	assert.True(t, doc.Schedules[1].FromStart)
}

func TestRunValidateWithoutExplainHasNoSchedules(t *testing.T) {
	t.Parallel()
	f := writeValidateConfig(t, explainConfig)
	var buf bytes.Buffer
	require.NoError(t, runValidate(&buf, f, validateOpts{JSON: true}))
	assert.NotContains(t, buf.String(), "schedules")
	var out strings.Builder
	require.NoError(t, runValidate(&out, f, validateOpts{}))
	assert.NotContains(t, out.String(), "At 02:30")
}

func TestRunValidateWarnsOnSharedInstant(t *testing.T) {
	t.Parallel()
	f := writeValidateConfig(t, `
[tasks.a]
run = "echo a"
cron = "0 3 * * *"
[tasks.b]
run = "echo b"
cron = "0 3 * * *"
[tasks.c]
run = "echo c"
cron = "0 3 * * *"
`)
	var out strings.Builder
	require.NoError(t, runValidate(&out, f, validateOpts{}))
	assert.Contains(t, out.String(), "! 3 tasks start at the same second")
	assert.Contains(t, out.String(), "jitter")
}

func TestRunValidate_WithoutTomlPointsAtTheApp(t *testing.T) {
	f := serveAppDaemon(t)

	err := runValidate(&strings.Builder{}, f, validateOpts{})
	var ufe *userFacingError
	require.ErrorAs(t, err, &ufe)
	assert.Contains(t, ufe.details, "php artisan runwisp:check")
	assert.NotContains(t, ufe.title, "is not valid")
}

func TestRunValidateNotesRawDockerCompose(t *testing.T) {
	t.Parallel()
	f := writeValidateConfig(t, `
[tasks.deploy]
run = "cd /srv/app && docker compose pull && docker compose up -d"

[tasks.legacy]
run = "docker-compose restart web"

[tasks.plain]
run = "docker ps"
`)
	var out strings.Builder
	require.NoError(t, runValidate(&out, f, validateOpts{}))
	assert.Contains(t, out.String(), "note: tasks \"deploy\", \"legacy\" run docker compose by hand.")
	assert.Contains(t, out.String(), "[compose.<name>]")
	assert.NotContains(t, out.String(), "\"plain\"")

	var buf bytes.Buffer
	require.NoError(t, runValidate(&buf, f, validateOpts{JSON: true}))
	var doc struct{ Notes []struct{ Message string } }
	require.NoError(t, json.Unmarshal(buf.Bytes(), &doc))
	require.Len(t, doc.Notes, 1)
	assert.Contains(t, doc.Notes[0].Message, "[compose.<name>]")
}

func TestRunValidateNoNoteWithoutDockerCompose(t *testing.T) {
	t.Parallel()
	f := writeValidateConfig(t, "[tasks.t]\nrun = \"docker ps\"\n")
	var buf bytes.Buffer
	require.NoError(t, runValidate(&buf, f, validateOpts{JSON: true}))
	assert.NotContains(t, buf.String(), "notes")
}
