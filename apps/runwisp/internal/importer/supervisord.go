// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package importer

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

type SupervisordOptions struct {
	// Existing are the entries the live config already owns, so re-importing a
	// promoted program skips it. See Owned.
	Existing Owned
}

// ParseSupervisordFiles converts supervisord config files, following [include]
// sections relative to each file's directory.
func ParseSupervisordFiles(paths []string, opts SupervisordOptions) (*Result, error) {
	sd := newSupervisordState(opts)
	for _, p := range paths {
		if err := sd.loadFile(p); err != nil {
			return nil, err
		}
	}
	return sd.finish(), nil
}

// ParseSupervisordReader converts a config read from r. Without a base directory
// an [include] can't be followed, so it becomes a note.
func ParseSupervisordReader(r io.Reader, opts SupervisordOptions) (*Result, error) {
	sections, err := parseINI(r)
	if err != nil {
		return nil, err
	}
	sd := newSupervisordState(opts)
	sd.collect(sections, "")
	return sd.finish(), nil
}

type supervisordState struct {
	res      *Result
	names    *namer
	sections []iniSection
	// byName maps a section's [header] to its index in sections, see addSection.
	byName  map[string]int
	visited map[string]bool
	// env is [supervisord] environment=, which every program gets.
	env map[string]string
}

func newSupervisordState(opts SupervisordOptions) *supervisordState {
	res := &Result{}
	return &supervisordState{
		res:     res,
		names:   newNamer(res, opts.Existing, ""),
		byName:  map[string]int{},
		visited: map[string]bool{},
	}
}

func (sd *supervisordState) loadFile(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	if sd.visited[abs] {
		return nil // include cycle / duplicate
	}
	sd.visited[abs] = true

	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sections, err := parseINI(f)
	if err != nil {
		return err
	}
	sd.collect(sections, filepath.Dir(abs))
	return nil
}

// collect appends sections in reading order, expanding [include] inline as
// supervisord does.
func (sd *supervisordState) collect(sections []iniSection, baseDir string) {
	for i := range sections {
		s := sections[i]
		if baseDir != "" { // each file's own directory, as in supervisord
			for k, v := range s.values {
				s.values[k] = strings.ReplaceAll(v, "%(here)s", baseDir)
			}
		}
		if s.name == "include" {
			sd.expandInclude(&s, baseDir)
			continue
		}
		sd.addSection(s)
	}
}

// addSection merges a section that reappears across included files key by key, the
// later value winning, as Python's ConfigParser does. Otherwise a base config with
// a conf.d override would import one program twice.
func (sd *supervisordState) addSection(s iniSection) {
	if idx, ok := sd.byName[s.name]; ok {
		dst := &sd.sections[idx]
		for _, k := range s.keys {
			v, _ := s.get(k)
			dst.set(k, v)
		}
		return
	}
	sd.byName[s.name] = len(sd.sections)
	sd.sections = append(sd.sections, s)
}

func (sd *supervisordState) expandInclude(s *iniSection, baseDir string) {
	files, ok := s.get("files")
	if !ok {
		return
	}
	if baseDir == "" {
		sd.res.fileNote(NoteIncludeUnresolved,
			"[include] files="+files+" — can't resolve includes when reading from stdin. "+
				"Run `runwisp import supervisord <file>` against the config file instead.")
		return
	}
	for _, pattern := range strings.Fields(files) {
		if !filepath.IsAbs(pattern) {
			pattern = filepath.Join(baseDir, pattern)
		}
		matches, err := filepath.Glob(pattern)
		if err != nil || len(matches) == 0 {
			sd.res.fileNote(NoteIncludeNoMatch,
				"[include] pattern "+pattern+" matched no files.")
			continue
		}
		for _, m := range matches {
			if err := sd.loadFile(m); err != nil {
				sd.res.fileNote(NoteIncludeUnreadable,
					"couldn't read included file "+m+": "+err.Error())
			}
		}
	}
}

