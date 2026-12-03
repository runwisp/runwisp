// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/composespec"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// ComposeAutoDiscoveryFilenames is the ordered fallback list `docker compose`
// itself uses. Auto-discovery picks the first one that exists next to the
// runwisp.toml file. Exposed so the first-run scaffold can offer the same
// detection without duplicating the list.
var ComposeAutoDiscoveryFilenames = []string{
	"compose.yaml",
	"compose.yml",
	"docker-compose.yaml",
	"docker-compose.yml",
}

// composeReservedKeys is the set of [compose.<alias>] scalar/array keys that
// are NOT per-service override sub-tables. A compose file with a service
// named identically to one of these reserved keys is rejected at expansion
// time with a helpful rename hint.
var composeReservedKeys = map[string]struct{}{
	"file":         {},
	"services":     {},
	"import":       {},
	"group":        {},
	"project_name": {},
	"profiles":     {},
	"env_file":     {},
	"working_dir":  {},
	"with_deps":    {},
	"pull":         {},
	"name_format":  {},
}

// composeDefaultsKey is the reserved [compose.<alias>.<key>] sub-table name that
// applies its override surface to every imported service (per-service tables win).
// A compose service named identically is rejected with a rename hint.
const composeDefaultsKey = "defaults"

// Compose block import strategy — the [compose.*] `import` key. This is a
// config-layer axis distinct from a task's execution ComposeMode: "services"
// emits one RunWisp service per compose service (each executed as ComposeModeRun),
// "stack" emits a single task managing the whole project (ComposeModeStack).
const (
	composeImportServices = "services"
	composeImportStack    = "stack"
)

var validComposeImport = []string{composeImportServices, composeImportStack}
var validComposePull = []string{
	model.ComposePullMissing,
	model.ComposePullAlways,
	model.ComposePullNever,
	"", // unset == default (missing) — handled at the backend
}

// namedComposePullValues lists validComposePull's entries worth naming in an
// error message, dropping the "" (unset-means-default) sentinel.
var namedComposePullValues = func() []string {
	named := make([]string, 0, len(validComposePull))
	for _, v := range validComposePull {
		if v != "" {
			named = append(named, v)
		}
	}
	return named
}()

// expandComposeBlocks consumes cfg.pendingComposeBlocks, enumerates each
// referenced compose file via composespec.Load, and appends a model.Task
// per imported service (services mode) or per project (stack mode). The
// generated tasks flow through resolveEnvLayers, ApplyDefaults and Validate
// like any hand-written [services.*] or [tasks.*] entry.
func expandComposeBlocks(cfg *Config, dirs entrySources) error {
	blocks := cfg.pendingComposeBlocks
	cfg.pendingComposeBlocks = nil
	if len(blocks) == 0 {
		return nil
	}

	existingNames := make(map[string]struct{}, len(cfg.Tasks))
	for i := range cfg.Tasks {
		existingNames[cfg.Tasks[i].Name] = struct{}{}
	}

	var notify []composeNotifySugar
	for _, alias := range slices.Sorted(maps.Keys(blocks)) {
		if err := model.ValidateTaskName(alias); err != nil {
			return fmt.Errorf("invalid compose alias %q: %w", alias, err)
		}
		newTasks, newNotify, warnings, err := expandComposeAlias(alias, blocks[alias], dirs.dir(alias), existingNames)
		if err != nil {
			return fmt.Errorf("compose.%s: %w", alias, err)
		}
		for i := range newTasks {
			existingNames[newTasks[i].Name] = struct{}{}
		}
		cfg.Tasks = append(cfg.Tasks, newTasks...)
		notify = append(notify, newNotify...)
		cfg.composeWarnings = append(cfg.composeWarnings, warnings...)
	}

	// Compose blocks expand after toNotifyConfig has already built cfg.Notify,
	// so their per-service `notify` sugar desugars into synthetic routes on
	// the finished config rather than through desugar{Task,Service}Notify.
	return appendComposeNotify(&cfg.Notify, notify)
}

// composeNotifySugar carries one imported service's `notify` selections, keyed
// by the generated task name, from expansion to the notify-route desugaring step.
type composeNotifySugar struct {
	taskName string
	notify   []string
}

