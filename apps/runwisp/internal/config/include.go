// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/runwisp/runwisp/apps/runwisp/internal/cronprobe"
	"github.com/runwisp/runwisp/apps/runwisp/internal/importer"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// loadWithIncludes merges the root config with the files [daemon].include
// matches, root first, then in lexicographic order. A task, service,
// compose-alias or notifier name defined twice is a hard error naming both
// files. [daemon], [storage], [defaults] and [notify] are root-only, and an
// included file can't include others.
func loadWithIncludes(path string, root *tomlConfig) (*Config, entrySources, error) {
	rootDir := filepath.Dir(path)
	rootAbs, err := filepath.Abs(path)
	if err != nil {
		rootAbs = path
	}

	src := entrySources{root: rootDir, byName: map[string]string{}}
	for _, name := range entryNames(root) {
		src.byName[name] = rootAbs
	}

	globs, matched, err := resolveIncludes(root.Daemon.Include, rootDir, path)
	if err != nil {
		return nil, entrySources{}, err
	}

	for _, incPath := range matched {
		if err := mergeIncludeFile(root, incPath, path, src.byName); err != nil {
			return nil, entrySources{}, err
		}
	}

	// Before buildConfig, so defaults, validation and the reload diff treat a
	// cron-sourced task like a hand-written one.
	cron, err := mergeCronSources(root, root.Daemon.IncludeCron, rootDir, path, src.byName, matched)
	if err != nil {
		return nil, entrySources{}, err
	}

	cfg, err := buildConfig(root)
	if err != nil {
		return nil, entrySources{}, err
	}
	cfg.origins = src.byName
	markProvenance(cfg, rootDir, cron.originSet())
	cfg.includeFiles = matched
	cfg.includeGlobs = globs
	cfg.cronMerge = cron
	// Needs markProvenance's result. Skipped without crontabs, so such a config
	// never execs systemctl.
	if len(cron.cronFiles) > 0 {
		cfg.cronDaemon = cronprobe.Probe()
	}
	markCronHold(cfg)
	// After buildConfig, so the notifiers that could deliver MAILTO are known.
	dropAnsweredFindings(cfg)
	return cfg, src, nil
}

// markProvenance stamps Task.Source and Task.SourceFile. It compares exact
// paths, so an unrelated file named imported.toml isn't taken for the staging
// file. Entries with no recorded origin (compose-generated) stay native.
func markProvenance(cfg *Config, rootDir string, cronFiles map[string]bool) {
	staging := StagingFilePath(rootDir)
	for i := range cfg.Tasks {
		origin := cfg.OriginFile(cfg.Tasks[i].Name)
		switch {
		case origin == "":
			continue
		case cronFiles[origin]:
			cfg.Tasks[i].Source = model.SourceCron
		case origin == staging:
			cfg.Tasks[i].Source = model.SourceStaged
		default:
			continue // the operator's own TOML
		}
		cfg.Tasks[i].SourceFile = origin
	}
}

// markCronHold stamps Task.HeldBy on the tasks a live system cron still fires,
// so the scheduler leaves them alone. This gate is what makes double execution
// impossible rather than merely warned about.
//
// It decides per source file: a crontab-format file outside cron's own paths is
// RunWisp's alone even while cron runs. It both sets and clears, because
// WithCronHold re-runs it on a live config. Returns the names that changed.
func markCronHold(cfg *Config) (changed []string) {
	for i := range cfg.Tasks {
		task := &cfg.Tasks[i]
		want := model.HeldByNothing
		if task.Source == model.SourceCron && heldByLiveCron(cfg.cronDaemon, task.SourceFile) {
			want = model.HeldByCron
		}
		if task.HeldBy != want {
			task.HeldBy = want
			changed = append(changed, task.Name)
		}
	}
	return changed
}

// heldByLiveCron asks about the scheduler that reads this file: cron, or
// anacron for /etc/anacrontab.
func heldByLiveCron(state cronprobe.State, file string) bool {
	return state.Live && importer.CronOwnsPath(file) ||
		state.AnacronLive && importer.AnacronOwnsPath(file)
}

// WithCronHold re-derives the holds against a fresh liveness answer, without
// re-reading runwisp.toml. Nil changed means the returned config can be ignored.
//
// It must copy the Tasks: the registry shares those pointers with concurrent
// readers, so flipping HeldBy in place would be a data race.
func WithCronHold(cfg *Config, state cronprobe.State) (updated *Config, changed []string) {
	if cfg == nil {
		return nil, nil
	}
	next := *cfg
	next.Tasks = make([]model.Task, len(cfg.Tasks))
	copy(next.Tasks, cfg.Tasks)
	next.cronDaemon = state

	changed = markCronHold(&next)
	if len(changed) == 0 {
		return cfg, nil
	}
	// A hold only affects cron-sourced tasks, which never count toward a
	// pile-up, so the schedule warnings stay valid.
	return &next, changed
}

