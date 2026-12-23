// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux

package runtime

// releaseBinaryPages is Linux-only: macOS doesn't count clean file-backed pages in
// a process's footprint.
func releaseBinaryPages() {}
