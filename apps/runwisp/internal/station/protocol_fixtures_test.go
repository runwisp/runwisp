// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

// fixturesDir holds one full envelope per message type, shared with the
// station so both sides decode the same frames.
const fixturesDir = "../../../../packages/asyncapi/fixtures"

// grepTermsFixture sits with the envelopes but is a list of log:search matcher
// cases (logsearch runs them), not a message.
const grepTermsFixture = "log-search-terms.json"

// payloadTypes decodes each message's data; nil means it carries none.
var payloadTypes = map[string]func() any{
	"auth:init":          func() any { return &protocol.AuthInit{} },
	"auth:challenge":     func() any { return &protocol.AuthChallenge{} },
	"auth:proof":         func() any { return &protocol.AuthProof{} },
	"hello":              func() any { return &protocol.Hello{} },
	"welcome":            func() any { return &protocol.Welcome{} },
	"goodbye":            func() any { return &protocol.Goodbye{} },
	"ping":               nil,
	"pong":               nil,
	"result":             nil, // the fixture is a refusal: error, no data
	"ack":                func() any { return &protocol.Ack{} },
	"cancel":             func() any { return &protocol.Cancel{} },
	"agent:update":       func() any { return &protocol.AgentUpdate{} },
	"agent:stats":        func() any { return &protocol.AgentStats{} },
	"agent:restart":      func() any { return &protocol.Empty{} },
	"agent:upgrade":      func() any { return &protocol.AgentUpgrade{} },
	"tasks:sync":         func() any { return &protocol.TasksSync{} },
	"execution:dispatch": func() any { return &protocol.ExecutionDispatch{} },
	"execution:stop":     func() any { return &protocol.ExecutionStop{} },
	"execution:update":   func() any { return &protocol.ExecutionUpdate{} },
	"log:subscribe":      func() any { return &protocol.LogSubscribe{} },
	"log:lines":          func() any { return &protocol.LogLines{} },
	"log:search":         func() any { return &protocol.LogSearch{} },
	"log:search:hits":    func() any { return &protocol.LogSearchHits{} },
	"usage:subscribe":    func() any { return &protocol.UsageSubscribe{} },
	"usage:chunks":       func() any { return &protocol.UsageChunks{} },
	"usage:report":       func() any { return &protocol.UsageReport{} },
	"usage:current":      func() any { return &protocol.Empty{} },
	"upload:request":     func() any { return &protocol.UploadRequest{} },
	"service:apply":      func() any { return &protocol.ServiceApply{} },
	"service:control":    func() any { return &protocol.ServiceControl{} },
	"service:remove":     func() any { return &protocol.ServiceRemove{} },
	"service:status":     func() any { return &protocol.ServiceStatus{} },
}

// TestFixturesCoverTheSpec: every message the spec names has a fixture and a
// payload type here, and nothing else does.
func TestFixturesCoverTheSpec(t *testing.T) {
	spec, err := os.ReadFile(filepath.Join(fixturesDir, "..", "asyncapi.yaml"))
	require.NoError(t, err)
	var names []string
	for _, m := range regexp.MustCompile(`(?m)^      name: ([a-z:]+)$`).FindAllSubmatch(spec, -1) {
		names = append(names, string(m[1]))
	}
	files, err := filepath.Glob(filepath.Join(fixturesDir, "*.json"))
	require.NoError(t, err)
	var fixtures []string
	for _, f := range files {
		if filepath.Base(f) == grepTermsFixture {
			continue
		}
		fixtures = append(fixtures, strings.ReplaceAll(strings.TrimSuffix(filepath.Base(f), ".json"), "_", ":"))
	}
	var typed []string
	for name := range payloadTypes {
		typed = append(typed, name)
	}
	assert.ElementsMatch(t, names, fixtures)
	assert.ElementsMatch(t, names, typed)
}

// TestFixturesRoundTrip decodes each fixture into the generated types and
// encodes it back unchanged: a renamed field or a lost value breaks it.
func TestFixturesRoundTrip(t *testing.T) {
	for typ, newPayload := range payloadTypes {
		t.Run(typ, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(fixturesDir, strings.ReplaceAll(typ, ":", "_")+".json"))
			require.NoError(t, err)

			var env protocol.Envelope
			require.NoError(t, json.Unmarshal(raw, &env))
			assert.Equal(t, typ, env.Type)
			again, err := json.Marshal(env)
			require.NoError(t, err)
			assert.JSONEq(t, string(raw), string(again))

			if newPayload == nil {
				assert.Empty(t, env.Data)
				return
			}
			dec := json.NewDecoder(strings.NewReader(string(env.Data)))
			dec.DisallowUnknownFields()
			payload := newPayload()
			require.NoError(t, dec.Decode(payload), "every fixture field exists in the generated type")
			data, err := json.Marshal(payload)
			require.NoError(t, err)
			assert.JSONEq(t, string(env.Data), string(data))
		})
	}
}

// TestFixturesMatchTheSchema validates each fixture's envelope and payload
// against the spec's own JSON schema, which says more than the generated
// types do (patterns, minimums, required fields, cross-field rules).
func TestFixturesMatchTheSchema(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(fixturesDir, "..", "asyncapi.yaml"))
	require.NoError(t, err)
	var spec map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &spec))
	asJSON, err := json.Marshal(spec)
	require.NoError(t, err)
	doc, err := jsonschema.UnmarshalJSON(strings.NewReader(string(asJSON)))
	require.NoError(t, err)
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft7) // AsyncAPI 2.6 schemas are draft-07
	require.NoError(t, c.AddResource("asyncapi.json", doc))
	envelope, err := c.Compile("asyncapi.json#/components/schemas/Envelope")
	require.NoError(t, err)

	messages := spec["components"].(map[string]any)["messages"].(map[string]any)
	for key, m := range messages {
		name := m.(map[string]any)["name"].(string)
		t.Run(name, func(t *testing.T) {
			payload, err := c.Compile("asyncapi.json#/components/messages/" + key + "/payload")
			require.NoError(t, err)
			fixture, err := os.ReadFile(filepath.Join(fixturesDir, strings.ReplaceAll(name, ":", "_")+".json"))
			require.NoError(t, err)
			env, err := jsonschema.UnmarshalJSON(strings.NewReader(string(fixture)))
			require.NoError(t, err)
			require.NoError(t, envelope.Validate(env))
			if data, ok := env.(map[string]any)["data"]; ok {
				require.NoError(t, payload.Validate(data))
			}
		})
	}
}

// A continued log line continues the line before it, so it has that line's
// stream. The schema can't say that, so it is checked here.
func TestLogLinesFixtureContinuesItsStream(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(fixturesDir, "log_lines.json"))
	require.NoError(t, err)
	var env struct{ Data protocol.LogLines }
	require.NoError(t, json.Unmarshal(raw, &env))
	lines := env.Data.Lines
	for i, l := range lines {
		if l.Continued {
			require.Positive(t, i, "a continued line needs the line before it")
			assert.Equal(t, lines[i-1].N+1, l.N)
			assert.Equal(t, lines[i-1].Stream, l.Stream, "line %d", l.N)
		}
	}
}
