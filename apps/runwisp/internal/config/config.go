// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package config reads runwisp.toml, its includes and the crontabs it points at,
// applies defaults and validates the result. It never writes config files; see
// internal/configedit.
package config

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/importer"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// Load reads, defaults and validates a runwisp.toml and its includes.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}
	return loadBytes(path, data)
}

// LoadMissing is the config of a daemon that may run without a file at path: the
// same as an empty file there, env overrides included.
func LoadMissing(path string) (*Config, error) {
	cfg, err := loadBytes(path, nil)
	if err != nil {
		return nil, err
	}
	return cfg, ApplyDaemonEnv(cfg)
}

func loadBytes(path string, data []byte) (*Config, error) {
	root, err := parseWire(data, filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	return load(path, root)
}

// load is shared by Load and LoadDocument, so a config behaves the same
// whichever way it arrived. Relative paths resolve against path's directory.
func load(path string, root *tomlConfig) (*Config, error) {
	cfg, dirs, err := loadWithIncludes(path, root)
	if err != nil {
		return nil, err
	}
	if err := expandComposeBlocks(cfg, dirs); err != nil {
		return nil, err
	}
	if err := resolveComposePaths(cfg, dirs); err != nil {
		return nil, err
	}
	if err := checkComposeServicesExist(cfg); err != nil {
		return nil, err
	}
	if err := resolveEnvLayers(cfg, dirs); err != nil {
		return nil, err
	}
	if err := resolveWorkingDirs(cfg, dirs); err != nil {
		return nil, err
	}
	ApplyDefaults(cfg)
	if err := applyTLSEnvOverride(cfg); err != nil {
		return nil, err
	}
	if err := applyLogOutputEnvOverride(cfg); err != nil {
		return nil, err
	}
	if err := Validate(cfg); err != nil {
		return nil, err
	}
	for i := range cfg.Tasks {
		cfg.Tasks[i].OutputRedirect = importer.OutputRedirect(cfg.Tasks[i].Run)
	}
	// After ApplyDefaults, so a jitter inherited from [defaults] counts.
	cfg.refreshScheduleWarnings(time.Now())
	cfg.routeWarnings = staleRouteWarnings(cfg)
	cfg.watchFiles = collectWatchFiles(cfg, dirs)
	return cfg, nil
}

// applyLogOutputEnvOverride lets RUNWISP_LOG_OUTPUT override [daemon]
// log_output; the Docker image sets it. Like the TLS override it runs on every
// Load, so a reload sees it too.
func applyLogOutputEnvOverride(cfg *Config) error {
	raw := strings.TrimSpace(os.Getenv("RUNWISP_LOG_OUTPUT"))
	if raw == "" {
		return nil
	}
	on, err := strconv.ParseBool(raw)
	if err != nil {
		return fmt.Errorf("invalid RUNWISP_LOG_OUTPUT %q: must be true or false", raw)
	}
	cfg.Daemon.LogOutput = on
	return nil
}

// applyTLSEnvOverride lets a non-empty RUNWISP_TLS override [daemon] tls. It
// must run on every Load, reloads included: otherwise runtime.CheckNonReloadable would
// see a changed [daemon] section and reject every reload.
func applyTLSEnvOverride(cfg *Config) error {
	raw := strings.TrimSpace(os.Getenv("RUNWISP_TLS"))
	if raw == "" {
		return nil
	}
	mode, err := parseTLSMode(raw)
	if err != nil {
		return fmt.Errorf("RUNWISP_TLS: %w", err)
	}
	if mode == "" {
		mode = TLSModeAuto
	}
	cfg.Daemon.TLS = mode
	return nil
}

// ApplyDaemonEnv applies RUNWISP_ALLOW and RUNWISP_TRUSTED_PROXIES, which only
// the daemon reads. It runs at boot and on every reload, so a reload sees no
// change. It is not part of Load so a stray value in the operator's shell can't
// fail `validate`, `list` or `import`.
func ApplyDaemonEnv(cfg *Config) error {
	if err := applyAllow(cfg); err != nil {
		return err
	}
	raw := strings.TrimSpace(os.Getenv("RUNWISP_TRUSTED_PROXIES"))
	if raw == "" {
		return nil
	}
	proxies, err := parseTrustedProxies(strings.Split(raw, ","))
	if err != nil {
		return fmt.Errorf("RUNWISP_TRUSTED_PROXIES: %w", err)
	}
	cfg.Daemon.TrustedProxies = proxies
	return nil
}

// stationDefaults is what RUNWISP_ALLOW=station-defaults grants. It grows as
// the station gets new powers; listing the grants pins them instead.
var stationDefaults = []string{"station-dispatch", "station-upgrade"}

// applyAllow sets the grants from RUNWISP_ALLOW. They are env only because the
// station's connect command sets its own, with no runwisp.toml to edit. Unset
// grants nothing.
func applyAllow(cfg *Config) error {
	if os.Getenv("RUNWISP_ALLOW_STATION_DISPATCH") != "" {
		return fmt.Errorf("RUNWISP_ALLOW_STATION_DISPATCH was replaced by RUNWISP_ALLOW=station-dispatch")
	}
	cfg.Daemon.AllowStationDispatch, cfg.Daemon.AllowStationUpgrade, cfg.Daemon.AllowAgentReplies = false, false, false
	var grants []string
	for item := range strings.SplitSeq(os.Getenv("RUNWISP_ALLOW"), ",") {
		switch item = strings.TrimSpace(item); item {
		case "":
		case "station-defaults":
			grants = append(grants, stationDefaults...)
		default:
			grants = append(grants, item)
		}
	}
	for _, g := range grants {
		switch g {
		case "station-dispatch":
			cfg.Daemon.AllowStationDispatch = true
		case "station-upgrade":
			cfg.Daemon.AllowStationUpgrade = true
		case "agent-replies":
			cfg.Daemon.AllowAgentReplies = true
		default:
			return fmt.Errorf("invalid RUNWISP_ALLOW item %q: use station-defaults, station-dispatch, station-upgrade or agent-replies", g)
		}
	}
	return nil
}

// collectWatchFiles resolves every file Snapshot watches besides the root
// config: included TOML, env_files and the crontabs from include_cron.
// secrets_file is intentionally excluded.
func collectWatchFiles(cfg *Config, dirs entrySources) []string {
	files := append([]string(nil), cfg.includeFiles...)
	files = append(files, cfg.cronFiles...)
	addEnvFile := func(baseDir, path string) {
		// An unresolvable path already failed the load in loadEnvFile.
		if resolved, err := resolvePath(baseDir, path); path != "" && err == nil {
			files = append(files, resolved)
		}
	}
	addEnvFile(dirs.root, cfg.Defaults.EnvFile)
	for owner, unit := range cfg.units() {
		addEnvFile(dirs.dir(owner), unit.EnvFile)
	}
	return files
}

// entrySources maps each task/service/compose-alias name to the config file
// that defined it. That file's directory anchors the entry's relative paths.
// Names with no recorded origin (compose-generated tasks) use the root dir.
type entrySources struct {
	root   string
	byName map[string]string
}

func (s entrySources) dir(name string) string {
	if f, ok := s.byName[name]; ok {
		return filepath.Dir(f)
	}
	return s.root
}

// resolveEnvLayers merges each env_file / secrets_file beneath its inline map,
// so inline entries win. File contents are literal; ${...} substitution applies
// only to TOML.
func resolveEnvLayers(cfg *Config, dirs entrySources) error {
	var err error
	// [defaults] is root-only, so its files resolve against the root dir.
	if cfg.Defaults.Env, err = mergeEnvFileLayer(dirs.root, cfg.Defaults.EnvFile, cfg.Defaults.Env, "defaults"); err != nil {
		return err
	}
	if cfg.Defaults.Secrets, err = mergeEnvFileLayer(dirs.root, cfg.Defaults.SecretsFile, cfg.Defaults.Secrets, "defaults"); err != nil {
		return err
	}
	for owner, unit := range cfg.units() {
		baseDir := dirs.dir(owner)
		scope := fmt.Sprintf("task %q", unit.Name)
		if unit.Env, err = mergeEnvFileLayer(baseDir, unit.EnvFile, unit.Env, scope); err != nil {
			return err
		}
		if unit.Secrets, err = mergeEnvFileLayer(baseDir, unit.SecretsFile, unit.Secrets, scope); err != nil {
			return err
		}
	}
	return nil
}

func mergeEnvFileLayer(baseDir, file string, inline map[string]string, scope string) (map[string]string, error) {
	if file == "" {
		return inline, nil
	}
	values, err := loadEnvFile(baseDir, file)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", scope, err)
	}
	return mergeEnv(values, inline), nil
}

