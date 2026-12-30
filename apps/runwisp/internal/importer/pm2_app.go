// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package importer

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/cronspec"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
)

func (st *pm2State) process(a *pm2App) {
	kind, schedule, prefix := model.KindService, "service", "services."
	cron := a.text("cron_restart")
	if cron == "0" {
		cron = "" // PM2's way to switch it off
	}
	if v, ok := a.opts["autorestart"]; ok && !pm2Truthy(v) {
		kind, schedule, prefix = model.KindTask, cron, "tasks."
	}
	instances := a.instances()

	run := a.command()
	if run != "" && kind.IsService() && instances != 1 {
		run = a.instancePrefix() + run
	}
	user := a.user(st.root)
	source := a.name()
	ref, name, skip := st.names.resolve(source, finalizeTaskName(source, "app"), OwnedEntry{Kind: kind, Run: run, User: user}, 0)
	if skip {
		return
	}
	if run == "" {
		ref.note(NoteNoCommand, "the app has no script, so there is nothing to run. Nothing was imported for it.")
		return
	}

	b := block{header: prefix + name}
	a.applyCommand(&b, ref, run, user)
	if kind.IsService() {
		a.applyInstances(&b, ref, instances)
		a.applyRestart(&b, ref)
		if cron != "" {
			ref.note(NoteKeysUnsupported, "cron_restart: a service has no restart schedule. Add a task with cron = \""+
				cron+"\" and run = \"runwisp restart "+name+"\" instead.")
		}
	} else {
		if schedule == "" && a.runsAtStart() {
			schedule = "@reboot"
		}
		if err := a.applyTask(&b, ref, cron, instances); err != nil {
			schedule = ""
		}
	}
	if size := a.size("max_memory_restart", ref); size != "" {
		b.set("max_memory", tomlString(size))
	}
	a.applyStop(&b, ref)
	capEnv(a.env, ref)
	a.noteDropped(ref)
	a.noteInterpreter(ref)

	// The notes travel with the table, for whoever opens the file later.
	for _, n := range st.res.items[ref.i].Notes {
		b.lead = append(b.lead, n.Message)
	}
	ref.emit(name, kind, schedule, run, withEnv(b, a.env)...)
}

func (a *pm2App) applyCommand(b *block, ref itemRef, run, user string) {
	if ns := a.text("namespace"); ns != "" && ns != "default" {
		b.set("group", tomlString(ns))
	}
	b.set("run", tomlVerbatimString(run))
	if dir := a.workingDir(); dir != "" {
		b.set("working_dir", tomlString(dir))
	}
	setUser(b, ref, "uid", user)
}

// text returns a scalar option as PM2 would print it, "" when unset.
func (a *pm2App) text(key string) string { s, _ := pm2Text(a.opts[key]); return s }

func (a *pm2App) name() string {
	if n := a.text("name"); n != "" {
		return n
	}
	base := filepath.Base(a.text("script"))
	return strings.TrimSuffix(base, filepath.Ext(base))
}

func (a *pm2App) workingDir() string {
	if a.listed {
		return a.text("pm_cwd")
	}
	cwd := a.text("cwd")
	if a.dir == "" || filepath.IsAbs(cwd) {
		return cwd
	}
	return filepath.Join(a.dir, cwd)
}

// user is the account an app runs as: its own uid and gid, or, imported by root,
// the account that ran PM2. Another daemon can't switch users, see noteOwners.
func (a *pm2App) user(root bool) string {
	if uid := a.text("uid"); uid != "" {
		if gid := a.text("gid"); gid != "" {
			return uid + ":" + gid
		}
		return uid
	}
	if owner := a.text("username"); root && owner != "root" {
		return owner
	}
	return ""
}

