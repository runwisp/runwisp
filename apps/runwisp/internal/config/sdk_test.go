// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"testing"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSDKTaskAndService(t *testing.T) {
	cfg, err := loadTOML(t, `
[tasks.digest]
cron = "0 8 * * *"
sdk = true
env = { REGION = "eu" }

[services.worker]
sdk = true
`)
	require.NoError(t, err)
	byName := map[string]*model.Task{}
	for i := range cfg.Tasks {
		byName[cfg.Tasks[i].Name] = &cfg.Tasks[i]
	}
	assert.Equal(t, &model.SDKExecution{}, byName["digest"].ResolvedExecutionDef())
	assert.Equal(t, map[string]string{"REGION": "eu"}, byName["digest"].Env)
	assert.Equal(t, &model.SDKExecution{}, byName["worker"].ResolvedExecutionDef())
}

func TestSDKRejectsProcessKeys(t *testing.T) {
	for _, key := range []string{
		`run = "true"`,
		`compose_file = "compose.yml"`,
		`shell = "/bin/bash"`,
		`umask = "077"`,
		`user = "nobody"`,
		`env_base = "clean"`,
		`working_dir = "/tmp"`,
		`stop_signal = "SIGINT"`,
		`max_memory = "1gb"`,
		`max_cpus = 1`,
	} {
		t.Run(key, func(t *testing.T) {
			_, err := loadTOML(t, "[tasks.a]\nsdk = true\n"+key+"\n")
			require.ErrorContains(t, err, "sets both sdk and")
		})
	}
}

// sdk = false is a unit without it: run is required as usual.
func TestSDKFalseNeedsRun(t *testing.T) {
	_, err := loadTOML(t, "[tasks.a]\nsdk = false\n")
	require.Error(t, err)
}