// resolveComposePaths makes compose_file absolute on [services.*] / [tasks.*].
// Paths from [compose.*] blocks are absolute already. WorkingDir defaults to
// the file's directory, as docker compose does.
func resolveComposePaths(cfg *Config, dirs entrySources) error {
	for owner, unit := range cfg.units() {
		ce, ok := unit.ExecutionDef.(*model.ComposeExecution)
		if !ok || ce.File == "" || filepath.IsAbs(ce.File) {
			continue
		}
		resolved, err := resolveComposeFile(ce.File, dirs.dir(owner))
		if err != nil {
			return fmt.Errorf("task %q: %w", unit.Name, err)
		}
		ce.File = resolved
		if ce.WorkingDir == "" {
			ce.WorkingDir = filepath.Dir(resolved)
		}
	}
	return nil
}

// resolveWorkingDirs makes working_dir absolute. Runs after
// resolveComposePaths, so an explicit working_dir overrides that default.
// Existence is checked at run time: `runwisp validate` may see another
// filesystem than the daemon.
func resolveWorkingDirs(cfg *Config, dirs entrySources) error {
	for owner, task := range cfg.units() {
		if task.WorkingDir == "" || homeIsTheRunUsers(task) {
			continue
		}
		resolved, err := resolvePath(dirs.dir(owner), task.WorkingDir)
		if err != nil {
			return fmt.Errorf("working_dir for %s %q: %w", unitKind(task), task.Name, err)
		}
		task.WorkingDir = resolved
		if ce, ok := task.ExecutionDef.(*model.ComposeExecution); ok {
			ce.WorkingDir = resolved
		}
	}
	return nil
}

