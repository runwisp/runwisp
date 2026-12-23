// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package importer

import (
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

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
		case "supervisord", "supervisorctl", "unix_http_server", "inet_http_server", "rpcinterface":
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
	taskKind := programKind(s)
	user, _ := s.get("user")
	id := OwnedEntry{Kind: taskKind, Run: programCommand(s, rawName), User: user}
	ref, name, skip := sd.names.resolve(rawName, finalizeTaskName(strings.TrimSpace(rawName), "program"), id, 0)
	if skip {
		return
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
	run := sd.applyCommand(&b, s, ref, rawName)
	if isService {
		sd.applyRestart(&b, s, ref)
	} else {
		sd.applyRunOnce(&b, s, ref)
	}
	env := sd.applyProgramKeys(&b, s, ref, rawName, isService)
	ref.emit(name, taskKind, schedule, run, withEnv(b, env)...)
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
				"unexpected from exitcodes (default 0,2); RunWisp counts any non-zero exit as a failure.")
		return
	}
	ref.note(NoteAutorestartUnexpected,
		"autorestart not set (supervisord defaults to unexpected) → restart = \"on_failure\". "+
			"supervisord decides what's unexpected from exitcodes (default 0,2); RunWisp counts "+
			"any non-zero exit as a failure.")
}

// programCommand returns the run line a program would import to. applyCommand
// emits the notes and sets the field.
func programCommand(s *iniSection, rawName string) string {
	command, ok := s.get("command")
	if !ok || strings.TrimSpace(command) == "" {
		return ""
	}
	expanded, _ := expandSupervisordTokens(command, rawName)
	return expanded
}

// applyCommand sets the run line, expanding %(program_name)s and flagging other
// expansions. It returns the command, empty when the program had none.
func (sd *supervisordState) applyCommand(b *block, s *iniSection, ref itemRef, rawName string) string {
	command, hasCmd := s.get("command")
	if !hasCmd || strings.TrimSpace(command) == "" {
		b.setComment("run", tomlVerbatimString(""), "TODO: original [program] had no command.")
		ref.note(NoteNoCommand, "the original [program] had no command= line, so there is nothing to run.")
		return ""
	}
	expanded, unresolved := expandSupervisordTokens(command, rawName)
	if unresolved {
		ref.note(NoteCommandExpansion,
			"command uses supervisord %(...)s expansions RunWisp doesn't fill in "+
				"(e.g. %(ENV_x)s, %(process_num)s). Review the run line.")
	}
	b.set("run", tomlVerbatimString(expanded))
	return expanded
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

// applyProgramKeys maps the program's keys onto b and returns its environment, nil
// without an environment= line. Service-only keys on a task are dropped with a
// note, and the unmapped ones are reported together at the end.
func (sd *supervisordState) applyProgramKeys(b *block, s *iniSection, ref itemRef, rawName string, isService bool) map[string]string {
	var env map[string]string
	var dropped []string
	for _, key := range s.keys {
		value, _ := s.get(key)
		switch key {
		case "command", "programs", "autorestart":
		case "autostart":
			sd.applyAutostart(b, value, ref, isService)
		case "directory":
			sd.applyDirectory(b, expandKeyTokens(ref, key, value, rawName), ref)
		case "user":
			b.set("user", tomlString(value))
		case "umask":
			b.set("umask", tomlString(value))
		case "stopsignal":
			if canonical, ok := model.NormalizeSignalName(value); ok {
				b.set("stop_signal", tomlString(canonical))
			} else {
				sd.noteUnreadable(ref, key, value)
			}
		case "stopwaitsecs":
			if d, ok := secondsValue(value); ok {
				b.set("graceful_stop", tomlString(d))
			} else {
				sd.noteUnreadable(ref, key, value)
			}
		case "environment":
			env = parseSupervisordEnv(expandKeyTokens(ref, key, value, rawName))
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
	return env
}

// expandKeyTokens expands %(...)s in environment= and directory=. In
// `PATH="/opt/bin:%(ENV_PATH)s"` the leftover would be a literal part of PATH, so
// what RunWisp can't fill in is flagged.
func expandKeyTokens(ref itemRef, key, value, rawName string) string {
	expanded, unresolved := expandSupervisordTokens(value, rawName)
	if unresolved {
		ref.note(NoteCommandExpansion,
			key+" uses supervisord %(...)s expansions RunWisp doesn't fill in "+
				"(e.g. %(ENV_x)s, %(here)s). The value was imported as written; review it.")
	}
	return expanded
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
		set("restart_attempts", strconv.Itoa(n), err == nil)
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
	b.set("instances", strconv.Itoa(n))
	if n > 1 {
		ref.note(NoteInstances,
			"numprocs="+value+" became instances. Each instance gets a distinct "+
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
// for a non-integer.
func secondsValue(value string) (string, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil {
		return "", false
	}
	return strconv.Itoa(n) + "s", true
}

// expandSupervisordTokens resolves %(program_name)s and the %% escape, and reports
// whether expansions RunWisp can't fill (%(ENV_x)s, %(process_num)s) remain.
func expandSupervisordTokens(s, programName string) (string, bool) {
	const name = "%(program_name)s"
	var b strings.Builder
	unresolved := false
	for i := 0; i < len(s); i++ {
		switch {
		case strings.HasPrefix(s[i:], "%%"):
			b.WriteByte('%')
			i++
		case strings.HasPrefix(s[i:], name):
			b.WriteString(programName)
			i += len(name) - 1
		default:
			unresolved = unresolved || strings.HasPrefix(s[i:], "%(")
			b.WriteByte(s[i])
		}
	}
	return b.String(), unresolved
}

// parseSupervisordEnv parses KEY="value",KEY2=value, honoring quotes around values
// that contain commas.
func parseSupervisordEnv(value string) map[string]string {
	env := map[string]string{}
	var key strings.Builder
	var val strings.Builder
	inKey := true
	inQuote := byte(0)

	flush := func() {
		k := strings.TrimSpace(key.String())
		if k != "" {
			env[k] = strings.TrimSpace(val.String())
		}
		key.Reset()
		val.Reset()
		inKey = true
	}

	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case inQuote != 0:
			if c == inQuote {
				inQuote = 0
			} else {
				val.WriteByte(c)
			}
		case c == '=' && inKey:
			inKey = false
		case c == ',':
			flush()
		case inKey:
			key.WriteByte(c)
		case (c == '"' || c == '\'') && val.Len() == 0:
			inQuote = c
		case (c == ' ' || c == '\t') && val.Len() == 0:
			// Whitespace between `=` and the value must not disqualify a quote that
			// follows.
		default:
			val.WriteByte(c)
		}
	}
	flush()
	return env
}
