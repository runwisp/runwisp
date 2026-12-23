// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDecodeUnknownKeySuggestions(t *testing.T) {
	tests := []struct {
		name string
		toml string
		want []string // substrings expected in the error
	}{
		{
			name: "task key typo",
			toml: "[tasks.backup]\nrun = \"echo hi\"\ntimeuot = \"5m\"\n",
			want: []string{`unknown key "timeuot"`, `did you mean "timeout"?`},
		},
		{
			name: "cron key typo",
			toml: "[tasks.backup]\nrun = \"echo hi\"\ncorn = \"* * * * *\"\n",
			want: []string{`unknown key "corn"`, `did you mean "cron"?`},
		},
		{
			name: "table name typo",
			toml: "[taks.backup]\nrun = \"echo hi\"\n",
			want: []string{`unknown key "taks"`, `did you mean "tasks"?`},
		},
		{
			name: "daemon key typo",
			toml: "[daemon]\nshutdwn_timeout = \"5s\"\n[tasks.t]\nrun = \"echo hi\"\n",
			want: []string{`unknown key "shutdwn_timeout"`, `did you mean "shutdown_timeout"?`},
		},
		{
			name: "notifier key typo",
			toml: "[notifiers.ops]\ntype = \"slack\"\nwebhok_url = \"https://example.com\"\n[tasks.t]\nrun = \"echo hi\"\n",
			want: []string{`unknown key "webhok_url"`, `did you mean "webhook_url"?`},
		},
		{
			name: "route match key typo",
			toml: "[[route]]\nnotifiers = [\"ops\"]\n[route.match]\nfailur = true\n[tasks.t]\nrun = \"echo hi\"\n",
			want: []string{`unknown key "failur"`, `did you mean "failure"?`},
		},
		{
			// retry_attempts is 8 edits from "retrys" as a whole; its stem is one.
			name: "typo of a key's stem",
			toml: "[tasks.backup]\nrun = \"echo hi\"\nretrys = 3\n",
			want: []string{`unknown key "retrys"`, `did you mean "retry_attempts"?`},
		},
		{
			name: "uppercase typo still matches",
			toml: "[tasks.backup]\nrun = \"echo hi\"\nTIMEUOT = \"5m\"\n",
			want: []string{`did you mean "timeout"?`},
		},
		{
			name: "gibberish gets no suggestion",
			toml: "[tasks.backup]\nrun = \"echo hi\"\nzzqxwy = 1\n",
			want: []string{`unknown key "zzqxwy"`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := decode([]byte(tt.toml), "")
			require.Error(t, err)
			for _, want := range tt.want {
				assert.Contains(t, err.Error(), want)
			}
		})
	}
}

func TestDecodeMisplacedKeySectionHints(t *testing.T) {
	tests := []struct {
		name string
		toml string
		want []string // substrings expected in the error
	}{
		{
			name: "on_overlap in defaults is per-task",
			toml: "[defaults]\non_overlap = \"skip\"\n[tasks.t]\nrun = \"echo hi\"\n",
			want: []string{`unknown key "on_overlap"`, "per-task", "[tasks.<name>]"},
		},
		{
			name: "timezone in defaults points at daemon",
			toml: "[defaults]\ntimezone = \"Europe/Bratislava\"\n[tasks.t]\nrun = \"echo hi\"\n",
			want: []string{`unknown key "timezone"`, "[daemon] timezone"},
		},
		{
			name: "host in daemon points at flag",
			toml: "[daemon]\nhost = \"0.0.0.0\"\n[tasks.t]\nrun = \"echo hi\"\n",
			want: []string{`unknown key "host"`, "--host"},
		},
		{
			name: "port in daemon points at flag",
			toml: "[daemon]\nport = 9477\n[tasks.t]\nrun = \"echo hi\"\n",
			want: []string{`unknown key "port"`, "--port"},
		},
		{
			name: "keep_occurrences in notify points at coalesce_limit",
			toml: "[notify]\nkeep_occurrences = 5\n[tasks.t]\nrun = \"echo hi\"\n",
			want: []string{`unknown key "keep_occurrences"`, "renamed to coalesce_limit"},
		},
		{
			name: "coalesce_every in notify points at coalesce_limit",
			toml: "[notify]\ncoalesce_every = 5\n[tasks.t]\nrun = \"echo hi\"\n",
			want: []string{`unknown key "coalesce_every"`, "renamed to coalesce_limit"},
		},
		{
			name: "removed scheduler table points at daemon",
			toml: "[scheduler]\ntimezone = \"UTC\"\n[tasks.t]\nrun = \"echo hi\"\n",
			want: []string{`unknown key "scheduler"`, "[daemon]"},
		},
		{
			name: "restart under tasks points at services",
			toml: "[tasks.t]\nrun = \"echo hi\"\nrestart = \"always\"\n",
			want: []string{`unknown key "restart"`, "only valid on [services.*]"},
		},
		{
			name: "restart_delay under tasks points at services",
			toml: "[tasks.t]\nrun = \"echo hi\"\nrestart_delay = \"5s\"\n",
			want: []string{`unknown key "restart_delay"`, "only valid on [services.*]"},
		},
		{
			name: "instances under tasks points at services",
			toml: "[tasks.t]\nrun = \"echo hi\"\ninstances = 2\n",
			want: []string{`unknown key "instances"`, "only valid on [services.*]"},
		},
		{
			name: "depends_on under tasks points at services",
			toml: "[tasks.t]\nrun = \"echo hi\"\ndepends_on = [\"other\"]\n",
			want: []string{`unknown key "depends_on"`, "only valid on [services.*]"},
		},
		{
			name: "cron under services points at tasks",
			toml: "[services.s]\nrun = \"echo hi\"\ncron = \"* * * * *\"\n",
			want: []string{`unknown key "cron"`, "only valid on [tasks.*]"},
		},
		{
			name: "on_overlap under services points at tasks",
			toml: "[services.s]\nrun = \"echo hi\"\non_overlap = \"skip\"\n",
			want: []string{`unknown key "on_overlap"`, "only valid on [tasks.*]"},
		},
		{
			name: "params under services points at tasks",
			toml: "[services.s]\nrun = \"echo hi\"\nparams = [{env = \"X\"}]\n",
			want: []string{`unknown key "params"`, "only valid on [tasks.*]"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := decode([]byte(tt.toml), "")
			require.Error(t, err)
			for _, want := range tt.want {
				assert.Contains(t, err.Error(), want)
			}
		})
	}
}