// command builds the run line. PM2 spawns its words without a shell, so each is
// quoted. "" means the app has no script.
func (a *pm2App) command() string {
	var words []string
	interpreter := a.interpreter()
	if interpreter != "none" {
		words = append(words, interpreter)
		words = append(words, pm2Words(a.opts["node_args"])...)
	}
	switch script := a.text("script"); {
	case a.listed && a.text("pm_exec_path") != "":
		words = append(words, a.text("pm_exec_path"))
	case a.listed || script == "":
		return ""
	case strings.Contains(script, " "):
		// PM2 hands a script with spaces to bash and ignores args.
		return "bash -c " + textutil.ShellQuote(script)
	case interpreter == "none" && !strings.Contains(script, "/") && isFile(filepath.Join(a.workingDir(), script)):
		words = append(words, "./"+script) // PM2 looks in cwd before PATH, a shell only in PATH
	default:
		words = append(words, script)
	}
	words = append(words, pm2Words(a.opts["args"])...)
	for i, w := range words {
		words[i] = textutil.ShellWord(w)
	}
	return strings.Join(words, " ")
}

func isFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

var pm2InterpreterFor = map[string]string{
	".js": "node", ".cjs": "node", ".mjs": "node", ".ts": "bun", ".tsx": "bun",
	".sh": "bash", ".py": "python3", ".rb": "ruby", ".php": "php", ".pl": "perl",
	".coffee": "coffee", ".ls": "lsc",
}

// interpreter is what runs the script, "none" when it runs directly. An
// ecosystem file may leave it out; PM2 then goes by the extension.
func (a *pm2App) interpreter() string {
	if i := a.text("exec_interpreter"); i != "" {
		if strings.HasPrefix(i, "node@") {
			return "node"
		}
		return i
	}
	script := a.text("script")
	if a.listed || strings.Contains(script, " ") {
		return "none"
	}
	if i, ok := pm2InterpreterFor[filepath.Ext(script)]; ok {
		return i
	}
	// Such as node_modules/next/dist/bin/next: JavaScript that needn't be executable.
	if strings.Contains(script, "node_modules/") && !strings.Contains(script, "/.bin/") {
		return "node"
	}
	return "none"
}

func (a *pm2App) noteInterpreter(ref itemRef) {
	written := a.text("exec_interpreter")
	switch {
	case strings.HasPrefix(written, "node@"):
		ref.note(NoteCommandExpansion, "interpreter "+written+": RunWisp doesn't pick a Node.js version. "+
			"Put the full path to that node in run.")
	case written == "" && a.interpreter() == "bun":
		ref.note(NoteCommandExpansion, "no interpreter set for a TypeScript file: PM2 uses bun, or node when bun "+
			"isn't installed. Imported with bun, change run if you use node.")
	}
	if strings.Contains(a.text("pm_exec_path"), "/pm2/lib/") {
		ref.note(NoteCommandExpansion, "this is PM2's own file server (`pm2 serve`), so it needs PM2 installed. "+
			"Replace run with another static file server before you remove PM2.")
	}
}

// instances is how many copies run; 0 or less counts from the number of cores.
func (a *pm2App) instances() int {
	if a.listed {
		return a.copies
	}
	v, ok := a.opts["instances"]
	if !ok || v == nil {
		return 1
	}
	n, _ := strconv.Atoi(a.text("instances")) // "max" is 0, as in PM2
	return n
}

// instancePrefix sets the variable apps test to do a job in one copy only.
func (a *pm2App) instancePrefix() string {
	v := a.text("instance_var")
	if v == "" {
		v = "NODE_APP_INSTANCE"
	}
	if !envName.MatchString(v) {
		return ""
	}
	return v + `="$RUNWISP_INSTANCE_INDEX" `
}

// pm2ForkOnly are the interpreters PM2 falls back to fork mode for.
var pm2ForkOnly = regexp.MustCompile(`(^|/)(bash|sh|python[0-9.]*|php|ruby|perl)$`)

