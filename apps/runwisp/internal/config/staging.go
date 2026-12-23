// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import "path/filepath"

// The two-tier config layout: a root runwisp.toml the operator owns, plus a
// machine-owned staging file that `runwisp import` writes and `runwisp promote`
// moves entries out of. The loader and internal/configedit share these paths.

// ImportedStagingBase is the staging file. Its tasks are model.SourceStaged.
const ImportedStagingBase = "imported.toml"

const ImportedStagingSubdir = "runwisp.d"

const StagingIncludeGlob = ImportedStagingSubdir + "/*.toml"

// StagingRelPath is relative to the root config's directory, as in the include
// line and the CLI output. StagingFilePath is the absolute form.
func StagingRelPath() string {
	return filepath.Join(ImportedStagingSubdir, ImportedStagingBase)
}

func StagingFilePath(rootDir string) string {
	p := filepath.Join(rootDir, ImportedStagingSubdir, ImportedStagingBase)
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}