func TestDecodeUnknownKeyNoSuggestionForGibberish(t *testing.T) {
	_, err := decode([]byte("[tasks.backup]\nrun = \"echo hi\"\nzzqxwy = 1\n"), "")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "did you mean")
}

// Free-form [compose.*] blocks decode into maps, so they never produce
// strict-mode errors — this guards that the suggestion walker doesn't panic
// on paths through them either way.
func TestComposeBlockKeysDecodeWithoutError(t *testing.T) {
	_, err := decode([]byte("[compose.app]\nfile = \"docker-compose.yml\"\nanything_goes = 1\n"), "")
	require.NoError(t, err)
}

func TestDecodeTypeMismatchNamesKeyLineAndType(t *testing.T) {
	task := "[tasks.backup]\nrun = \"echo hi\"\n"
	tests := []struct{ toml, want string }{
		{task + "timeout = 30\n", `tasks.backup.timeout must be a string with a unit, like "30s", not an integer at line 3:11`},
		{task + "max_concurrent = \"2\"\n", "tasks.backup.max_concurrent must be a whole number, not a string at line 3:18"},
		{task + "manual_trigger = \"no\"\n", "tasks.backup.manual_trigger must be true or false, not a string at line 3:18"},
		{task + "failures = 3\n", "tasks.backup.failures must be a list, not an integer at line 3:12"},
		{task + "failures = [3]\n", "every value in tasks.backup.failures must be a string, not an integer at line 3:13"},
		{task + "env = { A = 3 }\n", "must be a string, not an integer at line 3:13"},
		{task + "on_overlap = 1\n", "tasks.backup.on_overlap must be a string, not an integer at line 3:14"},
		{"tasks = 3\n", "tasks must be a table, not an integer at line 1:9"},
		{task + "run = \"twice\"\n", "key run is already defined at line 3:1"},
		{"[tasks.backup]\nrun = x\n", "at line 2:7"},
	}
	for _, tt := range tests {
		_, err := decodeWire([]byte(tt.toml), "", true)
		require.ErrorContains(t, err, tt.want)
		assert.NotContains(t, err.Error(), "struct field")
	}

	// A config from an app has no lines the reader knows.
	_, err := decodeWire([]byte(task+"timeout = 30\n"), "", false)
	require.ErrorContains(t, err, "tasks.backup.timeout must be")
	assert.NotContains(t, err.Error(), "line")
}

func TestUnknownKeyHintReplacesSuggestion(t *testing.T) {
	_, err := decodeWire([]byte("[services.web]\nrun = \"x\"\ncron = \"* * * * *\"\n"), "", true)
	require.ErrorContains(t, err, "cron is only valid on [tasks.*]")
	assert.NotContains(t, err.Error(), "did you mean")
}