// homeIsTheRunUsers reports whether working_dir is a `~` that must stay literal
// until the run. With `user` set it means that user's home, as in cron, and the
// account may not exist on the machine running `runwisp validate`. The executor
// resolves it.
func homeIsTheRunUsers(task *model.Task) bool {
	if task.RunUser == "" {
		return false
	}
	return task.WorkingDir == "~" || strings.HasPrefix(task.WorkingDir, "~/")
}

// Warnings returns the non-fatal findings that daemon boot and `runwisp
// validate` both print.
func Warnings(cfg *Config) []string {
	w := append(gracefulStopWarnings(cfg), nonPosixShellWarnings(cfg)...)
	w = append(w, paramTargetWarnings(cfg)...)
	w = append(w, composeOwnProjectWarnings(cfg)...)
	w = append(w, agentBypassRootWarnings(cfg, os.Geteuid())...)
	w = append(w, agentAskWarnings(cfg)...)
	w = append(w, cfg.composeWarnings...)
	w = append(w, cfg.scheduleWarnings...)
	w = append(w, cfg.routeWarnings...)
	return append(w, cronSourceWarnings(cfg)...)
}

// refreshScheduleWarnings must be called after anything that changes which
// tasks fire.
func (c *Config) refreshScheduleWarnings(now time.Time) {
	c.scheduleWarnings = scheduleCollisionWarnings(c.Tasks, c.SchedulerLocation(), now)
}

// SchedulerLocation is the zone for cron expressions without their own: the
// resolved [daemon] timezone, or UTC if unset, as the scheduler does.
func (c *Config) SchedulerLocation() *time.Location {
	if loc, err := time.LoadLocation(c.Scheduler.Timezone); err == nil {
		return loc
	}
	return time.UTC
}

// composeOwnProjectWarnings reports units with compose_service but no
// compose_file outside a container: they exec into the project RunWisp's own
// container belongs to, so on a host every run fails. Only a warning, because
// `runwisp validate` may run elsewhere than the daemon.
func composeOwnProjectWarnings(cfg *Config) []string {
	if RunningInContainer() {
		return nil
	}
	var warnings []string
	for name, unit := range cfg.units() {
		if ce, ok := unit.ExecutionDef.(*model.ComposeExecution); ok && ce.File == "" && ce.Service != "" {
			warnings = append(warnings, fmt.Sprintf(
				"%q sets compose_service without compose_file, which targets the compose project RunWisp's own container belongs to, and RunWisp does not seem to run in a container here; set compose_file to target a stack from the host",
				name))
		}
	}
	return warnings
}

// nonPosixShellWarnings reports units whose `shell` can't get `-e`: the
// executor passes it only to POSIX shells it knows, since another interpreter
// could turn a loud failure into a silent success.
func nonPosixShellWarnings(cfg *Config) []string {
	var warnings []string
	for _, task := range cfg.units() {
		if task.Shell == "" || model.ShellSupportsErrexit(task.Shell) {
			continue
		}
		kind := task.Kind
		if kind == "" {
			kind = model.KindTask
		}
		warnings = append(warnings, fmt.Sprintf(
			"%s %q uses shell %q, which RunWisp does not recognise as a POSIX shell; fail-fast (-e) is not armed for it, so a command failing partway through `run` will not fail the run",
			kind, task.Name, task.Shell,
		))
	}
	return warnings
}

