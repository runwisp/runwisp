// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package importer

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
)

// supervisord fills in %(...)s once, when it reads the config. What the config
// itself says is filled in here too. %(ENV_X)s of supervisord's own environment
// can't be, so a value carries it as a ref, \x00X\x00, until the run line reads X
// from the daemon's environment.

var (
	sdExpansion = regexp.MustCompile(`%%|%\(([^)]*)\)s|%\(`)
	sdRef       = regexp.MustCompile("\x00([^\x00]*)\x00")
)

// expandSupervisord fills in the names known from the config. env holds the
// variables it sets. unresolved reports an expansion that was left as written.
func expandSupervisord(s string, names, env map[string]string) (out string, unresolved bool) {
	out = sdExpansion.ReplaceAllStringFunc(strings.ReplaceAll(s, "\x00", ""), func(m string) string {
		if m == "%%" {
			return "%"
		}
		key := strings.TrimSuffix(strings.TrimPrefix(m, "%("), ")s")
		if v, ok := names[key]; ok {
			return v
		}
		if x, ok := strings.CutPrefix(key, "ENV_"); ok && envName.MatchString(x) {
			if v, ok := env[x]; ok {
				return v
			}
			return "\x00" + x + "\x00"
		}
		unresolved = true
		return m
	})
	return out, unresolved
}

func hasRef(s string) bool { return strings.ContainsRune(s, 0) }

// shellDouble double-quotes s for sh, with each ref as ${X?}: like supervisord,
// the run fails when X isn't set.
func shellDouble(s string) string {
	s = strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`, "`", "\\`").Replace(s)
	return `"` + sdRef.ReplaceAllString(s, "$${$1?}") + `"`
}

// shellWord quotes one word, in double quotes when single ones would need escapes.
func shellWord(s string) string {
	if strings.Contains(s, "'") && !strings.ContainsAny(s, "\"\\$`") {
		return `"` + s + `"`
	}
	return textutil.ShellWord(s)
}

func (sd *supervisordState) readGlobalEnv() {
	sd.env = map[string]string{}
	idx, ok := sd.byName["supervisord"]
	if !ok {
		return
	}
	written, ok := sd.sections[idx].get("environment")
	if !ok {
		return
	}
	value, unresolved := expandSupervisord(written, nil, nil)
	if unresolved {
		sd.res.fileNote(NoteCommandExpansion, "[supervisord] environment uses supervisord %(...)s expansions RunWisp "+
			"doesn't fill in (e.g. %(host_node_name)s). It was imported as written; review it in each program.")
	}
	var bad []string
	sd.env, bad = cleanSupervisordEnv(parseSupervisordEnv(value))
	if len(bad) > 0 {
		sd.res.fileNote(NoteKeyUnreadable, "[supervisord] "+badEnvMessage(bad))
	}
}

// noteGlobal says what became of [supervisord]. Most of it is about supervisord
// itself, but a few keys reach the programs.
func (sd *supervisordState) noteGlobal(s *iniSection) {
	msg := "[supervisord] is about supervisord itself and was skipped: RunWisp's daemon is configured in [daemon] " +
		"and the --host/--port flags."
	if len(sd.env) > 0 {
		msg += " Its environment= was added to every program."
	}
	var reach []string
	for _, k := range [...]string{"user", "umask", "directory"} {
		if v, ok := s.get(k); ok {
			reach = append(reach, k+"="+v)
		}
	}
	if len(reach) > 0 {
		msg += " " + strings.Join(reach, " and ") + " applied to every program without its own, and isn't imported: " +
			"set user, umask or working_dir where you need it."
	}
	sd.res.fileNote(NoteSectionDaemon, msg)
}

// supervisordProgram is a [program] with its expansions filled in.
type supervisordProgram struct {
	name string
	// s has every key RunWisp maps expanded.
	s *iniSection
	// run is the whole run line, "" without a command.
	run string
	// dir is the working directory, "" when run changes into it.
	dir string
	// env are the variables for the env table; the others are set in run.
	env map[string]string
	// notes are recorded once the program has its report row.
	notes []Note
}

func (p *supervisordProgram) note(kind NoteKind, msg string) {
	p.notes = append(p.notes, Note{Kind: kind, Message: msg})
}

// supervisordStatic are the keys that become a TOML value as they are, so they
// can't read a variable at run time.
var supervisordStatic = textSet("autostart", "autorestart", "user", "umask", "stopsignal", "stopwaitsecs", "priority",
	"startsecs", "startretries", "numprocs")

