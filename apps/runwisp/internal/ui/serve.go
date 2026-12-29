// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package ui serves the web dashboard embedded in the binary.
package ui

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"regexp"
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
func Mount(router chi.Router, basePath string) error {
	stripped, err := fs.Sub(uiFiles, "dist")
	if err != nil {
		return fmt.Errorf("ui: open embedded dist: %w", err)
	}
	router.Get("/*", func(w http.ResponseWriter, req *http.Request) {
		serveBase(stripped, w, req, basePath)
	})
	return nil
}

func serve(stripped fs.FS, w http.ResponseWriter, req *http.Request) {
	serveBase(stripped, w, req, "")
}

func serveBase(stripped fs.FS, w http.ResponseWriter, req *http.Request, basePath string) {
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

	if tryServeFile(stripped, w, req, reqPath, basePath) {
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
	if !tryServeFile(stripped, w, req, indexHTML, basePath) {
		http.NotFound(w, req)
	}
}

// tryServeFile returns true when it handled the request, even with an error.
func tryServeFile(stripped fs.FS, w http.ResponseWriter, req *http.Request, reqPath, basePath string) bool {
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
	if basePath != "" && path.Ext(reqPath) == ".html" {
		data, err := io.ReadAll(f)
		if err != nil {
			http.Error(w, errInternal, http.StatusInternalServerError)
			return true
		}
		data = injectBasePath(data, basePath)
		http.ServeContent(w, req, reqPath, stat.ModTime(), bytes.NewReader(data))
		return true
	}

	http.ServeContent(w, req, reqPath, stat.ModTime(), f.(io.ReadSeeker))
	return true
}

var (
	rootURLAttr = regexp.MustCompile(`(?i)\b(href|src)="/`)
	rootImport  = regexp.MustCompile(`import\("/`)
	scriptBlock = regexp.MustCompile(`(?s)<script(?:\s[^>]*)?>(.*?)</script>`)
)

// injectBasePath retargets a prebuilt SvelteKit shell at the daemon's runtime
// base. SvelteKit's client router already accepts base in its boot payload; this
// supplies it and makes the shell's asset URLs use the same value. The boot
// script is covered by a CSP hash, so that hash is updated with it.
func injectBasePath(html []byte, basePath string) []byte {
	before := scriptBlock.FindAllSubmatch(html, -1)
	hashes := make(map[string]bool, len(before))
	for _, m := range before {
		sum := sha256.Sum256(m[1])
		hashes[base64.StdEncoding.EncodeToString(sum[:])] = true
	}

	out := rootURLAttr.ReplaceAll(html, []byte(`$1="`+basePath+`/`))
	out = rootImport.ReplaceAll(out, []byte(`import("`+basePath+`/`))
	out = bytes.ReplaceAll(out, []byte(`base: ""`), []byte(`base: "`+basePath+`"`))
	out = bytes.Replace(out, []byte("<head>"), []byte(`<head><meta name="runwisp-base" content="`+basePath+`">`), 1)

	after := scriptBlock.FindAllSubmatch(out, -1)
	if len(before) == len(after) {
		for i, old := range before {
			sum := sha256.Sum256(old[1])
			key := base64.StdEncoding.EncodeToString(sum[:])
			if !hashes[key] {
				continue
			}
			nsum := sha256.Sum256(after[i][1])
			out = bytes.ReplaceAll(out, []byte("'sha256-"+key+"'"), []byte("'sha256-"+base64.StdEncoding.EncodeToString(nsum[:])+"'"))
		}
	}
	return out
}
