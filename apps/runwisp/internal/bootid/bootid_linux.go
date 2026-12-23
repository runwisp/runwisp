// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package bootid

import "os"

func Current() string { return fromProc(os.ReadFile) }

// Process returns "" when pid doesn't exist or can't be read.
func Process(pid int) string { return processFromProc(os.ReadFile, pid) }