// appendComposeNotify turns collected compose per-service notify sugar into
// synthetic routes on an already-built NotifyConfig, then resolves any inline
// "<id>:<override>" tokens the new routes introduced. This mirrors what
// desugarServiceNotify + expandInlineTokens do for [services.*], but runs late
// because compose expansion happens after toNotifyConfig. expandInlineTokens
// is idempotent, so re-running it over the full route set only resolves the
// tokens compose just added.
func appendComposeNotify(out *NotifyConfig, sugar []composeNotifySugar) error {
	if len(sugar) == 0 {
		return nil
	}
	for _, s := range sugar {
		appendNotifyRoute(out, s.taskName, s.notify)
	}
	return expandInlineTokens(out)
}

// composeBlockWire is the TOML-decodable form of the scalar/array keys in a
// [compose.<alias>] table. Sub-tables (per-service overrides) are separated
// before decoding.
type composeBlockWire struct {
	File string `toml:"file,omitempty"`
	// Services filters which compose services are imported. A bare (or "+"-prefixed)
	// name is an allowlist entry ("import only these"); a "-"-prefixed name is a
	// denylist entry ("import everything but these"). The two polarities are
	// mutually exclusive within one block. Empty means "import every service".
	Services    []string `toml:"services,omitempty"`
	Import      string   `toml:"import,omitempty"`
	Group       string   `toml:"group,omitempty"`
	ProjectName string   `toml:"project_name,omitempty"`
	Profiles    []string `toml:"profiles,omitempty"`
	EnvFile     []string `toml:"env_file,omitempty"`
	WorkingDir  string   `toml:"working_dir,omitempty"`
	WithDeps    bool     `toml:"with_deps,omitempty"`
	Pull        string   `toml:"pull,omitempty"`
	NameFormat  string   `toml:"name_format,omitempty"`
}

// composeBlock is the destructured form of one [compose.<alias>] table.
type composeBlock struct {
	composeBlockWire
	Alias string

	// Overrides keyed by compose-service name (post-`services` filtering).
	Overrides map[string]*composeServiceOverrideWire

	// Defaults is the [compose.<alias>.defaults] sub-table applied to every
	// imported service before its per-service override (nil when absent).
	Defaults *composeServiceOverrideWire
}

// composeServiceOverrideWire is the per-service override surface inside a
// [compose.<alias>.<svc>] sub-table. It excludes Run / ComposeFile /
// ComposeService (the execution backend comes from the parent compose block)
// and rejects OnOverlap (a task-only concept, see applyComposeOverride). ManualTrigger is
// accepted: it locks the service against manual stop/restart/start the same
// way it does on [services.*].
type composeServiceOverrideWire struct {
	unitOverrideWire
	serviceSupervisionWire

	// OnOverlap decodes here (rather than being left undecoded) purely so
	// applyComposeOverride can reject it with a pointed message instead of an
	// opaque undecoded-key error: a compose-imported service is always
	// model.KindService, and on_overlap is a task-only concept.
	OnOverlap model.ConcurrencyPolicy `toml:"on_overlap,omitempty"`

	Instances int `toml:"instances,omitempty"`

	// Failures overrides the failure classification for this compose service,
	// same syntax and semantics as [services.*] failures. nil leaves the
	// inherited [defaults] classification in place.
	Failures []string `toml:"failures,omitempty"`
}

func expandComposeAlias(alias string, raw map[string]any, baseDir string, existingNames map[string]struct{}) ([]model.Task, []composeNotifySugar, []string, error) {
	block, err := parseComposeBlock(alias, raw)
	if err != nil {
		return nil, nil, nil, err
	}

	resolvedFile, err := resolveComposeFile(block.File, baseDir)
	if err != nil {
		return nil, nil, nil, err
	}
	block.File = resolvedFile

	if err := resolveComposeBlockPaths(block, baseDir, resolvedFile); err != nil {
		return nil, nil, nil, err
	}

	project, err := composespec.Load(resolvedFile, block.Profiles, block.EnvFile)
	if err != nil {
		return nil, nil, nil, err
	}
	// Unset means the file's own project (COMPOSE_PROJECT_NAME, its top-level
	// `name:`, or its directory), so the imported services join the stack that
	// `docker compose up` creates instead of a second one named after the alias.
	if block.ProjectName == "" {
		block.ProjectName = project.Name
	}

	switch block.Import {
	case composeImportStack:
		tasks, warnings, err := expandComposeStack(block, project, existingNames)
		return tasks, nil, warnings, err
	default:
		tasks, notify, warnings, err := expandComposeServices(block, project, existingNames)
		return tasks, notify, warnings, err
	}
}