// finish turns programs into services, annotates group members, and skips the
// daemon-level sections with a note.
func (sd *supervisordState) finish() *Result {
	groupOf := sd.buildGroupMap()
	sd.readGlobalEnv()
	for i := range sd.sections {
		s := &sd.sections[i]
		kind, name := splitSectionName(s.name)
		switch kind {
		case "program":
			sd.processProgram(name, s, groupOf[name])
		case "group":
			// A file note, not a row: a group maps onto each member's `group =`.
			sd.res.fileNote(NoteGroup,
				"[group:"+name+"] — RunWisp has no program groups; its members were "+
					"imported individually and tagged with the group name.")
		case "eventlistener", "fcgi-program":
			// A row, because the operator runs this process today and has to
			// reimplement it.
			sd.res.addItemAt(s.name, 0).note(NoteSectionUnsupported,
				"["+s.name+"] isn't supported — RunWisp has no event listeners or "+
					"FastCGI process manager. Nothing was imported for it.")
		case "supervisord":
			sd.noteGlobal(s)
		case "supervisorctl", "unix_http_server", "inet_http_server", "rpcinterface":
			sd.res.fileNote(NoteSectionDaemon,
				"["+s.name+"] is supervisord daemon config with no RunWisp equivalent. "+
					"Skipped: RunWisp's daemon is configured in [daemon] and the --host/--port flags.")
		default:
			sd.res.fileNote(NoteSectionUnrecognized,
				"["+s.name+"] wasn't recognized and was skipped.")
		}
	}
	return sd.res
}

// buildGroupMap maps a program name to its group; the last group wins, as in
// supervisord.
func (sd *supervisordState) buildGroupMap() map[string]string {
	groupOf := map[string]string{}
	for i := range sd.sections {
		s := &sd.sections[i]
		kind, name := splitSectionName(s.name)
		if kind != "group" {
			continue
		}
		programs, ok := s.get("programs")
		if !ok {
			continue
		}
		for _, p := range strings.Split(programs, ",") {
			if p = strings.TrimSpace(p); p != "" {
				groupOf[p] = name
			}
		}
	}
	return groupOf
}

func (sd *supervisordState) processProgram(rawName string, s *iniSection, group string) {
	p := sd.expandProgram(rawName, s, group)
	s = p.s
	taskKind := programKind(s)
	user, _ := s.get("user")
	id := OwnedEntry{Kind: taskKind, Run: p.run, User: user}
	ref, name, skip := sd.names.resolve(rawName, finalizeTaskName(strings.TrimSpace(rawName), "program"), id, 0)
	if skip {
		return
	}
	if p.run == "" {
		ref.note(NoteNoCommand, "the original [program] had no command= line, so there is nothing to run. "+
			"Nothing was imported for it.")
		return
	}
	for _, n := range p.notes {
		ref.note(n.Kind, n.Message)
	}
	isService := taskKind.IsService()

	prefix, schedule := "services.", "service"
	if !isService {
		prefix, schedule = "tasks.", "@reboot"
	}
	b := block{header: prefix + name}

	if group != "" {
		b.set("group", tomlString(group))
	}
	b.set("run", tomlVerbatimString(p.run))
	if isService {
		sd.applyRestart(&b, s, ref)
	} else {
		sd.applyRunOnce(&b, s, ref)
	}
	sd.applyProgramKeys(&b, p, ref, isService)
	setDefaults(&b, ref, isService)
	capEnv(p.env, ref)
	ref.emit(name, taskKind, schedule, p.run, withEnv(b, p.env)...)
}

// setDefaults writes supervisord's defaults where RunWisp's differ.
func setDefaults(b *block, ref itemRef, isService bool) {
	if !b.has("graceful_stop") {
		ref.setGracefulStop(b, "10s", "supervisord's default stopwaitsecs")
	}
	if !isService {
		return
	}
	if !b.has("healthy_after") {
		b.setComment("healthy_after", `"1s"`, "supervisord's default startsecs")
	}
	if !b.has("restart_attempts") {
		b.setComment("restart_attempts", "3", "supervisord's default startretries")
	}
}

// programKind: a [program] is a service, except with autorestart=false (or no,
// off, 0), which runs once and becomes a task. supervisord's default is
// "unexpected", so an omitted autorestart is a service.
func programKind(s *iniSection) model.TaskKind {
	if v, ok := s.get("autorestart"); ok {
		if on, valid := parseBool(v); valid && !on {
			return model.KindTask
		}
	}
	return model.KindService
}

