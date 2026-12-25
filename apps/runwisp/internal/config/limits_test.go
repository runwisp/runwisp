// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLimits(t *testing.T) {
	path, dir := writePlainConfig(t, `[defaults]
max_memory = "1gb"
max_cpus = 2

[tasks.inherits]
run = "x"
[tasks.own]
run = "x"
max_memory = "512mb"
max_cpus = 0.5
[tasks.opts_out]
run = "x"
max_memory = "0"
max_cpus = 0
[tasks.container]
compose_file = "docker-compose.yml"
compose_service = "web"
[tasks.container_own]
compose_file = "docker-compose.yml"
compose_service = "web"
max_memory = "64mb"
max_cpus = 1.5
[services.api]
run = "x"
health_check.run = "true"
[compose.app]
defaults.max_memory = "256mb"
defaults.max_cpus = 1
[compose.app.db]
max_memory = "2gb"
max_cpus = 0
`)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "docker-compose.yml"),
		[]byte("services:\n  web:\n    image: nginx\n  db:\n    image: postgres\n"), 0o644))
	cfg, err := Load(path)
	require.NoError(t, err)

	for name, want := range map[string]struct {
		memory int64
		cpus   float64
	}{
		"inherits": {1 << 30, 2},
		"own":      {512 << 20, 0.5},
		"opts_out": {0, 0},
		"api":      {1 << 30, 2},
		// [defaults] must not replace limits from the compose file.
		"container":     {0, 0},
		"container_own": {64 << 20, 1.5},
		"app.web":       {256 << 20, 1},
		"app.db":        {2 << 30, 0},
	} {
		task := findTask(t, cfg, name)
		assert.Equal(t, want.memory, task.MaxMemoryValue(), name)
		assert.Equal(t, want.cpus, task.MaxCPUsValue(), name)
	}
	probe := findTask(t, cfg, "api").HealthCheck
	assert.Zero(t, probe.MaxMemoryValue(), "a health check has no limits")
	assert.Zero(t, probe.MaxCPUsValue(), "a health check has no limits")
}

func TestLimitsRejected(t *testing.T) {
	compose := "compose_service = \"web\"\n"
	for body, want := range map[string]string{
		`max_memory = "512"`:           "add a unit",
		`max_memory = "lots"`:          "invalid byte size",
		`max_cpus = -1`:                "not a number of CPU cores",
		`max_cpus = 0.001`:             "not a number of CPU cores",
		`max_cpus = nan`:               "not a number of CPU cores",
		compose + `max_memory = "1gb"`: "already running",
		compose + `max_cpus = 1`:       "already running",
	} {
		_, err := loadTOML(t, "[tasks.a]\nrun = \"x\"\n"+body+"\n")
		assert.ErrorContains(t, err, want, body)
	}
}