// resolveComposeBlockPaths absolutizes the block's working_dir (defaulting to
// the compose file's directory) and env-file paths in place. Both are passed
// to a CLI whose cwd is working_dir, not baseDir, so they must be absolute.
func resolveComposeBlockPaths(block *composeBlock, baseDir, resolvedFile string) error {
	if block.WorkingDir == "" {
		block.WorkingDir = filepath.Dir(resolvedFile)
	} else {
		if !filepath.IsAbs(block.WorkingDir) {
			block.WorkingDir = filepath.Join(baseDir, block.WorkingDir)
		}
		abs, err := filepath.Abs(block.WorkingDir)
		if err != nil {
			return err
		}
		block.WorkingDir = abs
	}

	for i, p := range block.EnvFile {
		if !filepath.IsAbs(p) {
			abs, err := filepath.Abs(filepath.Join(baseDir, p))
			if err != nil {
				return err
			}
			block.EnvFile[i] = abs
		}
	}
	return nil
}

// parseComposeBlock destructures the raw map into scalar fields + per-service
// override sub-tables. Returns clean error messages naming the offending key.
func parseComposeBlock(alias string, raw map[string]any) (*composeBlock, error) {
	scalars := make(map[string]any, len(composeReservedKeys))
	overrides := make(map[string]*composeServiceOverrideWire)
	var defaults *composeServiceOverrideWire

	for key, value := range raw {
		if _, reserved := composeReservedKeys[key]; reserved {
			scalars[key] = value
			continue
		}
		subTable, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("unknown key %q (not a per-service override table; reserved keys: %s)",
				key, strings.Join(slices.Sorted(maps.Keys(composeReservedKeys)), ", "))
		}
		override, err := decodeServiceOverride(key, subTable)
		if err != nil {
			return nil, err
		}
		if key == composeDefaultsKey {
			defaults = override
			continue
		}
		overrides[key] = override
	}

	wire, err := decodeComposeBlockWire(scalars)
	if err != nil {
		return nil, err
	}

	block := &composeBlock{
		composeBlockWire: *wire,
		Alias:            alias,
		Overrides:        overrides,
		Defaults:         defaults,
	}
	applyComposeBlockDefaults(block, alias)
	if err := validateComposeBlock(block); err != nil {
		return nil, err
	}
	return block, nil
}

// applyComposeBlockDefaults fills the unset scalar fields of a parsed block
// with their compose-import defaults (import mode, pull, name_format, and
// group, which defaults off the alias).
func applyComposeBlockDefaults(block *composeBlock, alias string) {
	if block.Import == "" {
		block.Import = composeImportServices
	}
	if block.Pull == "" {
		block.Pull = model.ComposePullMissing
	}
	if block.NameFormat == "" {
		block.NameFormat = "{alias}.{service}"
	}
	if block.Group == "" {
		block.Group = alias
	}
}

// validateComposeBlock rejects out-of-range fields on a defaulted block, and
// enforces the stack-mode restrictions (no overrides, no `services` filtering).
func validateComposeBlock(block *composeBlock) error {
	if !slices.Contains(validComposeImport, block.Import) {
		return fmt.Errorf("invalid import %q: must be one of %s", block.Import, strings.Join(validComposeImport, ", "))
	}
	if !slices.Contains(validComposePull, block.Pull) {
		return fmt.Errorf("invalid pull %q: must be one of %s", block.Pull, strings.Join(namedComposePullValues, ", "))
	}
	if !strings.Contains(block.NameFormat, "{service}") && block.Import == composeImportServices {
		return fmt.Errorf("name_format %q must contain {service}", block.NameFormat)
	}
	if block.Import == composeImportStack {
		if len(block.Overrides) > 0 || block.Defaults != nil {
			return fmt.Errorf("per-service overrides are not allowed in import=\"stack\"")
		}
		if len(block.Services) > 0 {
			return fmt.Errorf("`services` filtering is not allowed in import=\"stack\"")
		}
	}
	return nil
}

