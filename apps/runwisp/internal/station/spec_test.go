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
	blocks := []model.DockerfileBlock{{Label: "on", Dockerfile: "RUN a", Enabled: true}, {Label: "off", Dockerfile: "RUN b"}}
	out, err := marshalSpec(&model.ContainerExecution{Script: "x", BaseImage: "alpine", Blocks: blocks})
	require.NoError(t, err)
	assert.JSONEq(t, `{"type":"container","script":"x","baseImage":"alpine","blocks":[{"label":"on","dockerfile":"RUN a"}]}`, string(out))

	// A raw Dockerfile replaces the image and blocks, so they aren't sent.
	out, err = marshalSpec(&model.ContainerExecution{Script: "x", BaseImage: "alpine", Blocks: blocks, Dockerfile: "FROM b"})
	require.NoError(t, err)
	assert.JSONEq(t, `{"type":"container","script":"x","dockerfile":"FROM b"}`, string(out))

	// A container spec has exactly one of a Dockerfile and a base image, and
	// the error says which way it's wrong: a spec with neither used to be told
	// "not both".
	for bad, want := range map[string]string{
		`{"type":"container","script":"x"}`:                                                                     "needs a dockerfile or a baseImage",
		`{"type":"container","script":"x","blocks":[{"label":"l","dockerfile":"RUN a"}]}`:                       "needs a dockerfile or a baseImage",
		`{"type":"container","script":"x","baseImage":"a","dockerfile":"FROM b"}`:                               "not both",
		`{"type":"container","script":"x","blocks":[{"label":"l","dockerfile":"RUN a"}],"dockerfile":"FROM b"}`: "not both",
	} {
		_, err = parseSpec(json.RawMessage(bad))
		assert.ErrorContains(t, err, want, bad)
	}

	_, err = parseSpec(json.RawMessage(`{"type":"http","method":"GET","url":"https://x","body":{"kind":"xml"}}`))
	assert.Error(t, err)
}

// A param's type is always sent: runwisp.toml leaves a string param's empty.
// Params keep their declaration order, and each carries its key.
func TestTaskParamsSendTypeInOrder(t *testing.T) {
	got := taskParams([]model.TaskParam{{Kind: model.ParamEnv, Key: "B"}, {Kind: model.ParamArg, Key: "A", Type: model.ParamTypeNumber}})
	assert.Equal(t, []protocol.TaskParam{
		{Key: "B", Kind: protocol.ParamKindEnv, Type: protocol.ParamTypeString},
		{Key: "A", Kind: protocol.ParamKindArg, Type: protocol.ParamTypeNumber},
	}, got)
	assert.Nil(t, taskParams(nil))
}
