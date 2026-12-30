// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package importer

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// PM2 describes its apps in two shapes, told apart per entry:
//
//	process list → `~/.pm2/dump.pm2` and `pm2 jlist`: every option resolved, one
//	               entry per instance, and env holding the whole shell environment
//	ecosystem    → what the user wrote, in JSON or YAML (`apps: [...]`)

type PM2Options struct {
	// Existing are the entries the live config already owns, see Owned.
	Existing Owned
	// Dir is where relative paths read from a reader start.
	Dir string
	// Root is set when the import runs as root, so the daemon can switch users.
	Root bool
	// Env names the env_<name> block to apply, as `pm2 start --env <name>` does.
	Env string
}

// ErrPM2JavaScript is an ecosystem file only Node.js can read. RunWisp never
// evaluates it.
var ErrPM2JavaScript = errors.New("this is a JavaScript ecosystem file, which RunWisp doesn't run")

func ParsePM2Files(paths []string, opts PM2Options) (*Result, error) {
	st := newPM2State(opts)
	for _, p := range paths {
		switch strings.ToLower(filepath.Ext(p)) {
		case ".js", ".cjs", ".mjs", ".ts", ".cts", ".mts":
			return nil, fmt.Errorf("%s: %w", p, ErrPM2JavaScript)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		dir, err := filepath.Abs(filepath.Dir(p))
		if err != nil {
			return nil, err
		}
		if err := st.load(data, dir); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
	}
	return st.finish(), nil
}

func ParsePM2Reader(r io.Reader, opts PM2Options) (*Result, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	st := newPM2State(opts)
	if err := st.load(data, opts.Dir); err != nil {
		return nil, err
	}
	return st.finish(), nil
}

type pm2State struct {
	res   *Result
	names *namer
	root  bool
	env   string // PM2Options.Env
	apps  []*pm2App
	// byID merges a process list's instances of one app.
	byID map[string]*pm2App
}

func newPM2State(opts PM2Options) *pm2State {
	res := &Result{}
	return &pm2State{res: res, names: newNamer(res, opts.Existing, ""), root: opts.Root, env: opts.Env, byID: map[string]*pm2App{}}
}

type pm2App struct {
	opts map[string]any
	// listed marks an entry of a process list, not of an ecosystem file.
	listed bool
	// dir is what a relative cwd in an ecosystem file starts from.
	dir string
	env map[string]string
	// badEnv are variables whose name or value RunWisp can't hold.
	badEnv []string
	// wantEnv is PM2Options.Env, envBlock the env_<name> block merged into env.
	wantEnv, envBlock string
	// copies counts a process list's entries, running those not stopped.
	copies, running int
}

func (st *pm2State) load(data []byte, dir string) error {
	doc, err := parsePM2Document(data)
	if err != nil {
		return err
	}
	entries, ok := st.entries(doc)
	if !ok {
		if bytes.Contains(data, []byte("module.exports")) || bytes.Contains(data, []byte("export default")) {
			return ErrPM2JavaScript
		}
		return errors.New("no PM2 apps found: expected a process list (`pm2 save`, `pm2 jlist`) or an ecosystem file with `apps`")
	}
	for _, e := range entries {
		st.add(e, dir)
	}
	return nil
}

// parsePM2Document reads JSON, with comments or without, or YAML. `pm2 jlist` may
// print a notice above its one line of JSON, which is skipped.
func parsePM2Document(data []byte) (any, error) {
	doc, jsonErr := parsePM2JSON(data)
	if jsonErr == nil {
		return doc, nil
	}
	if i := bytes.Index(data, []byte("\n[{")); i >= 0 {
		if doc, err := parsePM2JSON(data[i+1:]); err == nil {
			return doc, nil
		}
	}
	// PM2 reads a .json file as JavaScript, so comments, trailing commas and
	// single quotes are fine there. YAML covers the quotes.
	if t := bytes.TrimSpace(data); len(t) > 0 && bytes.IndexByte([]byte("{[/"), t[0]) >= 0 {
		plain := stripJSONComments(data)
		if doc, err := parsePM2JSON(plain); err == nil {
			return doc, nil
		}
		if yaml.Unmarshal(plain, &doc) == nil {
			return doc, nil
		}
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		if bytes.Contains(data, []byte("module.exports")) || bytes.Contains(data, []byte("export default")) {
			return nil, ErrPM2JavaScript
		}
		return nil, fmt.Errorf("neither JSON (%w) nor YAML (%w)", jsonErr, err)
	}
	return doc, nil
}

// parsePM2JSON keeps numbers as written, so a long id in env isn't rounded.
func parsePM2JSON(data []byte) (doc any, err error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	err = dec.Decode(&doc)
	return doc, err
}

// entries finds the apps in a document: a list, `apps`, package.json's `pm2`, or
// one app on its own.
func (st *pm2State) entries(doc any) ([]map[string]any, bool) {
	switch v := doc.(type) {
	case []any:
		return pm2Entries(v)
	case map[string]any:
		if pm2Truthy(v["deploy"]) {
			st.res.fileNote(NoteSectionDaemon,
				"the deploy section (`pm2 deploy`) has no RunWisp equivalent and was skipped.")
		}
		for _, key := range [...]string{"apps", "pm2"} {
			if inner, ok := v[key]; ok {
				return st.entries(inner)
			}
		}
		for _, key := range [...]string{"script", "exec", "cmd", "command", "pm_exec_path"} {
			if _, ok := v[key]; ok {
				return []map[string]any{v}, true
			}
		}
	}
	return nil, false
}

func pm2Entries(list []any) ([]map[string]any, bool) {
	out := make([]map[string]any, 0, len(list))
	for _, e := range list {
		m, ok := e.(map[string]any)
		if !ok {
			return nil, false
		}
		out = append(out, m)
	}
	return out, true
}

func (st *pm2State) add(entry map[string]any, dir string) {
	if inner, ok := entry["pm2_env"].(map[string]any); ok {
		entry = inner
	}
	a := &pm2App{opts: entry, dir: dir, copies: 1, wantEnv: st.env}
	_, a.listed = entry["pm_exec_path"]
	if !a.listed {
		a.opts = normalizePM2Keys(entry)
		a.env, a.badEnv = pm2Env(a.opts["env"])
		if port := a.text("port"); port != "" {
			a.env["PORT"] = port
		}
		if strings.Contains(a.interpreter(), "python") {
			a.env["PYTHONUNBUFFERED"] = "1" // PM2 sets it, or the log stays empty for long
		}
		if block, ok := a.opts["env_"+st.env].(map[string]any); ok && st.env != "" {
			vars, bad := pm2Env(block)
			maps.Copy(a.env, vars)
			a.badEnv = append(a.badEnv, bad...)
			a.envBlock = st.env
		}
		st.apps = append(st.apps, a)
		return
	}
	if pm2Truthy(entry["pmx_module"]) {
		st.res.fileNote(NoteSectionDaemon,
			a.text("name")+" is a PM2 module, not an app of yours, and was skipped. RunWisp keeps, rotates and "+
				"deletes logs itself (log_max_size, keep_runs).")
		return
	}
	if vars, ok := entry["env"].(map[string]any); ok {
		dropPM2Marker(vars, a.text("name"))
	}
	a.env, a.badEnv = pm2Env(entry["env"])
	dropPM2SessionEnv(a.env)
	if a.text("status") != "stopped" {
		a.running = 1
	}
	// Copies that differ, say in a PORT set by increment_var, stay apart.
	id, _ := json.Marshal([]any{a.text("name"), a.text("namespace"), a.text("pm_cwd"), a.command(), a.env})
	if first, ok := st.byID[string(id)]; ok {
		first.copies++
		first.running += a.running
		return
	}
	st.byID[string(id)] = a
	st.apps = append(st.apps, a)
}

// pm2Alias maps PM2's other names for an option onto the one used here.
var pm2Alias = map[string]string{
	"exec": "script", "cmd": "script", "command": "script",
	"interpreter": "exec_interpreter", "interpreter_args": "node_args",
	"out": "out_file", "output": "out_file", "out_log": "out_file",
	"error": "error_file", "err": "error_file", "err_file": "error_file", "err_log": "error_file",
	"log": "log_file", "cron": "cron_restart", "user": "uid",
}

var camelHump = regexp.MustCompile(`([a-z0-9])([A-Z])`)

// normalizePM2Keys resolves aliases and the camelCase spelling PM2 accepts for
// every option. env and env_<name> stay as written.
func normalizePM2Keys(entry map[string]any) map[string]any {
	out := make(map[string]any, len(entry))
	for k, v := range entry {
		if !strings.HasPrefix(k, "env_") {
			k = strings.ToLower(camelHump.ReplaceAllString(k, "${1}_$2"))
		}
		if full, ok := pm2Alias[k]; ok {
			k = full
		}
		out[k] = v
	}
	return out
}

func (st *pm2State) finish() *Result {
	owners := map[string]bool{}
	listed := false
	for _, a := range st.apps {
		st.process(a)
		listed = listed || a.listed
		if a.text("uid") == "" {
			owners[a.text("username")] = true
		}
	}
	st.noteOwners(owners)
	if listed {
		if st.env != "" {
			st.res.fileNote(NotePM2Env, "--env "+st.env+" only applies to an ecosystem file. PM2's own list already "+
				"holds the environment each app was started with, so that is what was imported.")
		}
		msg := "PM2 saves the whole shell environment with each app, so env below holds more than you set. " +
			"Session variables (HOME, TERM, SSH_* and similar) were left out. Delete what the app doesn't " +
			"need, and move passwords and keys to secrets: env is shown in the web UI and the API."
		st.res.fileNote(NotePM2ShellEnv, msg)
		st.res.topComments = append(st.res.topComments, msg)
	}
	return st.res
}

// noteOwners says which account the apps now run as, unless `user` was written.
func (st *pm2State) noteOwners(owners map[string]bool) {
	const ends = "These run as the daemon's user, which is root after `runwisp service install`: "
	for _, owner := range slices.Sorted(maps.Keys(owners)) {
		switch {
		case owner == "root", owner != "" && st.root:
		case owner == "":
			st.res.fileNote(NoteOwnerUnknown, "An ecosystem file doesn't say which user PM2 runs as. "+ends+
				"add user = \"<name>\" to each service then.")
		default:
			st.res.fileNote(NoteOwnerUnknown, "PM2 ran these apps as "+owner+". "+ends+
				"add user = \""+owner+"\" to each service then.")
		}
	}
}