// clustered reports cluster mode, PM2's default once a JavaScript app sets
// instances.
func (a *pm2App) clustered() bool {
	if !a.listed && pm2ForkOnly.MatchString(a.interpreter()) {
		return false
	}
	if mode := a.text("exec_mode"); mode != "" {
		return strings.HasPrefix(mode, "cluster")
	}
	switch filepath.Base(a.interpreter()) {
	case "node", "bun":
		return a.opts["instances"] != nil
	}
	return false
}

// applyInstances keeps a fork-mode app's number. Cluster copies shared one port,
// which separate processes can't open, so those come over as one.
func (a *pm2App) applyInstances(b *block, ref itemRef, n int) {
	const perCore = "one copy per CPU core"
	written := "instances = " + a.text("instances")
	switch {
	case n == 1:
	case a.clustered():
		ran, again := fmt.Sprintf("%d copies", n), fmt.Sprintf("instances = %d", min(n, maxInstances))
		if n <= 0 {
			ran, again = perCore+" ("+written+")", "instances to the number you want"
		}
		limit := ""
		if n > maxInstances {
			limit = fmt.Sprintf(" RunWisp's limit is %d.", maxInstances)
		}
		b.setComment("instances", "1", "TODO: PM2 ran "+ran+" in cluster mode.")
		ref.note(NotePM2Instances, "PM2 ran "+ran+" in cluster mode, where they share one port. RunWisp starts "+
			"separate processes, and only the first could open that port, so this is imported as one copy. To run "+
			"more, have the app listen with reusePort: true (Node.js 22.12 or newer, on Linux), then set "+again+
			". An app that opens no port can have that right away."+limit)
	case n <= 0:
		b.setComment("instances", "1", "TODO: PM2 started "+perCore+", set the number you want.")
		ref.note(NotePM2Instances, written+" counts CPU cores, and RunWisp takes a fixed number. Imported as 1, "+
			"set the number you want.")
	case n > maxInstances:
		b.set("instances", strconv.Itoa(maxInstances))
		ref.note(NotePM2Instances, fmt.Sprintf("%d instances is over RunWisp's limit, imported as %d.", n, maxInstances))
	default:
		b.set("instances", strconv.Itoa(n))
	}
}

// applyRestart maps the restart options. PM2 counts an app as up after one
// second and RunWisp after 60, so that is always written: a worker that exits
// every 20 seconds on purpose must not go FATAL.
func (a *pm2App) applyRestart(b *block, ref itemRef) {
	if a.listed && a.running == 0 {
		b.setComment("autostart", "false", "it was stopped in PM2")
	} else if v, ok := a.opts["autostart"]; ok && !pm2Truthy(v) {
		b.set("autostart", "false")
	}
	if codes := pm2Words(a.opts["stop_exit_codes"]); len(codes) > 0 {
		if slices.Contains(codes, "0") {
			b.set("restart", tomlString(string(model.RestartOnFailure)))
		}
		if len(codes) > 1 || codes[0] != "0" {
			ref.note(NoteKeysUnsupported, "stop_exit_codes "+strings.Join(codes, ", ")+
				": RunWisp can only leave a service stopped after exit code 0 (restart = \"on_failure\").")
		}
	}

	delay, backoff := "restart_delay", model.BackoffConstant
	if pm2Truthy(a.opts["exp_backoff_restart_delay"]) {
		delay, backoff = "exp_backoff_restart_delay", model.BackoffExponential
	}
	if d := a.duration(delay, ref); d != "" {
		b.set("restart_delay", tomlString(d))
		b.set("restart_backoff", tomlString(string(backoff)))
	}
	if d := a.duration("min_uptime", ref); d != "" {
		b.set("healthy_after", tomlString(d))
	} else {
		b.setComment("healthy_after", `"1s"`, "PM2's default min_uptime")
	}
	a.applyMaxRestarts(b, ref)
}

