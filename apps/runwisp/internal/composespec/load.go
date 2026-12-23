// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package composespec

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"time"

	"github.com/compose-spec/compose-go/v2/cli"
	"github.com/compose-spec/compose-go/v2/loader"
	"github.com/compose-spec/compose-go/v2/types"
)

// Load parses a docker compose file without contacting a docker daemon.
// envFiles adds to compose's normal .env discovery. The project directory is
// always the directory of file, as for `docker compose -f file`: it names the
// project, locates .env and anchors relative bind mounts.
func Load(file string, profiles, envFiles []string) (*Project, error) {
	if file == "" {
		return nil, errors.New("compose file path is required")
	}
	absFile, err := filepath.Abs(file)
	if err != nil {
		return nil, fmt.Errorf("resolve compose file path: %w", err)
	}

	projectOpts, err := cli.NewProjectOptions(
		[]string{absFile},
		cli.WithWorkingDirectory(filepath.Dir(absFile)),
		cli.WithProfiles(profiles),
		cli.WithEnvFiles(envFiles...),
		cli.WithOsEnv,
		cli.WithDotEnv,
		// Only names and a few fields are needed, so a file that fails the
		// strict consistency check still enumerates.
		cli.WithLoadOptions(func(o *loader.Options) {
			o.SkipConsistencyCheck = true
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("build compose project options: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	project, err := projectOpts.LoadProject(ctx)
	if err != nil {
		return nil, fmt.Errorf("load compose file %s: %w", file, err)
	}

	names := slices.Sorted(maps.Keys(project.Services))

	services := make([]Service, 0, len(names))
	for _, name := range names {
		svc := project.Services[name]
		var grace time.Duration
		if svc.StopGracePeriod != nil {
			grace = time.Duration(*svc.StopGracePeriod)
		}
		services = append(services, Service{
			Name:            name,
			StopGracePeriod: grace,
			Image:           svc.Image,
			BindSources:     bindMountSources(svc.Volumes),
			Labels:          svc.Labels,
		})
	}

	return &Project{Name: project.Name, Services: services}, nil
}

// bindMountSources returns host paths, which compose-go has already made
// absolute.
func bindMountSources(volumes []types.ServiceVolumeConfig) []string {
	var sources []string
	for _, v := range volumes {
		if v.Type == types.VolumeTypeBind && v.Source != "" {
			sources = append(sources, v.Source)
		}
	}
	return sources
}
