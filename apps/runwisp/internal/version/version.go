// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package version holds the release version, set at build time through ldflags
// by apps/runwisp/scripts/metadata.sh from CHANGELOG.md.
package version

var Version = "0.0.0-dev"

// Official is "1" only in release workflow builds. Other builds carry the same
// Version but stay out of the update check and `runwisp upgrade`.
var Official string

func IsOfficial() bool { return Official == "1" }