// gracefulStopWarnings reports tasks whose graceful_stop exceeds the daemon's
// shutdown_timeout: a daemon shutdown SIGKILLs them before their grace ends.
func gracefulStopWarnings(cfg *Config) []string {
	limit := cfg.Daemon.ShutdownTimeout
	if limit <= 0 {
		return nil
	}
	var warnings []string
	for i := range cfg.Tasks {
		task := &cfg.Tasks[i]
		if task.GracefulStopValue() > limit {
			warnings = append(warnings, fmt.Sprintf(
				"task %q has graceful_stop=%s but [daemon] shutdown_timeout=%s; the daemon will SIGKILL this task before its grace window completes during shutdown",
				task.Name, task.GracefulStopValue(), limit,
			))
		}
	}
	return warnings
}

// parseWire decodes one file and substitutes ${...} against that file's own
// directory. It stops short of building the model, so loadWithIncludes can
// merge the files first.
func parseWire(data []byte, baseDir string) (*tomlConfig, error) {
	return decodeWire(data, baseDir, true)
}

// decodeWire is parseWire for any TOML text. located is false for TOML
// generated from a JSON document, whose line numbers mean nothing to the
// reader; errors then name the key path.
func decodeWire(data []byte, baseDir string, located bool) (*tomlConfig, error) {
	var raw tomlConfig
	dec := toml.NewDecoder(bytes.NewReader(TrimBOM(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return nil, formatDecodeError(err, located)
	}
	if err := expandConfig(&raw, baseDir, withHostname(os.LookupEnv, os.Hostname)); err != nil {
		return nil, err
	}
	return &raw, nil
}

// TrimBOM drops the UTF-8 byte order mark some Windows editors write, which TOML
// doesn't allow.
func TrimBOM(data []byte) []byte {
	return bytes.TrimPrefix(data, []byte("\ufeff"))
}

// buildConfig turns the merged wire config into a Config. It runs once over all
// files, so a route or task can name something from another file.
func buildConfig(raw *tomlConfig) (*Config, error) {
	taskNames, err := collectTaskNames(raw)
	if err != nil {
		return nil, err
	}
	serviceNames, err := collectServiceNames(raw)
	if err != nil {
		return nil, err
	}
	tasks, err := buildTaskSlice(raw, taskNames, serviceNames)
	if err != nil {
		return nil, err
	}

	defaults, err := raw.Defaults.toDefaults()
	if err != nil {
		return nil, err
	}
	storage, err := raw.Storage.toStorage()
	if err != nil {
		return nil, err
	}
	daemon, err := raw.Daemon.toDaemon()
	if err != nil {
		return nil, err
	}

	notifyCfg, err := raw.toNotifyConfig(taskNames, serviceNames)
	if err != nil {
		return nil, err
	}

	return &Config{
		Tasks:                tasks,
		Defaults:             defaults,
		Storage:              storage,
		Daemon:               daemon,
		Notify:               notifyCfg,
		Scheduler:            Scheduler{Timezone: raw.Daemon.Timezone},
		pendingComposeBlocks: raw.Compose,
	}, nil
}

func collectTaskNames(raw *tomlConfig) ([]string, error) {
	names := slices.Sorted(maps.Keys(raw.Tasks))
	for _, name := range names {
		if err := model.ValidateTaskName(name); err != nil {
			return nil, err
		}
	}
	return names, nil
}

func collectServiceNames(raw *tomlConfig) ([]string, error) {
	names := slices.Sorted(maps.Keys(raw.Services))
	for _, name := range names {
		if err := model.ValidateTaskName(name); err != nil {
			return nil, err
		}
		if _, dup := raw.Tasks[name]; dup {
			return nil, fmt.Errorf("name %q used by both [tasks.*] and [services.*]", name)
		}
	}
	return names, nil
}

func buildTaskSlice(raw *tomlConfig, taskNames, serviceNames []string) ([]model.Task, error) {
	tasks := make([]model.Task, 0, len(taskNames)+len(serviceNames))
	for _, name := range taskNames {
		t, err := raw.Tasks[name].toTask(name)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	for _, name := range serviceNames {
		t, err := raw.Services[name].toTask(name)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	return tasks, nil
}
