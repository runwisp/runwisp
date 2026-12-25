// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"bytes"
	"cmp"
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

// ComposeAutoDiscoveryFilenames is `docker compose`'s own fallback order.
var ComposeAutoDiscoveryFilenames = []string{
	"compose.yaml",
	"compose.yml",
	"docker-compose.yaml",
	"docker-compose.yml",
}

// composeReservedKeys are the [compose.<alias>] keys that are not per-service
// sub-tables. A compose service with one of these names is rejected.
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

// composeDefaultsKey names the [compose.<alias>.defaults] sub-table, which
// applies to every imported service. Per-service tables win.
const composeDefaultsKey = "defaults"

// The [compose.*] `import` key: "services" emits one RunWisp service per compose
// service, "stack" one task for the whole project. Not the same axis as a
// task's execution ComposeMode.
const (
	composeImportServices = "services"
	composeImportStack    = "stack"
)

var validComposeImport = []string{composeImportServices, composeImportStack}
var validComposePull = []string{model.ComposePullMissing, model.ComposePullAlways, model.ComposePullNever}

// expandComposeBlocks appends a model.Task per imported service, or per project
// in stack mode. They then go through the same env, defaults and validation
// steps as hand-written entries.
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

	routes := len(cfg.Notify.Routes)
	for _, alias := range slices.Sorted(maps.Keys(blocks)) {
		if err := model.ValidateTaskName(alias); err != nil {
			return fmt.Errorf("invalid compose alias %q: %w", alias, err)
		}
		newTasks, warnings, err := expandComposeAlias(alias, blocks[alias], dirs.dir(alias), existingNames, &cfg.Notify)
		if err != nil {
			return fmt.Errorf("compose.%s: %w", alias, err)
		}
		for i := range newTasks {
			existingNames[newTasks[i].Name] = struct{}{}
		}
		cfg.Tasks = append(cfg.Tasks, newTasks...)
		cfg.composeWarnings = append(cfg.composeWarnings, warnings...)
	}

	if len(cfg.Notify.Routes) == routes {
		return nil
	}
	// cfg.Notify was built before these blocks expanded, so inline
	// "<id>:<override>" tokens in their `notify` lists still need resolving.
	return expandInlineTokens(&cfg.Notify)
}

