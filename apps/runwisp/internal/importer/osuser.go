// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package importer

import "os/user"

// SystemUserExists reports whether name is an account on this machine. It uses
// os/user as internal/executor does, so both agree on which names can run a job.
func SystemUserExists(name string) bool {
	if name == "" {
		return false
	}
	_, err := user.Lookup(name)
	return err == nil
}