func decodeComposeBlockWire(scalars map[string]any) (*composeBlockWire, error) {
	buf, err := toml.Marshal(scalars)
	if err != nil {
		return nil, fmt.Errorf("compose block: %w", err)
	}
	var w composeBlockWire
	dec := toml.NewDecoder(bytes.NewReader(buf))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil {
		return nil, fmt.Errorf("compose block: %w", err)
	}
	return &w, nil
}

// decodeServiceOverride re-marshals the raw sub-table to TOML and decodes it
// into a composeServiceOverrideWire. This buys us full type validation for
// the override without re-implementing every duration/byte-size parser by
// hand. Strict decode catches typos and disallowed keys (run, compose_file)
// with the standard go-toml error shape.
func decodeServiceOverride(svcName string, raw map[string]any) (*composeServiceOverrideWire, error) {
	buf, err := toml.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("service %q override: %w", svcName, err)
	}
	var w composeServiceOverrideWire
	dec := toml.NewDecoder(bytes.NewReader(buf))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil {
		return nil, fmt.Errorf("service %q override: %w", svcName, err)
	}
	return &w, nil
}

func expandComposeServices(block *composeBlock, project *composespec.Project, existingNames map[string]struct{}) ([]model.Task, []composeNotifySugar, []string, error) {
	available := project.ServiceNames()
	availableSet := make(map[string]struct{}, len(available))
	for _, n := range available {
		availableSet[n] = struct{}{}
	}

	imported, err := selectImportedComposeServices(block, available, availableSet)
	if err != nil {
		return nil, nil, nil, err
	}
	importedSet := make(map[string]struct{}, len(imported))
	for _, n := range imported {
		importedSet[n] = struct{}{}
	}

	if err := validateComposeOverridesExist(block.Overrides, importedSet, availableSet); err != nil {
		return nil, nil, nil, err
	}

	tasks := make([]model.Task, 0, len(imported))
	var notify []composeNotifySugar
	var warnings []string
	for _, svcName := range imported {
		svc := project.Service(svcName)
		taskName := applyNameFormat(block.NameFormat, block.Alias, svcName)
		if err := model.ValidateTaskName(taskName); err != nil {
			return nil, nil, nil, fmt.Errorf("name_format %q produced invalid task name %q: %w", block.NameFormat, taskName, err)
		}
		if _, dup := existingNames[taskName]; dup {
			return nil, nil, nil, fmt.Errorf("name %q (from compose service %q) collides with an existing task or service", taskName, svcName)
		}

		task, err := buildComposeServiceTask(block, svc, svcName, taskName)
		if err != nil {
			return nil, nil, nil, err
		}
		tasks = append(tasks, task)
		if s, ok := composeServiceNotify(block.Defaults, taskName); ok {
			notify = append(notify, s)
		}
		if s, ok := composeServiceNotify(block.Overrides[svcName], taskName); ok {
			notify = append(notify, s)
		}
		warnings = append(warnings, composeServiceWarnings(taskName, svc)...)
		existingNames[taskName] = struct{}{}
	}
	return tasks, notify, warnings, nil
}

// composeServiceNotify extracts a service override's `notify` selection into
// notify sugar keyed by the generated task name. Reports ok=false when the
// override is absent or declares no notifiers, so the caller adds no route.
func composeServiceNotify(w *composeServiceOverrideWire, taskName string) (composeNotifySugar, bool) {
	if w == nil || len(w.Notify) == 0 {
		return composeNotifySugar{}, false
	}
	return composeNotifySugar{
		taskName: taskName,
		notify:   w.Notify,
	}, true
}

