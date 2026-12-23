// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package uikit

import (
	"strings"

	tea "charm.land/bubbletea/v2"
)

// EditQuery applies one key to a search query and reports whether the key edits
// text. Some terminals send backspace as ctrl+h.
func EditQuery(q string, msg tea.KeyPressMsg) (string, bool) {
	switch msg.String() {
	case "backspace", "ctrl+h":
		r := []rune(q)
		if len(r) > 0 {
			r = r[:len(r)-1]
		}
		return string(r), true
	case "ctrl+w", "alt+backspace", "ctrl+backspace":
		q = strings.TrimRight(q, " ")
		return q[:strings.LastIndex(q, " ")+1], true
	case "ctrl+u":
		return "", true
	}
	if msg.Text != "" {
		return q + msg.Text, true
	}
	return q, false
}

func IsBackspace(msg tea.KeyPressMsg) bool {
	s := msg.String()
	return s == "backspace" || s == "ctrl+h"
}
