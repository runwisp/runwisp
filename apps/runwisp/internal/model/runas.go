// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package model

import (
	"fmt"
	"strings"
)

// ParseRunUserSpec splits `user` or `user:group`, each a name or a numeric id. It
// checks only the shape: the executor resolves accounts at run time, since they
// may not exist when the config is validated. An empty spec keeps the daemon's own
// identity.
func ParseRunUserSpec(spec string) (user, group string, err error) {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" {
		return "", "", nil
	}
	parts := strings.Split(trimmed, ":")
	if len(parts) > 2 {
		return "", "", fmt.Errorf("%q has too many ':' separators; use \"user\" or \"user:group\"", spec)
	}
	user = strings.TrimSpace(parts[0])
	if user == "" {
		return "", "", fmt.Errorf("%q has an empty user", spec)
	}
	if len(parts) == 2 {
		group = strings.TrimSpace(parts[1])
		if group == "" {
			return "", "", fmt.Errorf("%q has an empty group after ':'", spec)
		}
	}
	return user, group, nil
}