func (sd *supervisordState) expandProgram(rawName string, raw *iniSection, group string) *supervisordProgram {
	p := &supervisordProgram{name: rawName, s: &iniSection{name: raw.name, values: map[string]string{}}}
	names := map[string]string{"program_name": rawName, "group_name": rawName}
	if group != "" {
		names["group_name"] = group
	}
	env := maps.Clone(sd.env)
	for _, key := range raw.keys {
		written, _ := raw.get(key)
		switch {
		case key == "command": // last, as it may use what environment= sets
		case key == "environment", key == "directory", supervisordStatic[key]:
			v, unresolved := expandSupervisord(written, names, sd.env)
			switch {
			case supervisordStatic[key] && (unresolved || hasRef(v)):
				p.note(NoteCommandExpansion, key+"="+written+" is only known when supervisord starts, and RunWisp "+
					"takes a fixed value. It was left out, so set it before you start this.")
				continue
			case unresolved:
				p.note(NoteCommandExpansion, key+" uses supervisord %(...)s expansions RunWisp doesn't fill in "+
					"(e.g. %(host_node_name)s). The value was imported as written; review it.")
			}
			if key == "environment" {
				vars, bad := cleanSupervisordEnv(parseSupervisordEnv(v))
				maps.Copy(env, vars)
				p.noteBadEnv(bad)
			}
			p.s.set(key, v)
		default:
			p.s.set(key, written)
		}
	}
	p.buildRun(raw, names, env)
	return p
}

// cleanSupervisordEnv takes out the variables RunWisp can't hold.
func cleanSupervisordEnv(vars map[string]string) (env map[string]string, bad []string) {
	for _, k := range slices.Sorted(maps.Keys(vars)) {
		if !envFits(k, sdRef.ReplaceAllString(vars[k], "")) {
			bad = append(bad, sdRef.ReplaceAllString(k, "%(ENV_$1)s"))
			delete(vars, k)
		}
	}
	return vars, bad
}

func (p *supervisordProgram) noteBadEnv(bad []string) {
	if len(bad) > 0 {
		p.note(NoteKeyUnreadable, badEnvMessage(bad))
	}
}

// buildRun writes the run line. What reads the daemon's environment can't be in
// working_dir or env, whose values are fixed, so cd and export do it in front of
// the command.
func (p *supervisordProgram) buildRun(raw *iniSection, names, env map[string]string) {
	command, _ := raw.get("command")
	if strings.TrimSpace(command) == "" {
		return
	}
	// A variable run sets from the daemon's environment is read back by its name.
	fixed := maps.Clone(env)
	maps.DeleteFunc(fixed, func(_, v string) bool { return hasRef(v) })
	expanded, unresolved := expandSupervisord(command, names, fixed)
	if unresolved {
		p.note(NoteCommandExpansion, "command uses supervisord %(...)s expansions RunWisp doesn't fill in "+
			"(e.g. %(process_num)s, %(host_node_name)s). Replace them in the run line. A variable you put there, like "+
			"$RUNWISP_INSTANCE_INDEX, needs double quotes around it, not single ones.")
	}
	line, ok := shellCommand(expanded)
	if !ok {
		p.note(NoteCommandExpansion, "command ends inside a quote or after a backslash, so supervisord can't start it "+
			"either. It was imported as written; review the run line.")
	}

	var prologue []string
	dir, _ := p.s.get("directory")
	reads := sdRefs(dir)
	if hasRef(dir) {
		prologue = append(prologue, "cd "+shellDouble(dir))
	} else {
		p.dir = dir
	}
	for _, v := range env {
		reads = append(reads, sdRefs(v)...)
	}
	// export reads every value before it sets any. A fixed value under a name that
	// is read has to wait for that too, so it goes here and not in the env table.
	var exports []string
	for _, k := range slices.Sorted(maps.Keys(env)) {
		switch v := env[k]; {
		case hasRef(v):
			exports = append(exports, k+"="+shellDouble(v))
		case slices.Contains(reads, k):
			exports = append(exports, k+"="+shellWord(v))
		default:
			continue
		}
		delete(env, k)
	}
	if len(exports) > 0 {
		prologue = append(prologue, "export "+strings.Join(exports, " "))
	}
	p.env, p.run = env, line
	if len(prologue) > 0 {
		p.run = strings.Join(prologue, "\n") + "\nexec " + line
	}

	for _, x := range sdRefs(expanded) {
		if !slices.ContainsFunc(exports, func(e string) bool { return strings.HasPrefix(e, x+"=") }) {
			reads = append(reads, x)
		}
	}
	p.noteDaemonEnv(reads)
}

func (p *supervisordProgram) noteDaemonEnv(reads []string) {
	if len(reads) == 0 {
		return
	}
	slices.Sort(reads)
	reads = slices.Compact(reads)
	msg := "%(ENV_" + strings.Join(reads, ")s, %(ENV_") + ")s came from supervisord's own environment. run now reads " +
		strings.Join(reads, ", ") + " from the environment of the RunWisp daemon, and fails when it isn't set there."
	if user, _ := p.s.get("user"); user != "" && slices.ContainsFunc(reads, func(x string) bool {
		return x == "HOME" || x == "USER" || x == "LOGNAME"
	}) {
		msg += " HOME, USER and LOGNAME are those of " + user + "."
	}
	p.note(NoteDaemonEnv, msg)
}