// mergeIncludeFile folds one included file into root, rejecting nested includes
// and root-only tables.
func mergeIncludeFile(root *tomlConfig, incPath, rootPath string, byName map[string]string) error {
	incDir := filepath.Dir(incPath)
	data, err := os.ReadFile(incPath)
	if err != nil {
		return fmt.Errorf("failed to read included config %s: %w", incPath, err)
	}
	inc, err := parseWire(data, incDir)
	if err != nil {
		return fmt.Errorf("included config %s: %w", incPath, err)
	}
	if len(inc.Daemon.Include) > 0 {
		return fmt.Errorf("included config %s sets [daemon].include; includes may not be nested (included from %s)", incPath, rootPath)
	}
	if err := assertNoSingletons(inc, incPath); err != nil {
		return err
	}
	return mergeWire(root, inc, incPath, byName)
}

// entryNames returns the task, service and compose-alias names, which share one
// namespace across files.
func entryNames(w *tomlConfig) []string {
	return slices.Concat(
		slices.Collect(maps.Keys(w.Tasks)),
		slices.Collect(maps.Keys(w.Services)),
		slices.Collect(maps.Keys(w.Compose)),
	)
}

// resolveIncludes returns the absolute patterns and the sorted, deduplicated
// matches without the root config itself. No matches is not an error.
func resolveIncludes(patterns []string, rootDir, rootPath string) (resolvedGlobs, matched []string, err error) {
	rootAbs, _ := filepath.Abs(rootPath)
	seen := map[string]struct{}{}
	for _, pat := range patterns {
		abs, err := resolvePath(rootDir, pat)
		if err != nil {
			return nil, nil, fmt.Errorf("daemon.include %q: %w", pat, err)
		}
		resolvedGlobs = append(resolvedGlobs, abs)
		hits, err := filepath.Glob(abs)
		if err != nil {
			return nil, nil, fmt.Errorf("daemon.include %q: %w", pat, err)
		}
		matched = appendGlobHits(matched, hits, rootAbs, seen)
	}
	slices.Sort(matched)
	return resolvedGlobs, matched, nil
}

// appendGlobHits appends the new hits, skipping the root config. Symlinks are
// resolved for the comparison, so one file reached two ways (Alpine links
// /var/spool/cron/crontabs to /etc/crontabs) is read once.
func appendGlobHits(matched, hits []string, rootAbs string, seen map[string]struct{}) []string {
	for _, h := range hits {
		ha, err := filepath.Abs(h)
		if err != nil {
			ha = h
		}
		if ha == rootAbs {
			continue
		}
		key := ha
		if real, err := filepath.EvalSymlinks(ha); err == nil {
			key = real
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		matched = append(matched, ha)
	}
	return matched
}

// assertNoSingletons rejects a root-only table in an included file. It runs
// after the nested-include check, whose message is more specific.
func assertNoSingletons(inc *tomlConfig, file string) error {
	sections := []struct {
		name string
		v    any
	}{
		{"[daemon]", inc.Daemon},
		{"[storage]", inc.Storage},
		{"[defaults]", inc.Defaults},
		{"[notify]", inc.Notify},
	}
	for _, s := range sections {
		if !reflect.ValueOf(s.v).IsZero() {
			return fmt.Errorf("included config %s sets %s; that table may only appear in the root config", file, s.name)
		}
	}
	return nil
}

func mergeWire(root, inc *tomlConfig, incPath string, byName map[string]string) error {
	if err := recordEntryOrigins(inc, incPath, byName); err != nil {
		return err
	}
	mergeEntryTables(root, inc)
	if err := mergeNotifiers(root, inc, incPath); err != nil {
		return err
	}
	root.Routes = append(root.Routes, inc.Routes...)
	return nil
}

// mergeNotifiers rejects a duplicate id. Notifier ids are their own namespace,
// separate from entry names.
func mergeNotifiers(root, inc *tomlConfig, incPath string) error {
	for id := range inc.Notifiers {
		if _, dup := root.Notifiers[id]; dup {
			return fmt.Errorf("duplicate notifier id %q: already declared in another file, redeclared in %s", id, incPath)
		}
	}
	mergeTable(&root.Notifiers, inc.Notifiers)
	return nil
}

// recordEntryOrigins rejects a name already claimed by another file. A repeat
// within one file is left for buildConfig to report.
func recordEntryOrigins(inc *tomlConfig, incPath string, byName map[string]string) error {
	for _, name := range entryNames(inc) {
		if prev, ok := byName[name]; ok {
			if prev == incPath {
				// Same file, e.g. [tasks.x] and [services.x].
				continue
			}
			return fmt.Errorf("duplicate task/service name %q defined in both %s and %s", name, prev, incPath)
		}
		byName[name] = incPath
	}
	return nil
}

func mergeEntryTables(root, inc *tomlConfig) {
	mergeTable(&root.Tasks, inc.Tasks)
	mergeTable(&root.Services, inc.Services)
	mergeTable(&root.Compose, inc.Compose)
}

func mergeTable[V any](dst *map[string]V, src map[string]V) {
	if *dst == nil {
		*dst = make(map[string]V, len(src))
	}
	maps.Copy(*dst, src)
}
