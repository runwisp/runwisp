// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !unix

package procstat

// Self reads nothing where there is no getrusage.
func Self() Reading { return Reading{} }
