// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"strconv"
	"sync"
	"testing"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
)

// A reload and a station welcome editing DaemonInfo at once both land.
func TestUpdateDaemonInfo_ConcurrentEditsBothLand(t *testing.T) {
	s := newServerForInstanceTest(t)
	var wg sync.WaitGroup
	for i := range 200 {
		wg.Go(func() {
			s.UpdateDaemonInfo(func(info *model.DaemonInfo) { info.Name = "name-" + strconv.Itoa(i) })
		})
		wg.Go(func() {
			s.UpdateDaemonInfo(func(info *model.DaemonInfo) { info.StationURL = "https://station.example/runners/r" })
		})
	}
	wg.Wait()
	info := s.stats.GetDaemonInfo()
	assert.Equal(t, "https://station.example/runners/r", info.StationURL)
	assert.NotEmpty(t, info.Name)
	assert.Equal(t, "fp-test", info.Fingerprint, "untouched fields survive")
}