// composeBlockWire is the scalar/array keys of a [compose.<alias>] table.
// Sub-tables are separated before decoding.
type composeBlockWire struct {
	File string `toml:"file,omitempty"`
	// Services filters the import: bare or "+" names are the only ones
	// imported, "-" names are left out. The two can't be mixed. Empty imports
	// everything.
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

type composeBlock struct {
	composeBlockWire
	Alias string

	// Overrides is keyed by compose service name.
	Overrides map[string]*composeServiceOverrideWire

	Defaults *composeServiceOverrideWire
}

// composeServiceOverrideWire is the per-service override surface. It has no
// run/compose_file/compose_service: the execution comes from the parent block.
type composeServiceOverrideWire struct {
	unitOverrideWire
	limitsWire
	serviceSupervisionWire

	// OnOverlap decodes only so applyComposeOverride can reject it with a
	// pointed message instead of an unknown-key error.
	OnOverlap model.ConcurrencyPolicy `toml:"on_overlap,omitempty"`

	Instances int `toml:"instances,omitempty"`

	// Failures is nil when the inherited classification stays in place.
	Failures []string `toml:"failures,omitempty"`
}

func expandComposeAlias(alias string, raw map[string]any, baseDir string, existingNames map[string]struct{}, notify *NotifyConfig) ([]model.Task, []string, error) {
	block, err := parseComposeBlock(alias, raw)
	if err != nil {
		return nil, nil, err
	}

	resolvedFile, err := resolveComposeFile(block.File, baseDir)
	if err != nil {
		return nil, nil, err
	}
	block.File = resolvedFile

	if err := resolveComposeBlockPaths(block, baseDir, resolvedFile); err != nil {
		return nil, nil, err
	}

	project, err := composespec.Load(resolvedFile, block.Profiles, block.EnvFile)
	if err != nil {
		return nil, nil, err
	}
	// Unset means the file's own project, so the imported services join the
	// stack `docker compose up` creates instead of a second one.
	if block.ProjectName == "" {
		block.ProjectName = project.Name
	}

	if block.Import == composeImportStack {
		return expandComposeStack(block, project, existingNames)
	}
	return expandComposeServices(block, project, existingNames, notify)
}

// resolveComposeBlockPaths makes working_dir (default: the compose file's
// directory) and env-file paths absolute, because the CLI that gets them runs
// in working_dir, not baseDir.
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

// parseComposeBlock splits the raw map into scalar fields and per-service
// override sub-tables.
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
		override, err := strictRedecode[composeServiceOverrideWire](subTable)
		if err != nil {
			return nil, fmt.Errorf("service %q override: %w", key, err)
		}
		if key == composeDefaultsKey {
			defaults = override
			continue
		}
		overrides[key] = override
	}

	wire, err := strictRedecode[composeBlockWire](scalars)
	if err != nil {
		return nil, fmt.Errorf("compose block: %w", err)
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

// validateComposeBlock runs on a defaulted block. Stack mode allows no
// overrides and no `services` filter.
func validateComposeBlock(block *composeBlock) error {
	if !slices.Contains(validComposeImport, block.Import) {
		return fmt.Errorf("invalid import %q: must be one of %s", block.Import, strings.Join(validComposeImport, ", "))
	}
	if block.Pull != "" && !slices.Contains(validComposePull, block.Pull) {
		return fmt.Errorf("invalid pull %q: must be one of %s", block.Pull, strings.Join(validComposePull, ", "))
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

// strictRedecode re-marshals a raw sub-table to TOML and strictly decodes it
// into T, so it gets the same type checks and unknown-key errors as the file.
func strictRedecode[T any](raw map[string]any) (*T, error) {
	buf, err := toml.Marshal(raw)
	if err != nil {
		return nil, err
	}
	w := new(T)
	dec := toml.NewDecoder(bytes.NewReader(buf))
	dec.DisallowUnknownFields()
	if err := dec.Decode(w); err != nil {
		return nil, err
	}
	return w, nil
}

func expandComposeServices(block *composeBlock, project *composespec.Project, existingNames map[string]struct{}, notify *NotifyConfig) ([]model.Task, []string, error) {
	available := project.ServiceNames()
	imported, err := selectImportedComposeServices(block, available)
	if err != nil {
		return nil, nil, err
	}
	if err := validateComposeOverridesExist(block.Overrides, imported, available); err != nil {
		return nil, nil, err
	}

	tasks := make([]model.Task, 0, len(imported))
	var warnings []string
	for _, svcName := range imported {
		svc := project.Service(svcName)
		taskName := applyNameFormat(block.NameFormat, block.Alias, svcName)
		if err := model.ValidateTaskName(taskName); err != nil {
			return nil, nil, fmt.Errorf("name_format %q produced invalid task name %q: %w", block.NameFormat, taskName, err)
		}
		if _, dup := existingNames[taskName]; dup {
			return nil, nil, fmt.Errorf("name %q (from compose service %q) collides with an existing task or service", taskName, svcName)
		}

		task, err := buildComposeServiceTask(block, svc, svcName, taskName)
		if err != nil {
			return nil, nil, err
		}
		tasks = append(tasks, task)
		for _, w := range []*composeServiceOverrideWire{block.Defaults, block.Overrides[svcName]} {
			if w != nil {
				appendNotifyRoute(notify, taskName, w.Notify)
			}
		}
		warnings = append(warnings, composeServiceWarnings(taskName, svc)...)
		existingNames[taskName] = struct{}{}
	}
	return tasks, warnings, nil
}

// selectImportedComposeServices rejects names that collide with a reserved
// block key or don't exist, and returns the services to import.
func selectImportedComposeServices(block *composeBlock, available []string) ([]string, error) {
	for _, n := range available {
		if _, reserved := composeReservedKeys[n]; reserved {
			return nil, fmt.Errorf("compose service %q collides with a reserved key in [compose.%s]; rename the compose service", n, block.Alias)
		}
	}
	if slices.Contains(available, composeDefaultsKey) {
		return nil, fmt.Errorf("compose service %q collides with the reserved defaults table in [compose.%s]; rename the compose service", composeDefaultsKey, block.Alias)
	}
	include, exclude, err := parseComposeServices(block.Services)
	if err != nil {
		return nil, err
	}
	for _, n := range slices.Concat(include, exclude) {
		if !slices.Contains(available, n) {
			return nil, fmt.Errorf("services names service %q which is not in the compose file", n)
		}
	}
	return slices.DeleteFunc(slices.Clone(available), func(n string) bool {
		return slices.Contains(exclude, n) || len(include) > 0 && !slices.Contains(include, n)
	}), nil
}

// parseComposeServices splits a `services` list into names to keep (bare or
// "+") and names to drop ("-"). One list can't mix the two.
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

// validateComposeOverridesExist tells "no such service" from "filtered out by
// `services`".
func validateComposeOverridesExist(overrides map[string]*composeServiceOverrideWire, imported, available []string) error {
	for _, name := range slices.Sorted(maps.Keys(overrides)) {
		if !slices.Contains(imported, name) {
			if !slices.Contains(available, name) {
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

	// Stack mode brings up every service in the project, so check them all.
	var warnings []string
	for i := range project.Services {
		warnings = append(warnings, composeServiceWarnings(taskName, &project.Services[i])...)
	}
	return []model.Task{task}, warnings, nil
}

// composeServiceWarnings reports a block that would put RunWisp's own container
// under its own supervision, and bind-mount sources RunWisp can't see (usually
// because RunWisp itself runs in a container). svc may be nil.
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

// isRunwispImage matches "runwisp/runwisp" on any registry, tag or digest. A
// mirror under another name won't match, which is fine for a warning.
func isRunwispImage(image string) bool {
	ref, _, _ := strings.Cut(image, "@") // strip a @sha256:... digest
	parts := strings.Split(ref, "/")
	if len(parts) < 2 {
		return false
	}
	last, _, _ := strings.Cut(parts[len(parts)-1], ":") // strip :tag from the final segment only
	return parts[len(parts)-2] == "runwisp" && last == "runwisp"
}

// buildComposeServiceTask builds one supervised service. Precedence, low to
// high: compose-import default, [compose.<alias>.defaults],
// [compose.<alias>.<svc>].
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

func applyComposeOverride(task *model.Task, w *composeServiceOverrideWire, svcName string) error {
	if w == nil {
		return nil
	}
	if w.OnOverlap != "" {
		return fmt.Errorf("service %q override sets on_overlap; on_overlap is only valid on [tasks.*] — a service never runs a second overlapping instance, instances controls parallelism", svcName)
	}
	task.Group = cmp.Or(w.Group, task.Group)
	task.Description = cmp.Or(w.Description, task.Description)
	task.Restart = cmp.Or(w.Restart, task.Restart)
	if w.Instances > 0 {
		task.Instances = w.Instances
	}
	task.StopSignal = cmp.Or(w.StopSignal, task.StopSignal)
	task.RestartAttempts = cmp.Or(w.RestartAttempts, task.RestartAttempts)
	task.Priority = cmp.Or(w.Priority, task.Priority)
	task.Autostart = model.OrDefault(w.Autostart, task.Autostart)
	task.ManualTrigger = model.OrDefault(w.ManualTrigger, task.ManualTrigger)
	task.LogOnFull = cmp.Or(w.LogOnFull, task.LogOnFull)
	task.RestartBackoff = cmp.Or(w.RestartBackoff, task.RestartBackoff)
	task.KeepRuns = cmp.Or(w.KeepRuns, task.KeepRuns)
	task.KeepSkips = cmp.Or(w.KeepSkips, task.KeepSkips)
	if len(w.Env) > 0 {
		task.Env = w.Env
	}
	task.EnvFile = cmp.Or(w.EnvFile, task.EnvFile)
	if len(w.Secrets) > 0 {
		task.Secrets = w.Secrets
	}
	task.SecretsFile = cmp.Or(w.SecretsFile, task.SecretsFile)

	var err error
	overrideField(&err, "timeout", parseOverrideDuration, w.Timeout, &task.Timeout)
	overrideField(&err, "graceful_stop", parseOverrideDuration, w.GracefulStop, &task.GracefulStop)
	overrideField(&err, "restart_delay", parseOverrideDuration, w.RestartDelay, &task.RestartDelay)
	overrideField(&err, "healthy_after", parseOverrideDuration, w.HealthyAfter, &task.HealthyAfter)
	overrideField(&err, "keep_for", parseKeepFor, w.KeepFor, &task.KeepFor)
	overrideField(&err, "log_max_size", parseLogMaxSize, w.LogMaxSize, &task.LogMaxSize)
	overrideField(&err, "max_memory", parseMaxMemory, w.MaxMemory, &task.MaxMemory)
	task.MaxCPUs = cmp.Or(parseField(&err, "max_cpus", parseMaxCPUs, w.MaxCPUs), task.MaxCPUs)
	if w.Failures != nil {
		task.FailureSpec = parseField(&err, "failures", model.ParseFailures, w.Failures)
	}
	if err != nil {
		return fmt.Errorf("service %q override: %w", svcName, err)
	}
	return nil
}

// overrideField is parseField for an optional key: an empty raw leaves dst
// untouched.
func overrideField[V any](firstErr *error, what string, parse func(string) (V, error), raw string, dst *V) {
	if raw != "" {
		*dst = parseField(firstErr, what, parse, raw)
	}
}

// parseOverrideDuration returns a pointer so an explicit "0s" stays distinct
// from "not overridden".
func parseOverrideDuration(raw string) (*time.Duration, error) {
	d, err := parseDuration(raw)
	return &d, err
}

func applyNameFormat(format, alias, service string) string {
	out := strings.ReplaceAll(format, "{alias}", alias)
	out = strings.ReplaceAll(out, "{service}", service)
	return out
}

// resolveComposeFile returns an absolute path. A relative one would be resolved
// again against working_dir when `docker compose -f` runs there.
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

// checkComposeServicesExist rejects a unit whose compose_service is not in its
// compose file. Every profile counts as active, because `docker compose run`
// and `exec` enable the profile of the service they target.
//
// A file that can't be parsed here is skipped: it may need variables only the
// daemon's environment has. Units a [compose.*] block imported were already
// checked; ServicePorts marks them.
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