// selectImportedComposeServices rejects service names colliding with a reserved
// compose-block key, validates the `services` filter names against the
// available services, and returns the post-filter set of services to import.
func selectImportedComposeServices(block *composeBlock, available []string, availableSet map[string]struct{}) ([]string, error) {
	for _, n := range available {
		if _, reserved := composeReservedKeys[n]; reserved {
			return nil, fmt.Errorf("compose service %q collides with a reserved key in [compose.%s]; rename the compose service", n, block.Alias)
		}
	}
	if _, ok := availableSet[composeDefaultsKey]; ok {
		return nil, fmt.Errorf("compose service %q collides with the reserved defaults table in [compose.%s]; rename the compose service", composeDefaultsKey, block.Alias)
	}
	include, exclude, err := parseComposeServices(block.Services)
	if err != nil {
		return nil, err
	}
	if err := validateComposeNameSet(include, availableSet, "services"); err != nil {
		return nil, err
	}
	if err := validateComposeNameSet(exclude, availableSet, "services"); err != nil {
		return nil, err
	}
	return selectComposeServices(available, include, exclude), nil
}

// parseComposeServices splits a [compose.<alias>] `services` list into allowlist
// (bare or "+"-prefixed) and denylist ("-"-prefixed) name sets. The two
// polarities are mutually exclusive: a single block either names the services to
// keep or the services to drop, never both.
func parseComposeServices(services []string) (include, exclude []string, err error) {
	for _, raw := range services {
		name := strings.TrimSpace(raw)
		switch {
		case strings.HasPrefix(name, "-"):
			name = strings.TrimSpace(name[1:])
			if name == "" {
				return nil, nil, fmt.Errorf("services: %q has no service name after \"-\"", raw)
			}
			exclude = append(exclude, name)
		case strings.HasPrefix(name, "+"):
			name = strings.TrimSpace(name[1:])
			if name == "" {
				return nil, nil, fmt.Errorf("services: %q has no service name after \"+\"", raw)
			}
			include = append(include, name)
		case name == "":
			return nil, nil, fmt.Errorf("services: empty entry")
		default:
			include = append(include, name)
		}
	}
	if len(include) > 0 && len(exclude) > 0 {
		return nil, nil, fmt.Errorf("services: cannot mix kept (+) and dropped (-) entries in one block")
	}
	return include, exclude, nil
}

// validateComposeOverridesExist ensures every per-service override targets a
// service that was actually imported, distinguishing "no such service" from
// "filtered out by `services`".
func validateComposeOverridesExist(overrides map[string]*composeServiceOverrideWire, importedSet, availableSet map[string]struct{}) error {
	for name := range overrides {
		if _, ok := importedSet[name]; !ok {
			if _, exists := availableSet[name]; !exists {
				return fmt.Errorf("override for service %q does not exist in compose file", name)
			}
			return fmt.Errorf("override for service %q does not match any imported service (filtered out by `services`)", name)
		}
	}
	return nil
}

func expandComposeStack(block *composeBlock, project *composespec.Project, existingNames map[string]struct{}) ([]model.Task, []string, error) {
	taskName := block.Alias
	if err := model.ValidateTaskName(taskName); err != nil {
		return nil, nil, err
	}
	if _, dup := existingNames[taskName]; dup {
		return nil, nil, fmt.Errorf("name %q (compose stack) collides with an existing task or service", taskName)
	}
	task := model.Task{
		Name:          taskName,
		Kind:          model.KindService,
		Group:         block.Group,
		ManualTrigger: true,
		Autostart:     true,
		Restart:       model.RestartOnFailure,
		Instances:     1,
		ExecutionDef: &model.ComposeExecution{
			File:        block.File,
			ProjectName: block.ProjectName,
			Mode:        model.ComposeModeStack,
			Profiles:    block.Profiles,
			EnvFile:     block.EnvFile,
			WorkingDir:  block.WorkingDir,
			WithDeps:    block.WithDeps,
			Pull:        block.Pull,
		},
		Compose: &model.TaskComposeRef{
			File:        block.File,
			ProjectName: block.ProjectName,
		},
	}

	// Stack mode brings up every service in the project via `docker compose
	// up`, not just the named [compose.<alias>] task, so the advisory checks
	// run against all of them.
	var warnings []string
	for i := range project.Services {
		warnings = append(warnings, composeServiceWarnings(taskName, &project.Services[i])...)
	}
	return []model.Task{task}, warnings, nil
}