// applyRestart maps autorestart onto restart. supervisord's default (`unexpected`)
// is RunWisp's on_failure; true is RunWisp's default and emits no key. The false
// spellings became tasks in programKind. Any other value is reported.
func (sd *supervisordState) applyRestart(b *block, s *iniSection, ref itemRef) {
	v, ok := s.get("autorestart")
	if on, valid := parseBool(v); ok && valid && on {
		return
	}
	if ok && !strings.EqualFold(strings.TrimSpace(v), "unexpected") {
		sd.noteUnreadable(ref, "autorestart", v)
		return
	}
	b.set("restart", tomlString(string(model.RestartOnFailure)))
	if ok {
		ref.note(NoteAutorestartUnexpected,
			"autorestart=unexpected → restart = \"on_failure\". supervisord decides what's "+
				"unexpected from exitcodes (default 0); RunWisp counts any non-zero exit as a failure.")
		return
	}
	ref.note(NoteAutorestartUnexpected,
		"autorestart not set (supervisord defaults to unexpected) → restart = \"on_failure\". "+
			"supervisord decides what's unexpected from exitcodes (default 0); RunWisp counts "+
			"any non-zero exit as a failure.")
}

// applyRunOnce makes a task fire at boot (honoring autostart) and never restart.
func (sd *supervisordState) applyRunOnce(b *block, s *iniSection, ref itemRef) {
	runOnStart := true
	if v, ok := s.get("autostart"); ok {
		if parsed, valid := parseBool(v); valid {
			runOnStart = parsed
		} else {
			sd.noteUnreadable(ref, "autostart", v)
		}
	}
	if runOnStart {
		b.set("run_on_start", "true")
	}
	ref.note(NoteRunOnce,
		"autorestart is off → imported as a run-once task (run_on_start), "+
			"so it runs at boot and isn't restarted.")
}

// supervisordCosmeticKey lists the keys dropped without a word: supervisord's own
// bookkeeping, nothing about how the process runs. Noting them would mark nearly
// every service "changed" and teach the reader to ignore the mark.
var supervisordCosmeticKey = map[string]bool{
	"process_name":          true, // supervisord's own process naming template
	"serverurl":             true, // how the child talks back to supervisord
	"stdout_events_enabled": true, // event-listener plumbing, and we have no listeners
	"stderr_events_enabled": true,
}

// applyProgramKeys maps the program's keys onto b. Service-only keys on a task are dropped with a
// note, and the unmapped ones are reported together at the end.
func (sd *supervisordState) applyProgramKeys(b *block, p *supervisordProgram, ref itemRef, isService bool) {
	var dropped []string
	for _, key := range p.s.keys {
		value, _ := p.s.get(key)
		switch key {
		case "programs", "autorestart", "environment":
		case "autostart":
			sd.applyAutostart(b, value, ref, isService)
		case "directory":
			sd.applyDirectory(b, p.dir, ref)
		case "user":
			setUser(b, ref, key, value)
		case "umask", "stopsignal", "stopwaitsecs":
			if !applyProcessKey(b, key, value, ref) {
				sd.noteUnreadable(ref, key, value)
			}
		case "priority", "startsecs", "startretries", "numprocs":
			sd.applyServiceKey(b, key, value, ref, isService)
		case "stdout_logfile", "stderr_logfile", "redirect_stderr",
			"stdout_logfile_maxbytes", "stderr_logfile_maxbytes",
			"stdout_logfile_backups", "stderr_logfile_backups",
			"stdout_capture_maxbytes", "stderr_capture_maxbytes",
			"stdout_syslog", "stderr_syslog":
			// One note covers however many log keys appear.
			ref.noteOnce(NoteLogsDropped,
				"log file settings were dropped — RunWisp captures stdout and stderr "+
					"per run automatically (see log_max_size / keep_runs to tune).")
		case "stopasgroup", "killasgroup":
			ref.note(NoteSignalScope,
				key+"="+value+" has no direct RunWisp equivalent; RunWisp signals the "+
					"process and its children on stop.")
		default:
			if !supervisordCosmeticKey[key] {
				dropped = append(dropped, key)
			}
		}
	}
	if len(dropped) > 0 {
		ref.note(NoteKeysUnsupported,
			"these supervisord keys have no RunWisp equivalent and were dropped: "+
				strings.Join(dropped, ", ")+".")
	}
}

// applyProcessKey is false for a value it can't read.
func applyProcessKey(b *block, key, value string, ref itemRef) bool {
	switch key {
	case "umask":
		mask, err := strconv.ParseUint(value, 8, 16)
		if err != nil || mask > 0o777 {
			return false
		}
		b.set("umask", tomlString(fmt.Sprintf("%03o", mask)))
	case "stopsignal":
		canonical, ok := model.NormalizeSignalName(value)
		if !ok {
			return false
		}
		b.set("stop_signal", tomlString(canonical))
	case "stopwaitsecs":
		d, ok := secondsValue(value)
		if !ok {
			return false
		}
		ref.setGracefulStop(b, d, "")
	}
	return true
}

