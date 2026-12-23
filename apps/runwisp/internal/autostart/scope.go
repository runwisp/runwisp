// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package autostart

// ScopeDetection says which scope this host is installed under, so status,
// stop and the like find the unit without being told.
type ScopeDetection struct {
	// SystemPath and UserPath are where each scope's unit would live. Empty
	// means the scope can't exist here: macOS has no system-wide install, and
	// the user scope needs a fingerprint.
	SystemPath string
	UserPath   string

	SystemFound bool
	UserFound   bool
}

// DetectScope stats both candidate paths. Both can be installed; the caller
// decides whether to refuse or pick one.
func DetectScope(deps Deps) ScopeDetection {
	d := ScopeDetection{}
	d.SystemPath, d.UserPath = ScopeCandidates(deps)
	if d.SystemPath != "" {
		if _, err := deps.FS.Stat(d.SystemPath); err == nil {
			d.SystemFound = true
		}
	}
	if d.UserPath != "" {
		if _, err := deps.FS.Stat(d.UserPath); err == nil {
			d.UserFound = true
		}
	}
	return d
}