// composeServiceWarnings runs the advisory checks that only make sense once a
// compose file has actually been parsed: self-import (a block that would put
// RunWisp's own container under its own supervision) and a bind-mount source
// that doesn't exist from RunWisp's point of view (usually a container-path
// mismatch when RunWisp itself runs in a container — see the compose docs).
// svc is nil-safe so a caller that couldn't resolve the service can still
// call this without a guard.
func composeServiceWarnings(taskName string, svc *composespec.Service) []string {
	if svc == nil {
		return nil
	}
	var warnings []string
	if isRunwispImage(svc.Image) {
		warnings = append(warnings, fmt.Sprintf(
			"compose service %q (task %q) runs the %s image, which is RunWisp itself; "+
				"add \"-%s\" to `services` to exclude it, or it will be put under its own supervision",
			svc.Name, taskName, svc.Image, svc.Name))
	}
	for _, src := range svc.BindSources {
		if _, err := os.Stat(src); errors.Is(err, fs.ErrNotExist) {
			warnings = append(warnings, fmt.Sprintf(
				"compose service %q (task %q) bind-mounts %q, which doesn't exist from RunWisp's point of view; "+
					"Docker will create an empty directory there instead of your data. If RunWisp runs in a container, "+
					"mount the compose project's directory at the same absolute path it has on the host",
				svc.Name, taskName, src))
		}
	}
	return warnings
}

// isRunwispImage reports whether image is RunWisp's own published image
// (any registry, any tag or digest) — the repository path's last two
// segments are "runwisp/runwisp". A heuristic on the image reference, not a
// guarantee: a private mirror published under a different repository name
// won't match, and that's fine for an advisory warning.
func isRunwispImage(image string) bool {
	ref, _, _ := strings.Cut(image, "@") // strip a @sha256:... digest
	parts := strings.Split(ref, "/")
	if len(parts) < 2 {
		return false
	}
	last, _, _ := strings.Cut(parts[len(parts)-1], ":") // strip :tag from the final segment only
	return parts[len(parts)-2] == "runwisp" && last == "runwisp"
}

// buildComposeServiceTask applies compose-import defaults and per-service
// overrides to produce a single supervisable service task. Compose-import
// defaults: kind=service, restart=on_failure, instances=1, group=alias,
// graceful_stop=compose stop_grace_period (when set). Precedence, low to high:
// compose-import default → the block's [compose.<alias>.defaults] table →
// the per-service [compose.<alias>.<svc>] override.
func buildComposeServiceTask(block *composeBlock, svc *composespec.Service, svcName, taskName string) (model.Task, error) {
	task := model.Task{
		Name:          taskName,
		Kind:          model.KindService,
		Group:         block.Group,
		ManualTrigger: true,
		Autostart:     true,
		Restart:       model.RestartOnFailure,
		Instances:     1,
	}
	if svc != nil && svc.StopGracePeriod > 0 {
		g := svc.StopGracePeriod
		task.GracefulStop = &g
	}
	if err := applyComposeOverride(&task, block.Defaults, svcName); err != nil {
		return model.Task{}, err
	}
	if err := applyComposeOverride(&task, block.Overrides[svcName], svcName); err != nil {
		return model.Task{}, err
	}
	task.ExecutionDef = &model.ComposeExecution{
		File:         block.File,
		ProjectName:  block.ProjectName,
		Service:      svcName,
		Mode:         model.ComposeModeRun,
		Profiles:     block.Profiles,
		EnvFile:      block.EnvFile,
		WorkingDir:   block.WorkingDir,
		WithDeps:     block.WithDeps,
		Pull:         block.Pull,
		ServicePorts: true,
	}
	task.Compose = &model.TaskComposeRef{
		File:        block.File,
		Service:     svcName,
		ProjectName: block.ProjectName,
	}
	return task, nil
}