// noteUnreadable reports a mapped key whose value couldn't be read, so a typo
// doesn't silently fall back to a default.
func (sd *supervisordState) noteUnreadable(ref itemRef, key, value string) {
	ref.note(NoteKeyUnreadable,
		key+"="+value+" isn't a value RunWisp can read, so the setting was dropped.")
}

func (sd *supervisordState) applyAutostart(b *block, value string, ref itemRef, isService bool) {
	if !isService {
		return // task case folded into run_on_start above
	}
	if v, ok := parseBool(value); ok {
		b.set("autostart", strconv.FormatBool(v))
		return
	}
	sd.noteUnreadable(ref, "autostart", value)
}

func (sd *supervisordState) applyDirectory(b *block, value string, ref itemRef) {
	if value == "" {
		return // run changes into it, see buildRun
	}
	b.set("working_dir", tomlString(value))
	if !filepath.IsAbs(value) {
		ref.note(NoteRelativeDirectory,
			"directory="+value+" is relative; RunWisp resolves working_dir "+
				"against the runwisp.toml location.")
	}
}

// applyServiceKey maps the keys that only make sense for a service.
func (sd *supervisordState) applyServiceKey(b *block, key, value string, ref itemRef, isService bool) {
	if !sd.serviceOnly(key, ref, isService) {
		return
	}
	set := func(tomlKey, tomlValue string, readable bool) {
		if !readable {
			sd.noteUnreadable(ref, key, value)
			return
		}
		b.set(tomlKey, tomlValue)
	}
	switch key {
	case "priority":
		n, err := strconv.Atoi(value)
		set("priority", strconv.Itoa(n), err == nil)
	case "startsecs":
		d, ok := secondsValue(value)
		set("healthy_after", tomlString(d), ok)
	case "startretries":
		n, err := strconv.Atoi(value)
		if n > maxRestartAttempts {
			ref.note(NoteKeysUnsupported, fmt.Sprintf("startretries=%s is over RunWisp's limit, imported as %d.",
				value, maxRestartAttempts))
			n = maxRestartAttempts
			err = nil
		}
		set("restart_attempts", strconv.Itoa(n), err == nil && n >= 0)
	case "numprocs":
		sd.applyNumprocs(b, value, ref)
	}
}

func (sd *supervisordState) applyNumprocs(b *block, value string, ref itemRef) {
	n, err := strconv.Atoi(value)
	if err != nil || n <= 0 {
		sd.noteUnreadable(ref, "numprocs", value)
		return
	}
	if n > maxInstances {
		ref.note(NoteKeysUnsupported, fmt.Sprintf("numprocs=%d is over RunWisp's limit, imported as %d.", n, maxInstances))
		n = maxInstances
	}
	b.set("instances", strconv.Itoa(n))
	if n > 1 {
		ref.note(NoteInstances,
			"numprocs became instances. Each instance gets a distinct "+
				"RUNWISP_INSTANCE_INDEX (0-based) in place of %(process_num)s.")
	}
}

// serviceOnly reports whether a service-only key applies. For a run-once task it
// returns false and leaves a note.
func (sd *supervisordState) serviceOnly(key string, ref itemRef, isService bool) bool {
	if isService {
		return true
	}
	ref.note(NoteServiceKeyDropped,
		key+" was dropped — it only applies to always-on services, and this "+
			"program imported as a run-once task (autorestart is off).")
	return false
}

// splitSectionName splits "program:web" into ("program", "web"). A bare section
// name has no second part.
func splitSectionName(s string) (kind, name string) {
	kind, name, _ = strings.Cut(s, ":")
	return kind, strings.TrimSpace(name)
}

func parseBool(value string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "true", "1", "yes", "on":
		return true, true
	case "false", "0", "no", "off":
		return false, true
	}
	return false, false
}

// secondsValue turns a seconds count into a duration like "10s". It returns false
// for a non-integer, a negative one, or more than a duration holds.
func secondsValue(value string) (string, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || n < 0 || n > int(maxDuration/time.Second) {
		return "", false
	}
	return strconv.Itoa(n) + "s", true
}
