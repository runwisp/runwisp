// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package ui

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	indexBody     = "<html>index</html>"
	browserAccept = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
)

func testFS() fstest.MapFS {
	return fstest.MapFS{
		"index.html":     {Data: []byte(indexBody)},
		"favicon.svg":    {Data: []byte("<svg/>")},
		"_app/chunk.js":  {Data: []byte("console.log(1)")},
		"tasks/sub/x.js": {Data: []byte("console.log(2)")},
	}
}

func TestServe(t *testing.T) {
	tests := []struct {
		name            string
		path            string
		accept          string
		wantStatus      int
		wantBody        string
		wantContentType string
	}{
		{
			name:            "root serves index",
			path:            "/",
			wantStatus:      http.StatusOK,
			wantBody:        indexBody,
			wantContentType: "text/html",
		},
		{
			name:            "svg asset served with its content type",
			path:            "/favicon.svg",
			wantStatus:      http.StatusOK,
			wantContentType: "image/svg+xml",
		},
		{
			name:       "existing asset served with content type",
			path:       "/_app/chunk.js",
			wantStatus: http.StatusOK,
			wantBody:   "console.log(1)",
			// mime.TypeByExtension may append a charset; checked via prefix below.
			wantContentType: "text/javascript",
		},
		{
			name:       "extensionless SPA route falls back to index",
			path:       "/tasks/my-task",
			wantStatus: http.StatusOK,
			wantBody:   indexBody,
		},
		{
			name:       "navigation to dotted task name falls back to index",
			path:       "/tasks/backup.daily",
			accept:     browserAccept,
			wantStatus: http.StatusOK,
			wantBody:   indexBody,
		},
		{
			name:       "task name with colon falls back to index",
			path:       "/tasks/db:backup",
			wantStatus: http.StatusOK,
			wantBody:   indexBody,
		},
		{
			name:       "navigation to task name with colon and dot falls back to index",
			path:       "/tasks/db:backup.v2",
			accept:     browserAccept,
			wantStatus: http.StatusOK,
			wantBody:   indexBody,
		},
		{
			name:       "missing _app asset is 404 even for navigations",
			path:       "/_app/missing.js",
			accept:     browserAccept,
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "missing asset fetch is 404",
			path:       "/favicon.png",
			accept:     "image/avif,image/webp,*/*",
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "missing extension path without HTML accept is 404",
			path:       "/tasks/backup.daily",
			accept:     "*/*",
			wantStatus: http.StatusNotFound,
		},
		{
			name:            "unknown API path is a JSON 404, not the SPA",
			path:            "/api/nonexistent",
			accept:          browserAccept,
			wantStatus:      http.StatusNotFound,
			wantContentType: "application/problem+json",
		},
		{
			name:            "bare /api is a JSON 404",
			path:            "/api",
			wantStatus:      http.StatusNotFound,
			wantContentType: "application/problem+json",
		},
		{
			name:       "path merely starting with api is still SPA",
			path:       "/apiary",
			wantStatus: http.StatusOK,
			wantBody:   indexBody,
		},
		{
			name:       "traversal is collapsed and confined to the embedded FS",
			path:       "/../../etc/passwd",
			wantStatus: http.StatusOK,
			wantBody:   indexBody,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			if tt.accept != "" {
				req.Header.Set("Accept", tt.accept)
			}
			rec := httptest.NewRecorder()

			serve(testFS(), rec, req)

			require.Equal(t, tt.wantStatus, rec.Code)
			if tt.wantBody != "" {
				assert.Equal(t, tt.wantBody, rec.Body.String())
			}
			if tt.wantContentType != "" {
				assert.True(t, strings.HasPrefix(rec.Header().Get("Content-Type"), tt.wantContentType),
					"Content-Type %q does not start with %q", rec.Header().Get("Content-Type"), tt.wantContentType)
			}
		})
	}
}

func TestServeMissingIndexIs404(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/tasks/my-task", nil)
	rec := httptest.NewRecorder()

	serve(fstest.MapFS{}, rec, req)

	require.Equal(t, http.StatusNotFound, rec.Code)
}

func get(t *testing.T, h http.Handler, urlPath string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, urlPath, nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func TestHandlerAndMount(t *testing.T) {
	router := chi.NewRouter()
	require.NoError(t, Mount(router, ""))

	// The embedded dist has an index.html: the built UI, or the placeholder
	// scripts/ensure-ui-dist.sh writes when the UI was never built.
	rr := get(t, router, "/")
	assert.Equal(t, http.StatusOK, rr.Code)
}

func TestInjectBasePathTargetsShellAndKeepsCSPHash(t *testing.T) {
	const boot = `<script>base: "", import("/_app/start.js")</script>`
	html := []byte(`<html><head><link href="/_app/app.css" rel="stylesheet"><meta http-equiv="content-security-policy" content="script-src 'self' 'sha256-PLACEHOLDER'"></head><body>` + boot + `</body></html>`)
	// Build the expected old hash for the actual boot content.
	body := []byte("base: \"\", import(\"/_app/start.js\")")
	old := sha256.Sum256(body)
	html = bytes.ReplaceAll(html, []byte("PLACEHOLDER"), []byte(base64.StdEncoding.EncodeToString(old[:])))

	out := string(injectBasePath(html, "/apps/runwisp"))
	assert.Contains(t, out, `<meta name="runwisp-base" content="/apps/runwisp">`)
	assert.Contains(t, out, `href="/apps/runwisp/_app/app.css"`)
	assert.Contains(t, out, `base: "/apps/runwisp"`)
	assert.Contains(t, out, `import("/apps/runwisp/_app/start.js")`)
	assert.NotContains(t, out, base64.StdEncoding.EncodeToString(old[:]), "the changed boot script gets a fresh CSP hash")
}