// applyComposeOverride merges a per-service override into the task in place.
// Empty/zero override fields leave the compose-import default intact.
func applyComposeOverride(task *model.Task, w *composeServiceOverrideWire, svcName string) error {
	if w == nil {
		return nil
	}
	if w.OnOverlap != "" {
		return fmt.Errorf("service %q override sets on_overlap; on_overlap is only valid on [tasks.*] — a service never runs a second overlapping instance, instances controls parallelism", svcName)
	}
	applyComposeOverrideSupervision(task, w)
	applyComposeOverrideEnv(task, w)
	return applyComposeOverrideParsed(task, w, svcName)
}

// applyComposeOverrideSupervision copies the override's identity and
// supervision-policy fields (group, description, restart, instances, retries,
// priority, autostart, log-on-full, keep_runs, keep_skips) onto the task, leaving unset
// values at their compose-import default.
func applyComposeOverrideSupervision(task *model.Task, w *composeServiceOverrideWire) {
	if w.Group != "" {
		task.Group = w.Group
	}
	if w.Description != "" {
		task.Description = w.Description
	}
	if w.Restart != "" {
		task.Restart = w.Restart
	}
	if w.Instances > 0 {
		task.Instances = w.Instances
	}
	if w.StopSignal != "" {
		task.StopSignal = w.StopSignal
	}
	if w.RestartAttempts != nil {
		task.RestartAttempts = w.RestartAttempts
	}
	if w.Priority != 0 {
		task.Priority = w.Priority
	}
	if w.Autostart != nil {
		task.Autostart = *w.Autostart
	}
	if w.ManualTrigger != nil {
		task.ManualTrigger = *w.ManualTrigger
	}
	if w.LogOnFull != "" {
		task.LogOnFull = w.LogOnFull
	}
	if w.RestartBackoff != "" {
		task.RestartBackoff = w.RestartBackoff
	}
	if w.KeepRuns != nil {
		task.KeepRuns = w.KeepRuns
	}
	if w.KeepSkips != nil {
		task.KeepSkips = w.KeepSkips
	}
}

// applyComposeOverrideEnv copies the override's env / secrets fields onto the
// task, leaving unset values at their compose-import default. The `notify`
// list is handled separately (see composeNotifySugar): like [services.*] it
// desugars into synthetic notify routes keyed by the generated task name.
func applyComposeOverrideEnv(task *model.Task, w *composeServiceOverrideWire) {
	if len(w.Env) > 0 {
		task.Env = w.Env
	}
	if w.EnvFile != "" {
		task.EnvFile = w.EnvFile
	}
	if len(w.Secrets) > 0 {
		task.Secrets = w.Secrets
	}
	if w.SecretsFile != "" {
		task.SecretsFile = w.SecretsFile
	}
}

// applyComposeOverrideParsed parses the override's duration / byte-size string
// fields with the same parsers as the regular service path (so error messages
// match) and writes them onto the task. Empty strings are left untouched.
func applyComposeOverrideParsed(task *model.Task, w *composeServiceOverrideWire, svcName string) error {
	if err := parseOverrideDurationPtr(w.Timeout, svcName, "timeout", &task.Timeout); err != nil {
		return err
	}
	if err := parseOverrideDurationPtr(w.GracefulStop, svcName, "graceful_stop", &task.GracefulStop); err != nil {
		return err
	}
	if err := parseOverrideDurationPtr(w.RestartDelay, svcName, "restart_delay", &task.RestartDelay); err != nil {
		return err
	}
	if err := parseOverrideDurationPtr(w.HealthyAfter, svcName, "healthy_after", &task.HealthyAfter); err != nil {
		return err
	}
	if w.KeepFor != "" {
		d, err := parseKeepFor(w.KeepFor)
		if err != nil {
			return fmt.Errorf("service %q override: invalid keep_for: %w", svcName, err)
		}
		task.KeepFor = d
	}
	if w.LogMaxSize != "" {
		n, err := parseLogMaxSize(w.LogMaxSize)
		if err != nil {
			return fmt.Errorf("service %q override: invalid log_max_size: %w", svcName, err)
		}
		task.LogMaxSize = n
	}
	if w.Failures != nil {
		spec, err := model.ParseFailures(w.Failures)
		if err != nil {
			return fmt.Errorf("service %q override: invalid failures: %w", svcName, err)
		}
		task.FailureSpec = spec
	}
	return nil
}

