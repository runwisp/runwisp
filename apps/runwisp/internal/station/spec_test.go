package station

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every spec in the fixtures reads into an execution def and writes back
// unchanged.
func TestSpecRoundTrip(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(fixturesDir, "tasks_sync.json"))
	require.NoError(t, err)
	var env struct{ Data protocol.TasksSync }
	require.NoError(t, json.Unmarshal(raw, &env))
	types := map[string]bool{}
	for _, task := range env.Data.Tasks {
		def, err := parseSpec(task.Spec)
		require.NoError(t, err, task.Name)
		types[def.ExecType()] = true
		out, err := marshalSpec(def)
		require.NoError(t, err, task.Name)
		assert.JSONEq(t, string(task.Spec), string(out), task.Name)
	}
	assert.True(t, types["container"] && types["http"], "the fixture covers the converted types: %v", types)
}

// A disabled block isn't built, so it isn't sent; a body kind this daemon
// doesn't know is refused.
func TestSpecConversion(t *testing.T) {
	out, err := marshalSpec(&model.ContainerExecution{Script: "x", Blocks: []model.DockerfileBlock{
		{Label: "on", Dockerfile: "RUN a", Enabled: true}, {Label: "off", Dockerfile: "RUN b"},
	}})
	require.NoError(t, err)
	assert.JSONEq(t, `{"type":"container","script":"x","blocks":[{"label":"on","dockerfile":"RUN a"}]}`, string(out))

	_, err = parseSpec(json.RawMessage(`{"type":"http","method":"GET","url":"https://x","body":{"kind":"xml"}}`))
	assert.Error(t, err)
}
