// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package uikit

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/assert"
)

func TestEditQuery(t *testing.T) {
	for _, tc := range []struct {
		q    string
		key  tea.KeyPressMsg
		want string
	}{
		{"ab", tea.KeyPressMsg{Code: 'c', Text: "c"}, "abc"},
		{"ab", tea.KeyPressMsg{Code: tea.KeyBackspace}, "a"},
		{"ab", tea.KeyPressMsg{Code: 'h', Mod: tea.ModCtrl}, "a"},
		{"", tea.KeyPressMsg{Code: tea.KeyBackspace}, ""},
		{"db backup ", tea.KeyPressMsg{Code: 'w', Mod: tea.ModCtrl}, "db "},
		{"db", tea.KeyPressMsg{Code: tea.KeyBackspace, Mod: tea.ModAlt}, ""},
		{"db backup", tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl}, ""},
	} {
		got, ok := EditQuery(tc.q, tc.key)
		assert.True(t, ok, tc.key.String())
		assert.Equal(t, tc.want, got, tc.key.String())
	}
	_, ok := EditQuery("ab", tea.KeyPressMsg{Code: tea.KeyUp})
	assert.False(t, ok, "keys that don't edit text are left alone")
}