// parseOverrideDurationPtr parses one duration-valued override field for a
// pointer-typed task field (Timeout, RestartDelay, HealthyAfter), leaving dst
// untouched when raw is empty. An explicit "0s" override is preserved literally
// rather than colliding with the "not overridden" zero value — a fresh pointer
// is written on any non-empty raw, including one that parses to zero. field
// names the key in the error so the message matches the regular service path.
func parseOverrideDurationPtr(raw, svcName, field string, dst **time.Duration) error {
	if raw == "" {
		return nil
	}
	d, err := parseDuration(raw)
	if err != nil {
		return fmt.Errorf("service %q override: invalid %s: %w", svcName, field, err)
	}
	*dst = &d
	return nil
}

func applyNameFormat(format, alias, service string) string {
	out := strings.ReplaceAll(format, "{alias}", alias)
	out = strings.ReplaceAll(out, "{service}", service)
	return out
}

func selectComposeServices(available, include, exclude []string) []string {
	if len(include) > 0 {
		out := make([]string, 0, len(include))
		for _, n := range available {
			if slices.Contains(include, n) {
				out = append(out, n)
			}
		}
		return out
	}
	if len(exclude) == 0 {
		return available
	}
	skip := make(map[string]struct{}, len(exclude))
	for _, n := range exclude {
		skip[n] = struct{}{}
	}
	out := make([]string, 0, len(available))
	for _, n := range available {
		if _, drop := skip[n]; drop {
			continue
		}
		out = append(out, n)
	}
	return out
}

func validateComposeNameSet(names []string, available map[string]struct{}, scope string) error {
	for _, n := range names {
		if _, ok := available[n]; !ok {
			return fmt.Errorf("%s names service %q which is not in the compose file", scope, n)
		}
	}
	return nil
}

// resolveComposeFile turns a declared (or auto-discovered) compose path into an
// absolute path. Absolute is essential: the file path becomes `docker compose
// -f <file>` while the invocation cwd is set to working_dir, so a relative path
// would be resolved twice (once against baseDir at load, again against
// working_dir at exec) and miss the file.
func resolveComposeFile(declared, baseDir string) (string, error) {
	if declared != "" {
		path, err := resolvePath(baseDir, declared)
		if err != nil {
			return "", err
		}
		if _, err := os.Stat(path); err != nil {
			return "", fmt.Errorf("compose file %s: %w", path, err)
		}
		return filepath.Abs(path)
	}
	for _, name := range ComposeAutoDiscoveryFilenames {
		candidate := filepath.Join(baseDir, name)
		if _, err := os.Stat(candidate); err == nil {
			return filepath.Abs(candidate)
		}
	}
	return "", fmt.Errorf("no compose file found in %s (searched: %s)",
		baseDir, strings.Join(ComposeAutoDiscoveryFilenames, ", "))
}

// checkComposeServicesExist rejects a [tasks.*] / [services.*] unit whose
// compose_service is not in its compose file, so a typo fails `runwisp validate`
// instead of the first run. Every profile counts as active: `docker compose run`
// and `exec` enable the profile of the service they target, so a job parked
// behind `profiles: [jobs]` is still runnable.
//
// A file that can't be parsed here is skipped, not rejected: it may need
// variables only the daemon's environment has, and docker reports the real
// error at run time. Units a [compose.*] block imported were already checked
// against their file, so they are skipped (ServicePorts marks them).
func checkComposeServicesExist(cfg *Config) error {
	services := map[string][]string{}
	for _, unit := range cfg.units() {
		ce, ok := unit.ExecutionDef.(*model.ComposeExecution)
		if !ok || ce.Service == "" || ce.ServicePorts || !filepath.IsAbs(ce.File) {
			continue
		}
		names, seen := services[ce.File]
		if !seen {
			if project, err := composespec.Load(ce.File, []string{"*"}, ce.EnvFile); err == nil {
				names = project.ServiceNames()
			}
			services[ce.File] = names
		}
		if len(names) > 0 && !slices.Contains(names, ce.Service) {
			return fmt.Errorf("%q: compose_service %q is not a service in %s (it has: %s)",
				unit.Name, ce.Service, ce.File, strings.Join(names, ", "))
		}
	}
	return nil
}