func (a *pm2App) applyMaxRestarts(b *block, ref itemRef) {
	written := a.text("max_restarts")
	if written == "" {
		return
	}
	n, err := strconv.Atoi(written)
	if err != nil || n < 0 {
		notePM2Unreadable(ref, "max_restarts", written)
		return
	}
	if n > maxRestartAttempts {
		ref.note(NoteKeysUnsupported, fmt.Sprintf("max_restarts = %d is over RunWisp's limit, imported as %d.", n, maxRestartAttempts))
		n = maxRestartAttempts
	}
	b.set("restart_attempts", strconv.Itoa(n))
}

// runsAtStart is false for a run-once app that had already ended when the list
// was saved, which PM2 doesn't start again either.
func (a *pm2App) runsAtStart() bool {
	v, ok := a.opts["autostart"]
	return (!a.listed || a.running > 0) && (!ok || pm2Truthy(v))
}

// applyTask maps an app with autorestart off: a job on its cron_restart schedule,
// or one that runs once. The error is a schedule RunWisp can't read: the task is
// then written without one, as the file wouldn't load with it.
func (a *pm2App) applyTask(b *block, ref itemRef, cron string, instances int) error {
	var cronErr error
	if cron != "" {
		cronErr = cronspec.Validate(cron, "")
	}
	switch {
	case cronErr != nil:
		ref.note(NoteCronUnparseable, "cron_restart = "+cron+" didn't parse: "+cronErr.Error()+
			". The task has no schedule until you add cron.")
	case cron != "":
		b.set("cron", tomlString(cron))
		b.setComment("catch_up", "0", "PM2 never re-fires a missed tick")
		b.setComment("on_overlap", tomlString(string(model.PolicyKill)), "cron_restart ends a run still going")
		ref.note(NoteRunOnce, "autorestart is off and cron_restart is set, so this is a scheduled task. PM2 also ran "+
			"it once at every start: add run_on_start = true if you want that.")
	case a.runsAtStart():
		b.set("run_on_start", "true")
		ref.note(NoteRunOnce, "autorestart is off, so this is a task that runs once when the daemon starts.")
	default:
		ref.note(NoteRunOnce, "autorestart is off and PM2 wasn't running it, so this is a task you start by hand.")
	}
	var dropped []string
	if instances != 1 {
		dropped = append(dropped, "instances")
	}
	for _, k := range [...]string{
		"exp_backoff_restart_delay", "max_restarts", "min_uptime", "restart_delay", "stop_exit_codes",
	} {
		if pm2Truthy(a.opts[k]) {
			dropped = append(dropped, k)
		}
	}
	if len(dropped) > 0 {
		ref.note(NoteServiceKeyDropped, strings.Join(dropped, ", ")+" only apply to a service and were dropped.")
	}
	return cronErr
}

// applyStop pins SIGINT, which PM2 sends and its docs tell apps to handle;
// RunWisp's default is SIGTERM.
func (a *pm2App) applyStop(b *block, ref itemRef) {
	b.setComment("stop_signal", `"SIGINT"`, "what PM2 sends")
	if d := a.duration("kill_timeout", ref); d != "" {
		ref.setGracefulStop(b, d, "")
	}
	if v, ok := a.opts["treekill"]; ok && !pm2Truthy(v) {
		ref.note(NoteSignalScope, "treekill = false: RunWisp always signals the process and its children on stop.")
	}
}

// pm2Quiet are the options mapped elsewhere, and those that say nothing about how
// the app runs.
var pm2Quiet = textSet("script", "name", "namespace", "cwd", "args", "exec_interpreter", "node_args", "env", "port",
	"uid", "gid", "username", "instances", "exec_mode", "instance_var", "autostart", "autorestart", "cron_restart",
	"restart_delay", "exp_backoff_restart_delay", "min_uptime", "max_restarts", "stop_exit_codes", "kill_timeout",
	"max_memory_restart", "treekill", "ignore_watch", "watch_options", "watch_delay", "merge_logs", "pid_file", "pid", "vizion", "pmx",
	"automation", "windows_hide", "kill_retry_time", "force", "write", "execute_command", "disable_trace",
	"disable_source_map_support")

