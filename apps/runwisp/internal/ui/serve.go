// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package ui serves the web dashboard embedded in the binary.
package ui

import (
	"embed"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"

	"github.com/go-chi/chi/v5"
)

//go:embed all:dist
var uiFiles embed.FS

const (
	indexHTML   = "index.html"
	errInternal = "internal error"
)

// Mount serves the embedded dashboard under "/*". A malformed asset tree fails
// here at startup, not in a request.
func Mount(router chi.Router) error {
	stripped, err := fs.Sub(uiFiles, "dist")
	if err != nil {
		return fmt.Errorf("ui: open embedded dist: %w", err)
	}
	router.Get("/*", func(w http.ResponseWriter, req *http.Request) {
		serve(stripped, w, req)
	})
	return nil
}

func serve(stripped fs.FS, w http.ResponseWriter, req *http.Request) {
	reqPath := strings.TrimPrefix(path.Clean("/"+req.URL.Path), "/")
	if reqPath == "" || reqPath == "." {
		reqPath = indexHTML
	}

	// An unknown API path must answer like the API (a JSON error), not hand a
	// client the SPA shell with a 200.
	if reqPath == "api" || strings.HasPrefix(reqPath, "api/") {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"title":"Not Found","status":404,"detail":"No such API route"}`)
		return
	}

	if tryServeFile(stripped, w, req, reqPath) {
		return
	}

	// Browser navigations always accept HTML, and task names may hold dots, so
	// /tasks/backup.daily must reach the SPA fallback. Other requests with an
	// extension are missing assets.
	acceptsHTML := strings.Contains(req.Header.Get("Accept"), "text/html")
	if strings.HasPrefix(reqPath, "_app/") || (path.Ext(reqPath) != "" && !acceptsHTML) {
		http.NotFound(w, req)
		return
	}

	// SPA fallback: every other unmatched path gets the root index.html.
	if !tryServeFile(stripped, w, req, indexHTML) {
		http.NotFound(w, req)
	}
}

// tryServeFile returns true when it handled the request, even with an error.
func tryServeFile(stripped fs.FS, w http.ResponseWriter, req *http.Request, reqPath string) bool {
	// The guard embed.FS.Open applies itself: no "..", leading "/" or "." segment,
	// so a user-controlled reqPath can't escape the embedded tree. The
	// //NOSONAR sits on the Open call — the exact sink gosecurity:S2083 flags —
	// so it stays with the sink if this function is moved.
	if !fs.ValidPath(reqPath) {
		return false
	}
	f, err := stripped.Open(reqPath) //NOSONAR: reqPath is path.Clean'd + fs.ValidPath-checked and confined to a read-only embed.FS
	if err != nil {
		return false
	}
	defer f.Close()

	stat, statErr := f.Stat()
	if statErr != nil {
		http.Error(w, errInternal, http.StatusInternalServerError)
		return true
	}
	if stat.IsDir() {
		return false
	}

	http.ServeContent(w, req, reqPath, stat.ModTime(), f.(io.ReadSeeker))
	return true
}
