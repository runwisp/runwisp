// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package configedit

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
)

// ErrIncludeNeedsManualWiring means the operator's own [daemon].include doesn't
// cover the staging file. RunWisp never rewrites that list, so the caller must
// write nothing and say what to add.
var ErrIncludeNeedsManualWiring = errors.New("daemon.include needs manual wiring")

// EnsureStagingInclude wires the runwisp.d glob into [daemon].include as a text
// edit that leaves the operator's other bytes alone. It inserts the key or
// appends a [daemon] table; changed is false when the include already covers the
// staging file, and an include that doesn't is ErrIncludeNeedsManualWiring.
// rootDir anchors relative patterns.
func EnsureStagingInclude(rootTOML []byte, rootDir string) (out []byte, changed bool, err error) {
	staging := config.StagingFilePath(rootDir)

	rootTOML = config.TrimBOM(rootTOML)
	var probe struct {
		Daemon struct {
			Include []string `toml:"include"`
		} `toml:"daemon"`
	}
	if err := toml.Unmarshal(rootTOML, &probe); err != nil {
		return nil, false, fmt.Errorf("parse root config: %w", err)
	}

	if includeCovers(probe.Daemon.Include, rootDir, staging) {
		return rootTOML, false, nil
	}
	// nil means the key is absent; anything else is the operator's own list.
	if probe.Daemon.Include != nil {
		return nil, false, ErrIncludeNeedsManualWiring
	}

	return insertDaemonKey(rootTOML, stagingIncludeLine()), true, nil
}

func stagingIncludeLine() string {
	return fmt.Sprintf("include = [%q]\n", config.StagingIncludeGlob)
}

// includeCovers matches on patterns rather than on the filesystem, because the
// staging file may not exist yet.
func includeCovers(patterns []string, rootDir, stagingAbs string) bool {
	for _, p := range patterns {
		abs := p
		if !filepath.IsAbs(abs) {
			abs = filepath.Join(rootDir, p)
		}
		if resolved, err := filepath.Abs(abs); err == nil {
			abs = resolved
		}
		if ok, _ := filepath.Match(abs, stagingAbs); ok {
			return true
		}
	}
	return false
}

// daemonHeaderEnd returns the offset just past the `[daemon]` header line.
// Lines inside a multi-line string are skipped.
func daemonHeaderEnd(text string) (int, bool) {
	for _, ln := range scanTOMLLines(text) {
		if !ln.Code {
			continue
		}
		if name, array, ok := tableHeader(ln.Text); ok && !array && name == "daemon" {
			return ln.End, true
		}
	}
	return 0, false
}

// ensureTrailingNewline keeps an insertion from fusing two lines. Empty stays
// empty.
func ensureTrailingNewline(text string) string {
	if text == "" || strings.HasSuffix(text, "\n") {
		return text
	}
	return text + "\n"
}

// insertDaemonKey inserts keyLine right after the [daemon] header, or in a new
// table at the end.
func insertDaemonKey(rootTOML []byte, keyLine string) []byte {
	text := ensureTrailingNewline(string(rootTOML))
	if end, ok := daemonHeaderEnd(text); ok {
		return []byte(text[:end] + keyLine + text[end:])
	}
	return []byte(text + "\n[daemon]\n" + keyLine)
}
