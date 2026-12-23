// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package model

import "fmt"

// InstanceLabel is a run's display name. With more than one instance configured
// it gets a 1-based suffix (name#1); instanceIndex is 0-based.
func InstanceLabel(taskName string, instanceIndex, instanceCount int) string {
	if instanceCount > 1 {
		return fmt.Sprintf("%s#%d", taskName, instanceIndex+1)
	}
	return taskName
}