func sdRefs(s string) []string {
	var out []string
	for _, m := range sdRef.FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	return out
}

// shellCommand writes a command for sh so that it gets the words supervisord made
// of it, without a shell, with Python's shlex. A command both read alike stays as
// written. ok is false when it ends inside a quote or after a backslash.
func shellCommand(command string) (line string, ok bool) {
	w := shellWriter{alike: !hasRef(command)}
	for rest := command; rest != ""; {
		if w.quote != 0 {
			rest = w.quoted(rest)
		} else {
			rest = w.unquoted(rest)
		}
	}
	w.endWord()
	if w.quote != 0 || w.alike {
		return sdRef.ReplaceAllString(command, "$${$1?}"), w.quote == 0
	}
	return strings.Join(w.words, " "), true
}

type shellWriter struct {
	words []string
	word  strings.Builder // the shell text of the word so far
	lit   strings.Builder // its literal text not yet in word
	// inWord also holds for an empty word, "".
	inWord bool
	// quote is the open quote, or a backslash that ended the command.
	quote byte
	// alike holds while sh reads the command as shlex does.
	alike bool
}

// quoted reads on inside a quote, and returns what is left.
func (w *shellWriter) quoted(s string) string {
	c := s[0]
	switch {
	case c == 0:
		return w.ref(s)
	case c == w.quote:
		w.quote = 0
	case w.quote == '"' && (strings.HasPrefix(s, `\"`) || strings.HasPrefix(s, `\\`)):
		w.lit.WriteByte(s[1])
		return s[2:]
	default:
		w.alike = w.alike && (w.quote == '\'' || c != '$' && c != '`' && c != '\\')
		w.lit.WriteByte(c)
	}
	return s[1:]
}

// unquoted reads on outside quotes, and returns what is left.
func (w *shellWriter) unquoted(s string) string {
	c := s[0]
	switch c {
	case 0:
		return w.ref(s)
	case ' ', '\t', '\r', '\n':
		w.alike = w.alike && (c == ' ' || c == '\t')
		w.endWord()
		return s[1:]
	case '"', '\'':
		w.quote = c
	case '\\':
		if len(s) == 1 {
			w.quote = c // nothing left to escape, which shlex refuses like an open quote
			return ""
		}
		if s[1] == 0 { // the backslash goes, the ref stays
			return s[1:]
		}
		w.alike = w.alike && s[1] != '\n'
		w.lit.WriteByte(s[1])
		s = s[1:]
	default:
		w.alike = w.alike && strings.IndexByte("$`*?[]{}~|&;<>()#!", c) < 0
		w.lit.WriteByte(c)
	}
	w.inWord = true
	return s[1:]
}

// ref writes the ref s starts with.
func (w *shellWriter) ref(s string) string {
	name, rest, _ := strings.Cut(s[1:], "\x00")
	w.flush()
	ref := "${" + name + "?}"
	if w.quote != 0 {
		ref = `"` + ref + `"`
	}
	w.word.WriteString(ref)
	w.inWord = true
	return rest
}

func (w *shellWriter) flush() {
	if w.lit.Len() > 0 {
		w.word.WriteString(shellWord(w.lit.String()))
		w.lit.Reset()
	}
}

func (w *shellWriter) endWord() {
	if !w.inWord {
		return
	}
	w.flush()
	if w.word.Len() == 0 {
		w.word.WriteString("''")
	}
	w.words = append(w.words, w.word.String())
	w.word.Reset()
	w.inWord = false
}

// parseSupervisordEnv parses KEY="value",KEY2=value, honoring quotes around values
// that contain commas.
func parseSupervisordEnv(value string) map[string]string {
	env := map[string]string{}
	var key strings.Builder
	var val strings.Builder
	inKey := true
	inQuote := byte(0)
	quotedLen := 0 // how much of val came from inside quotes, where spaces count

	flush := func() {
		k := strings.TrimSpace(key.String())
		if k != "" {
			v := val.String()
			env[k] = v[:quotedLen] + strings.TrimRight(v[quotedLen:], " \t\r\n")
		}
		key.Reset()
		val.Reset()
		quotedLen = 0
		inKey = true
	}

	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case inQuote != 0:
			if c == inQuote {
				inQuote = 0
				quotedLen = val.Len()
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
		case strings.IndexByte(" \t\r\n", c) >= 0 && val.Len() == 0:
			// Whitespace between `=` and the value must not disqualify a quote that
			// follows.
		default:
			val.WriteByte(c)
		}
	}
	flush()
	return env
}