// pm2Listed are the unmapped options worth naming from a process list, where most
// other keys are PM2's own state or shell variables.
var pm2Listed = textSet("filter_env", "source_map_support", "trace", "v8", "event_loop_inspector", "deep_monitoring",
	"post_update", "append_env_to_name", "io")

func textSet(keys ...string) map[string]bool {
	set := make(map[string]bool, len(keys))
	for _, k := range keys {
		set[k] = true
	}
	return set
}

// noteDropped reports every option that is set and has no RunWisp key.
func (a *pm2App) noteDropped(ref itemRef) {
	var other, envs []string
	for _, k := range slices.Sorted(maps.Keys(a.opts)) {
		v := a.opts[k]
		if pm2Quiet[k] || !pm2Truthy(v) {
			continue
		}
		if name, ok := strings.CutPrefix(k, "env_"); ok {
			if _, isEnv := v.(map[string]any); isEnv {
				envs = append(envs, name)
				continue
			}
		}
		if !a.noteOption(k, ref) && (!a.listed || pm2Listed[k]) {
			other = append(other, k)
		}
	}
	a.noteEnvBlocks(ref, envs)
	if len(a.badEnv) > 0 {
		ref.note(NoteKeyUnreadable, badEnvMessage(a.badEnv))
	}
	if len(other) > 0 {
		ref.note(NoteKeysUnsupported, "no RunWisp equivalent for: "+strings.Join(other, ", ")+". Left out.")
	}
}

// noteEnvBlocks says which env_<name> blocks were left out. An entry of a process
// list has the block PM2 started it with merged into env already.
func (a *pm2App) noteEnvBlocks(ref itemRef, blocks []string) {
	if a.listed || a.envBlock != "" {
		return
	}
	if a.wantEnv != "" {
		ref.note(NotePM2Env, "this app has no env_"+a.wantEnv+", so only env was imported.")
	}
	if len(blocks) == 0 {
		return
	}
	pick := blocks[0]
	if slices.Contains(blocks, "production") {
		pick = "production"
	}
	ref.note(NotePM2Env, "env_"+strings.Join(blocks, ", env_")+": PM2 uses these only with --env, so they were left "+
		"out. Import again with --env "+textutil.ShellWord(pick)+" to include it.")
}

// noteOption explains an option worth more than its name; false means k isn't one.
func (a *pm2App) noteOption(k string, ref itemRef) bool {
	switch k {
	case "watch":
		ref.note(NoteKeysUnsupported, "watch: RunWisp doesn't watch files. Run `runwisp restart` after a change.")
	case "wait_ready", "listen_timeout":
		ref.noteOnce(NotePM2Ready, "wait_ready and listen_timeout: RunWisp doesn't listen for "+
			"process.send('ready'). A [services.*.health_check] can tell it when the app is up.")
	case "shutdown_with_message":
		ref.note(NoteKeysUnsupported, "shutdown_with_message: RunWisp stops an app with a signal, not a message. "+
			"Handle SIGINT in the app.")
	case "increment_var":
		ref.note(NoteKeysUnsupported, "increment_var = "+a.text(k)+": every instance gets the same env. Work the value "+
			"out from RUNWISP_INSTANCE_INDEX.")
	case "out_file", "error_file", "log_file", "log_date_format", "log_type", "time", "disable_logs",
		"pm_out_log_path", "pm_err_log_path", "pm_log_path":
		if a.customLog(k) {
			ref.noteOnce(NoteLogsDropped, "log settings were dropped: RunWisp captures stdout and stderr per run "+
				"with timestamps (see log_max_size and keep_runs).")
		}
	default:
		return false
	}
	return true
}

// customLog is false for the log paths PM2 fills in itself.
func (a *pm2App) customLog(key string) bool {
	return !strings.HasPrefix(key, "pm_") || !strings.Contains(a.text(key), "/.pm2/logs/")
}
