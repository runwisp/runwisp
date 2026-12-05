// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"testing"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestContainerIDInMountinfo(t *testing.T) {
	id := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for name, line := range map[string]string{
		"docker": "812 790 8:1 /var/lib/docker/containers/" + id + "/hostname /etc/hostname rw - ext4 /dev/sda1 rw",
		"podman": "812 790 0:46 /containers/storage/overlay-containers/" + id + "/userdata/hostname /etc/hostname rw - tmpfs tmpfs rw",
	} {
		m := containerIDInMountinfo.FindStringSubmatch(line)
		require.NotNil(t, m, name)
		assert.Equal(t, id, m[1], name)
	}
	assert.Nil(t, containerIDInMountinfo.FindStringSubmatch("26 25 0:23 / /proc rw - proc proc rw"))
}

func TestComposeProjectArgs_OmitsFileForOwnProject(t *testing.T) {
	assert.Equal(t, []string{"compose", "-p", "shop"},
		composeProjectArgs(&model.ComposeExecution{ProjectName: "shop"}))
}
