// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux

package runtime

// releaseBinaryPages is Linux-only: macOS does not count clean file-backed
// pages toward the footprint it reports for a process.
func releaseBinaryPages() {}
