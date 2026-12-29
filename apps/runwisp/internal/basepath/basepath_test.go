// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package basepath

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalize(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""}, {"/", ""}, {"/runwisp", "/runwisp"}, {"/runwisp/", "/runwisp"},
		{" /apps/runwisp/ ", "/apps/runwisp"},
	}
	for _, c := range cases {
		got, err := Normalize(c.in)
		require.NoError(t, err, c.in)
		assert.Equal(t, c.want, got)
	}
	for _, bad := range []string{"runwisp", "//runwisp", "/runwisp?x=1", "/runwisp#x", "/run/../x", "/run//x", "/run wisp", "/run%2Fwisp"} {
		_, err := Normalize(bad)
		assert.Error(t, err, bad)
	}
}

func TestJoinStripAndExternalURL(t *testing.T) {
	assert.Equal(t, "/apps/runwisp/api", Join("/apps/runwisp", "/api"))
	assert.Equal(t, "/apps/runwisp", Join("/apps/runwisp", "/"))
	assert.Equal(t, "/", Join("", "/"))
	p, ok := Strip("/apps/runwisp", "/apps/runwisp/tasks/x")
	assert.True(t, ok)
	assert.Equal(t, "/tasks/x", p)
	p, ok = Strip("/apps/runwisp", "/apps/runwispx")
	assert.False(t, ok)
	assert.Equal(t, "/apps/runwispx", p)
	assert.Equal(t, "https://example.com/apps/runwisp", ExternalURL("https://example.com", "/apps/runwisp"))
	assert.Equal(t, "https://example.com/apps/runwisp", ExternalURL("https://example.com/apps/runwisp/", "/apps/runwisp"))
}
