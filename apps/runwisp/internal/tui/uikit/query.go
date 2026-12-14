// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package uikit

import (
	"strings"

	tea "charm.land/bubbletea/v2"
)

// EditQuery applies one key to a one-line search query and reports whether the
// key edits text. Backspace arrives as ctrl+h from terminals that send ^H, and
// the word and line deletes match the shell's.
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

// IsBackspace reports whether the key deletes one character back.
func IsBackspace(msg tea.KeyPressMsg) bool {
	s := msg.String()
	return s == "backspace" || s == "ctrl+h"
}
