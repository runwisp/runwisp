// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux && !darwin

package server

import "github.com/runwisp/runwisp/apps/runwisp/internal/model"

// populatePlatformSample reports the daemon's own Go heap and zero CPU, as there
// is no host backend here.
func populatePlatformSample(s *model.MetricsSample) {
	populateFallbackSample(s)
}
