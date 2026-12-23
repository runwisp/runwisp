// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package composespec is the only consumer of compose-go. It exposes a minimal
// Project/Service surface so the rest of the daemon never sees the library's
// types.
package composespec

import "time"

type Project struct {
	// Name is the project name compose resolves: COMPOSE_PROJECT_NAME, the
	// file's top-level `name:`, or the directory, normalized.
	Name string
	// Services is what remains after profile filtering, in loader order.
	Services []Service
}

type Service struct {
	Name string
	// StopGracePeriod is zero when the compose file sets none.
	StopGracePeriod time.Duration
	// Image includes the tag/digest. Empty for a `build:` service with no
	// `image:`.
	Image string
	// BindSources holds the absolute host path of every `type: bind` volume.
	BindSources []string
	// Labels is already interpolated.
	Labels map[string]string
}

func (p *Project) ServiceNames() []string {
	out := make([]string, len(p.Services))
	for i, s := range p.Services {
		out[i] = s.Name
	}
	return out
}

// Service returns nil when there is no such service.
func (p *Project) Service(name string) *Service {
	for i := range p.Services {
		if p.Services[i].Name == name {
			return &p.Services[i]
		}
	}
	return nil
}
