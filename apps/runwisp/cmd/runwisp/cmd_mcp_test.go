// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mcpSession connects an MCP client to a server whose daemon is h.
func mcpSession(t *testing.T, h http.Handler, readOnly bool) *mcp.ClientSession {
	t.Helper()
	f, _, _ := serveServiceSocket(t, h)
	server, err := newMCPServer(f, remoteFlags{}, readOnly)
	require.NoError(t, err)
	serverSide, clientSide := mcp.NewInMemoryTransports()
	_, err = server.Connect(t.Context(), serverSide, nil)
	require.NoError(t, err)
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(t.Context(), clientSide, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func TestMCP_CallsTheOperationOfTheAPI(t *testing.T) {
	const longRun = "01J00000000000000000000001"
	// The daemon answers with the request it got.
	session := mcpSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/runs/"+longRun+"/log/raw" {
			_, _ = io.WriteString(w, strings.Repeat("x", mcpMaxText+1))
			return
		}
		body, _ := io.ReadAll(r.Body)
		_, _ = fmt.Fprintf(w, "%s %s %s", r.Method, r.URL.RequestURI(), body)
	}), false)

	for _, tt := range []struct {
		name, tool string
		args       map[string]any
		want       string
		failed     bool
	}{
		{"query", "listRuns", map[string]any{"offset": 1000000, "isFailure": true, "search": "a b"}, "isFailure=true&limit=50&offset=1000000&search=a+b ", false},
		{"path and body", "runTask", map[string]any{"taskName": "a.b", "wait": true, "body": map[string]any{"params": map[string]any{"n": "1"}}}, `POST /api/tasks/a.b/run?wait=true&waitTimeout=120 {"params":{"n":"1"}}`, false},
		{"refused", "listRuns", map[string]any{"task": "x"}, `["task"]`, true},
		{"cut", "getLogRaw", map[string]any{"runId": longRun}, "[cut here", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tt.tool, Arguments: tt.args})
			require.NoError(t, err)
			require.Len(t, res.Content, 1)
			assert.Equal(t, tt.failed, res.IsError)
			assert.Contains(t, res.Content[0].(*mcp.TextContent).Text, tt.want)
		})
	}
}

func mcpToolNames(t *testing.T, readOnly bool) []string {
	t.Helper()
	res, err := mcpSession(t, http.NotFoundHandler(), readOnly).ListTools(t.Context(), nil)
	require.NoError(t, err)
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
		if readOnly {
			assert.True(t, tool.Annotations.ReadOnlyHint, tool.Name)
		}
	}
	return names
}

func TestMCP_Tools(t *testing.T) {
	all, look := mcpToolNames(t, false), mcpToolNames(t, true)
	for _, name := range regexp.MustCompile(`\b(list|get|search|run)[A-Z]\w+`).FindAllString(mcpInstructions, -1) {
		assert.Contains(t, all, name, "the instructions name a tool that doesn't exist")
	}
	assert.Contains(t, all, "bulkDeleteRuns")
	assert.NotContains(t, look, "bulkDeleteRuns")
	assert.NotContains(t, look, "runTask")
	for _, name := range []string{"login", "createLaunchTicket", "getLocalCredentials", "mintViewerPassword", "hookRunTask", "answerChat", "replyToChat", "streamLog"} {
		assert.NotContains(t, all, name)
	}
}
