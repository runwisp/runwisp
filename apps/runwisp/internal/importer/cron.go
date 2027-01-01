// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package importer

import (
	"bufio"
	"io"
	"io/fs"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/account"
	"github.com/runwisp/runwisp/apps/runwisp/internal/cronspec"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
)

type CronOptions struct {
	// System means the lines carry a user column, as in /etc/crontab and
	// /etc/cron.d/*. A `crontab -l` dump has none.
	System bool
	// Detect sniffs for the system format when System is false: a header legend
	// with a user column switches to it, and a line that looks like it carries
	// one only gets a warning. Off when the operator forces the format.
	Detect bool
	// Existing are the entries the live config already owns, so re-importing a
	// promoted job skips it. See Owned.
	Existing Owned
	// User is the account every job runs as, for a spool crontab whose owner is
	// its filename. Mutually exclusive with System.
	User string
	// LookPath returns where name is found on pathList, or "". With it set, a
	// job whose program DaemonPATH has but cron's PATH lacks gets a note: it
	// would exit 127 on every run. Nil skips the check.
	LookPath   func(name, pathList string) string
	DaemonPATH string
	// OwnerUnknown: the crontab was piped in, so its jobs run as the daemon and
	// the report says so once.
	OwnerUnknown bool
	// UserExists reports whether name is an account on this machine. Set it for
	// the machine's own crontabs, so a line missing its user column is caught by
	// crond's own rule. Shape alone can't tell: in `* * * * * echo hello`, `echo`
	// is a well-shaped login name.
	//
	// Nil means shape only, for a crontab from another host. The Detect sniff
	// still asks this machine, as it only warns.
	UserExists func(string) bool
	// OnPath reports whether a name is an executable on PATH. Detect only flags
	// a user column that is an account and not also a program: `date` and `rsync`
	// are both on some hosts. Nil means exec.LookPath.
	OnPath func(string) bool
	// NameSuffix names the source in a task name (see CronNameSuffix). Without
	// QualifyNames only a name that is already taken gets it, in place of a
	// positional -2. That way a name depends on its source and not on how many
	// files were read before it. Leave it empty for a one-off import.
	NameSuffix string
	// QualifyNames appends NameSuffix to every derived name. An anacron job id or
	// a bun-cron title is a name the operator chose, so it is kept as written.
	QualifyNames bool
	// Flavor decides what CRON_TZ means. Leave it unknown for a crontab that
	// isn't this machine's.
	Flavor CronFlavor
	// HostStat answers the file tests in a distro guard, so a job that does
	// nothing on this host is left out with a note (see noopGuard). Nil imports
	// every guarded job as written.
	HostStat func(string) (fs.FileInfo, error)
	// Seed is mixed into the time picked for a random range (`0~59 3 * * *`), so
	// that hosts sharing one crontab don't all pick the same one. Normally the
	// hostname.
	Seed string
	// SkipHourlyAnacron leaves HourlyAnacronPath out of a job that runs
	// /etc/cron.hourly. Set it when RunWisp also reads /etc/anacrontab: that
	// script starts anacron, which would run every job in it a second time.
	SkipHourlyAnacron bool
}

// cronWrappers don't name the real program, so the name deriver skips past them.
// They also can't be a user column.
var cronWrappers = map[string]bool{
	"sudo": true, "nice": true, "ionice": true, "flock": true,
	"env": true, "time": true, "exec": true, "nohup": true,
}

// cronBuiltins stand in front of the real program (`cd / && run-parts …`,
// `test -x foo || …`). The name deriver skips a builtin and its arguments and
// resumes at the next command position.
var cronBuiltins = map[string]bool{
	"cd": true, "test": true, "[": true, "[[": true,
	"command": true, "eval": true, "builtin": true,
}

// cronInterpreters are common commands that open a per-user job (`python
// /app/x.py`) and must never be mistaken for a user column.
var cronInterpreters = map[string]bool{
	"bash": true, "sh": true, "zsh": true, "fish": true, "dash": true,
	"python": true, "python2": true, "python3": true, "perl": true,
	"ruby": true, "node": true, "nodejs": true, "php": true, "deno": true,
	"curl": true, "wget": true, "make": true, "go": true, "java": true,
}

// ParseCrontab converts a crontab into a *Result. Malformed lines become notes in
// the report, not errors.
func ParseCrontab(r io.Reader, opts CronOptions) (*Result, error) {
	res := &Result{}
	cp := &crontabParser{
		res:    res,
		names:  newNamer(res, opts.Existing, clashSuffix(opts)),
		opts:   opts,
		system: opts.System,
		env:    map[string]string{},
	}

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for line := 1; sc.Scan(); line++ {
		cp.line = line
		cp.feedLine(sc.Text())
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}

	cp.bannerIfAmbiguous()
	if cp.proseJobs && !cp.cronShaped {
		// A README or a script, not a crontab: its rows would be prose read as
		// schedules.
		res.items, res.blocks = nil, nil
		res.fileNote(NoteNotACrontab, "this doesn't look like a crontab: no line is a cron "+
			"schedule followed by a command, so nothing was imported.")
	}
	if opts.OwnerUnknown && opts.User == "" && !cp.system && len(res.items) > 0 {
		res.fileNote(NoteOwnerUnknown, "A piped crontab doesn't say whose it is, so these jobs run as "+
			"the daemon's user. If they belong to another account, add user = \"<name>\" to each task, "+
			"or import the file itself (runwisp import cron /var/spool/cron/crontabs/<name>).")
	}
	return cp.res, nil
}

// crontabParser is the running state of one crontab parse.
type crontabParser struct {
	res   *Result
	names *namer
	opts  CronOptions

	system bool
	// ambiguous is for the whole file and gives an import one banner at the top.
	// lineAmbiguous is for the line being fed: the live cron loader must know
	// which rows not to schedule.
	ambiguous     bool
	lineAmbiguous bool
	// line is the 1-based number of the line being fed, stamped onto each row.
	line int

	env      map[string]string
	shell    string
	timezone string
	// timezoneErr is why the crontab's CRON_TZ can't be used.
	timezoneErr    error
	cronTZNoted    bool   // the CRON_TZ-ignored note was already added for this file
	pendingComment string // a "# ..." line directly above a job
	// mailto is the MAILTO in force for the next job, "" for none.
	mailto string

	// anacron is set for an anacrontab (see ParseAnacrontab).
	anacron bool
	// jobName is the anacrontab job-id to name the job after. approxPeriod means
	// its period was only approximated.
	jobName      string
	approxPeriod bool
	// cronShaped is set once a job line's schedule looks like cron fields, valid
	// or not, and proseJobs once one is words. Only the second means the file
	// isn't a crontab.
	cronShaped, proseJobs bool
}

func (cp *crontabParser) addItem(source string) itemRef {
	return cp.res.addItemAt(source, cp.line)
}

func (cp *crontabParser) feedLine(raw string) {
	line := strings.TrimSpace(raw)
	if line == "" {
		cp.pendingComment = ""
		return
	}
	if strings.HasPrefix(line, "#") {
		cp.handleComment(line)
		return
	}
	// Before job parsing: cron treats NAME = value as a setting.
	if name, value, ok := cronEnvLine(line); ok {
		cp.handleEnv(name, value)
		return
	}
	// In per-user mode, flag a line that seems to carry a user column rather
	// than silently folding the username into the command.
	cp.lineAmbiguous = cp.opts.Detect && !cp.system && cp.looksLikeUserColumn(line)
	cp.ambiguous = cp.ambiguous || cp.lineAmbiguous
	cp.handleJob(line)
}

func (cp *crontabParser) handleComment(line string) {
	comment := strings.TrimSpace(strings.TrimPrefix(line, "#"))
	// A column legend (`# m h dom mon dow command`) is never a job description,
	// so drop it. One with a user column also switches on system parsing, but
	// only when sniffing.
	if legend, hasUser := isCronHeaderLegend(comment); legend {
		if hasUser && cp.opts.Detect && !cp.system {
			cp.system = true
		}
		cp.pendingComment = ""
		return
	}
	if isCrontabSpoolHeader(comment) && cp.line == cp.res.headerLines+1 {
		cp.res.headerLines++
	}
	if isCrontabSpoolHeader(comment) || isCommentedOutJob(comment) || isRunwispMarker(comment) {
		cp.pendingComment = ""
		return
	}
	cp.pendingComment = comment
}

// isCommentedOutJob reports a disabled job line (`#15 3 * * * /srv/backup.sh`),
// which must not become the description of the live job below it.
func isCommentedOutJob(comment string) bool {
	j, ok := splitCronJobLine(comment, false)
	if !ok {
		return false
	}
	return j.runOnStart || validSchedule(j.schedule)
}

// isRunwispMarker reports the `# runwisp: …` note promote leaves above a job it
// moved out of this crontab.
func isRunwispMarker(comment string) bool {
	return strings.HasPrefix(comment, "runwisp:")
}

func (cp *crontabParser) handleEnv(name, value string) {
	switch strings.ToUpper(name) {
	case "SHELL":
		cp.shell = value
		if value != "" && !filepath.IsAbs(value) {
			cp.res.fileNote(NoteShellNotAbsolute,
				"crontab SHELL="+value+" is not an absolute path; RunWisp needs an "+
					"absolute shell path. The imported tasks keep the default shell.")
		}
	case "MAILTO":
		cp.mailto = mailtoAddr(value)
		cp.noteMailto(cp.mailto)
	case "CRON_TZ":
		cp.env[name] = value
		if cp.opts.Flavor == CronFlavorDebian {
			// Debian cron has no CRON_TZ support and fires in the system zone.
			cp.noteCronTZIgnored(value)
			break
		}
		cp.timezone = value
		cp.timezoneErr = cronspec.Validate("* * * * *", value)
	default:
		// TZ included: no cron schedules by it, it only reaches the command.
		cp.env[name] = value
	}
	cp.pendingComment = ""
}

func (cp *crontabParser) handleJob(line string) {
	parsed := cp.importJob(line)
	cp.pendingComment = ""
	if parsed && cp.mailto != "" {
		cp.res.cronMails = true
	}
	if !parsed {
		// A line we can't read is still a job, so it gets a row with the line
		// verbatim.
		cp.addItem(line).note(NoteLineUnparseable,
			"this isn't a schedule followed by a command, so nothing was imported for it.")
	}
}

// mailtoAddr maps both spellings of cron's "mail nobody" (an empty value and a
// literal "") to "".
func mailtoAddr(value string) string {
	addr := strings.TrimSpace(value)
	if addr == `""` {
		return ""
	}
	return addr
}

// noteCronTZIgnored says, once per crontab, that its CRON_TZ did not become the
// task timezone because this host's cron never scheduled by it.
func (cp *crontabParser) noteCronTZIgnored(value string) {
	if cp.cronTZNoted {
		return
	}
	cp.cronTZNoted = true
	cp.res.fileNote(NoteCronTZIgnored,
		"crontab sets CRON_TZ="+value+", which this host's Debian cron ignores: its jobs "+
			"fire in the system timezone, so RunWisp keeps that schedule and only passes "+
			"CRON_TZ to the job.")
}

// noteMailto explains what happens to a crontab's MAILTO. It hands over the exact
// TOML for a notifier, because until one exists the mail is simply off. The
// importer doesn't write it: that is a daemon-wide setting and the operator's
// choice. An empty MAILTO matches RunWisp's behaviour and gets no note.
func (cp *crontabParser) noteMailto(addr string) {
	if addr == "" {
		return
	}
	cp.res.fileNote(NoteMailto,
		"crontab sets MAILTO="+addr+". crond mails a job's output; RunWisp notifies on "+
			"the event instead, so the closest equivalent is a sendmail notifier through "+
			"the same MTA. Add to your root runwisp.toml:\n"+
			"    [notifiers.mta]\n"+
			"    type = \"sendmail\"\n"+
			"    from = \"runwisp@localhost\"\n"+
			"    to   = [\""+addr+"\"]\n"+
			"then put notify = [\"mta\"] on the tasks you want mail from. "+
			"Note the difference: crond mailed any output at all, this mails failures.")
}

func (cp *crontabParser) bannerIfAmbiguous() {
	if !cp.ambiguous {
		return
	}
	cp.res.topComments = append(cp.res.topComments,
		"⚠ TODO: some lines may carry a user column (this looks like a system",
		"  crontab). If a `run = \"…\"` below begins with a username, re-run with",
		"  `runwisp import cron --system`.")
}

// nameJob picks the task name from the derived base, the pending comment and the
// job's legacy names. It also returns the description to keep: a bun-cron marker
// names the job, so it isn't kept as one.
func (cp *crontabParser) nameJob(base, command, asWritten string, id OwnedEntry) (string, string, []namedEntry) {
	description := cp.pendingComment
	if cp.jobName != "" {
		base = finalizeTaskName(strings.ReplaceAll(cp.jobName, ".", "-"), base)
		return base, description, cp.legacyNames(base, base, command, asWritten, id)
	}
	if title, bun := strings.CutPrefix(description, "bun-cron: "); bun {
		// Bun.cron() marks each job it writes with "# bun-cron: <title>".
		base = finalizeTaskName(title, base)
		return base, "", cp.legacyNames(base, base, command, asWritten, id)
	}
	legacy := cp.legacyNames(legacyCronName(command), cronName110(command), command, asWritten, id)
	if slug := commentName(description); slug != "" {
		base = finalizeTaskName(slug, base)
	}
	if cp.opts.QualifyNames {
		base = qualifiedName(base, cp.opts.NameSuffix)
	}
	return base, description, legacy
}

// importJob turns one job line into its [tasks.NAME] block, with the SHELL,
// CRON_TZ and env vars in effect at that point in the file. They go onto the task
// and never into [defaults] or [daemon], which an included staging file may not
// set. It returns false when the line isn't a job.
func (cp *crontabParser) importJob(line string) bool {
	j, ok := splitCronJobLine(line, cp.system)
	if !ok {
		return false
	}
	cp.noteShape(j)
	if cp.noteSuspectUserColumn(line, j.user) {
		return true // a row was added; nothing to emit for a line this shape
	}
	// Everything below works from what crond would execute, not the raw field.
	cc := cronCommand{run: j.command}
	if !cp.anacron { // anacron hands the command to sh as is; '%' means nothing to it
		cc = splitCronPercent(j.command)
	}
	command := cc.run
	// What is left after a leading `cd DIR &&` is what RunWisp runs, so it also
	// identifies the entry on re-import.
	cwd, asWritten := splitLeadingCd(command)
	run, devNull, skipsAnacron := cp.runCommand(asWritten)
	cc.run = run

	base := deriveCronName(command)
	if why := cp.noopReason(command, j.schedule); why != "" {
		cp.addItem(base).note(NoteNoopHere, why)
		return true
	}
	written := j.schedule
	j.schedule = pickRandomTimes(j.schedule, cp.opts.Seed+"\n"+line)
	owner := cp.applyOwner(j)
	id := OwnedEntry{Kind: model.KindTask, Run: run, User: owner, Schedule: cronSchedule(j.schedule, j.runOnStart)}
	base, description, legacy := cp.nameJob(base, command, asWritten, id)
	ref, name, skip := cp.names.resolve(base, base, id, cp.line, legacy...)
	if skip {
		return true
	}
	if cp.lineAmbiguous {
		ref.note(NoteSystemAmbiguous,
			"the sixth field on this line looks like a username, so this may be a system "+
				"crontab line whose user column has been read as part of the command. "+
				"Re-run with --system to split it out, or --system=false to accept it as written.")
	}
	b := block{header: "tasks." + name}
	if j.schedule != written {
		ref.note(NoteRandomTimePicked,
			"cron picks a random time for "+written+" each time it loads the crontab; RunWisp picked "+j.schedule+" for this host and keeps it.")
		b.lead = append(b.lead, "Picked from the crontab's random range "+written+".")
	}
	if skipsAnacron {
		ref.note(NoteHourlyAnacron,
			"runs everything in /etc/cron.hourly except 0anacron, which starts anacron: RunWisp runs the jobs in "+
				AnacrontabPath+" itself.")
		b.lead = append(b.lead, "Skips 0anacron: RunWisp runs the jobs in "+AnacrontabPath+" itself.")
	}
	// The note only lives in this report. The comment travels with the table
	// through promote.
	if devNull != "" {
		ref.note(NoteDevNullDropped,
			"dropped "+devNull+": cron used it to stop mail, and RunWisp sends none, so the run's log shows the output.")
		b.lead = append(b.lead, "Dropped "+devNull+" so the run's log shows the output; RunWisp sends no cron mail.")
	}
	if target := OutputRedirect(run); target != "" {
		ref.note(NoteOutputRedirected,
			"it sends output to "+target+", and RunWisp can't show that part in the run's log. "+
				"Remove the redirect to capture it.")
		b.lead = append(b.lead, "Output goes to "+target+"; RunWisp can't show that part. Remove the redirect to capture it.")
	}
	cp.noteProgramNotOnPath(&b, ref, run)
	if description != "" {
		b.set("description", tomlString(description))
	}

	cp.applySchedule(&b, ref, j.schedule, j.runOnStart)
	if cp.approxPeriod {
		ref.note(NoteAnacronPeriod,
			"anacron runs this every so many days; cron can only say every so many days of the "+
				"month, so the count restarts on the 1st.")
	}

	if owner != "" {
		b.set("user", tomlString(owner))
	}
	// A relative SHELL was already flagged in handleEnv.
	if cp.shell != "" && filepath.IsAbs(cp.shell) {
		b.set("shell", tomlString(cp.shell))
	}
	// crond hands a job PATH, SHELL, HOME and LOGNAME and nothing else, so start
	// from a clean environment too. A PATH= from the crontab lands in the task's
	// own env and layers over it.
	b.set("env_base", tomlString(string(model.EnvBaseClean)))
	cp.applyWorkingDir(&b, cwd)
	cp.applyFiringPolicies(&b, !j.runOnStart)

	cp.applyCommand(&b, ref, cc)
	ref.emit(name, model.KindTask, id.Schedule, run, withEnv(b, cp.env)...)
	return true
}

// runCommand is the command RunWisp runs for one written in a crontab. Cron
// mails what a job prints, so `>/dev/null 2>&1` was there to keep it quiet.
// RunWisp sends no mail, and output thrown away is output no run log can show,
// so the redirect goes and comes back as devNull. See dropDevNullRedirect.
func (cp *crontabParser) runCommand(asWritten string) (run, devNull string, skipsAnacron bool) {
	if cp.opts.SkipHourlyAnacron {
		if hourly, ok := withoutHourlyAnacron(asWritten); ok {
			return hourly, "", true
		}
	}
	run, devNull = dropDevNullRedirect(asWritten)
	return run, devNull, false
}

// noopReason says why a job never does anything on this host, or is empty.
func (cp *crontabParser) noopReason(command, schedule string) string {
	if why, noop := noopGuard(command, cp.opts.HostStat); noop {
		return why + ", so its guard makes it do nothing on this box"
	}
	if cp.opts.HostStat != nil && cronspec.NeverFires(schedule) {
		return schedule + " names a day that never comes, so cron never runs it"
	}
	return ""
}

// noteProgramNotOnPath flags a job whose program cron's PATH can't find but the
// daemon's can. In the php:* images php is in /usr/local/bin and cron's PATH is
// /usr/bin:/bin, so every run exits 127, in real cron too.
func (cp *crontabParser) noteProgramNotOnPath(b *block, ref itemRef, run string) {
	if cp.opts.LookPath == nil {
		return
	}
	tokens := strings.Fields(run)
	prog, _ := firstCommandProgram(tokens, noLauncher, false)
	// ponytail: firstCommandProgram returns a basename, so a bare token equal to
	// it stands in for "named without a path". A path-qualified program with the
	// same name also appearing bare as an argument is checked by mistake.
	if prog == "" || !slices.Contains(tokens, prog) {
		return
	}
	jobPath := cp.env["PATH"]
	if jobPath == "" {
		jobPath = model.CleanEnvPath
	}
	if cp.opts.LookPath(prog, jobPath) != "" {
		return
	}
	found := cp.opts.LookPath(prog, cp.opts.DaemonPATH)
	if found == "" {
		return
	}
	dir := filepath.Dir(found)
	ref.note(NoteProgramNotOnPath, prog+" is in "+dir+", which is not on the job's PATH ("+jobPath+
		"), so every run fails with exit 127 (command not found), as it does under cron. "+
		"Add PATH="+dir+":"+jobPath+" to the crontab.")
	b.lead = append(b.lead, prog+" is in "+dir+", not on this task's PATH ("+jobPath+"); set PATH in the crontab or in env.")
}

// noLauncher is for callers that want the program a job runs rather than the
// name it gets.
func noLauncher(string) (func([]string) string, bool) { return nil, false }

// legacyNames are the names older releases gave this job, so a task imported or
// promoted under one is recognized rather than run twice:
//   - v18 is RunWisp 1.8 and earlier's name, which kept the cd in run and named
//     PHP console jobs `php`.
//   - v110 is the 1.9/1.10 name: bare, or with the source's suffix when another
//     file had taken it first. Its in-file -2 is left out because it can't be
//     reproduced.
func (cp *crontabParser) legacyNames(v18, v110, command, asWritten string, id OwnedEntry) []namedEntry {
	old := id
	old.Run = command
	kept := id
	kept.Run = asWritten
	out := []namedEntry{{name: v18, id: old}, {name: v110, id: id}, {name: v110, id: kept}}
	if cp.opts.NameSuffix != "" {
		out = append(out, namedEntry{name: v110 + "-" + cp.opts.NameSuffix, id: id}, namedEntry{name: v110 + "-" + cp.opts.NameSuffix, id: kept})
	}
	return out
}

// clashSuffix is appended to a name another source owns. A qualified source's
// names already carry its suffix, so a clash there is numbered instead.
func clashSuffix(opts CronOptions) string {
	if opts.QualifyNames {
		return ""
	}
	return opts.NameSuffix
}

type cronJobLine struct {
	schedule   string // five fields or an @descriptor; empty when runOnStart
	user       string // the system-crontab user column; empty in per-user mode
	command    string
	runOnStart bool // set by @reboot
}

// splitCronJobLine splits a job line into schedule, user and command, for both the
// @keyword shorthand and the five-field form. In system mode it peels the user
// column off both, since `@reboot root /usr/bin/foo` is valid in /etc/crontab.
// A leading `-` (cronie, SUSE: don't syslog this job) is dropped.
func splitCronJobLine(line string, system bool) (cronJobLine, bool) {
	line = strings.TrimPrefix(line, "-")
	if strings.HasPrefix(line, "@") {
		return splitCronDescriptorLine(line, system)
	}

	nFields := 5
	if system {
		nFields = 6 // schedule (5) + user column
	}
	tok, rest, ok := splitFields(line, nFields)
	if !ok || rest == "" {
		return cronJobLine{}, false
	}
	j := cronJobLine{schedule: strings.Join(tok[:5], " "), command: rest}
	if system {
		j.user = tok[5]
	}
	return j, true
}

func splitCronDescriptorLine(line string, system bool) (cronJobLine, bool) {
	tok, rest, ok := splitFields(line, 1)
	if !ok {
		return cronJobLine{}, false
	}
	j := cronJobLine{command: rest}
	switch strings.ToLower(tok[0]) {
	case "@reboot":
		j.runOnStart = true
	case "@annually":
		j.schedule = "@yearly"
	case "@midnight":
		j.schedule = "@daily"
	default:
		j.schedule = tok[0]
	}
	if system {
		userTok, command, ok := splitFields(rest, 1)
		if !ok || command == "" {
			return cronJobLine{}, false // a user column with no command isn't a job
		}
		j.user, j.command = userTok[0], command
	} else if rest == "" {
		return cronJobLine{}, false // a descriptor with no command isn't a job
	}
	return j, true
}

// applyCommand sets `run` and notes how crond's '%' rules changed it.
func (cp *crontabParser) applyCommand(b *block, ref itemRef, cc cronCommand) {
	if cc.stdin != "" {
		// Cut at the '%', because running the field verbatim would run something
		// crond never ran. The lost input is quoted in the TODO.
		b.setComment("run", tomlVerbatimString(cc.run),
			"TODO: crond also piped "+strconv.Quote(cc.stdin)+" to this on stdin.")
		ref.note(NotePercentStdin,
			"crond ended the command at the first '%' and piped "+strconv.Quote(cc.stdin)+
				" to it on standard input. If you meant a literal %, write \\% in the crontab. "+
				"For input, RunWisp has no stdin field: fold it into the command itself "+
				"(a here-doc, or `printf … | cmd`).")
		return
	}
	b.set("run", tomlVerbatimString(cc.run))
	switch {
	case cc.truncated:
		ref.note(NotePercentTranslated,
			"crond ends a command at its first unescaped '%', and this one's carried "+
				"no input, so the trailing '%' was dropped.")
	case cc.unescaped:
		ref.note(NotePercentTranslated,
			`crond reads \% as a literal '%', so the command was imported with the `+
				`backslashes already removed.`)
	}
}

// noteSuspectUserColumn reports, and adds a row for, a system crontab line whose
// sixth field can't be a username. `0 3 * * * /usr/bin/foo bar` without its user
// column would put `/usr/bin/foo` in `user` and fail on every firing.
//
// Nothing is emitted for such a line; crond skips it too. The shape check misses
// `* * * * * echo "ticked"`, so with CronOptions.UserExists being an account is
// the whole test, which also allows directory names like `jane.doe`.
func (cp *crontabParser) noteSuspectUserColumn(line, user string) bool {
	if user == "" {
		return false
	}
	exists := cp.opts.UserExists
	if exists != nil && exists(user) {
		return false
	}
	if !isLikelyUsername(user) {
		cp.addItem(line).note(NoteUserColumnSuspect,
			"the sixth field is "+user+", which isn't a username — a system crontab line needs a "+
				"user column between the schedule and the command, so nothing was imported for this.")
		return true
	}
	if exists != nil {
		cp.addItem(line).note(NoteUserColumnSuspect,
			"the sixth field is "+user+", which resolves to no account on this machine — a system "+
				"crontab line needs a user column between the schedule and the command, and this "+
				"line looks like one written without it, so nothing was imported for this. "+
				"Add the user (or create the account) and reload.")
		return true
	}
	return false
}

// applyWorkingDir reproduces crond's rule that a job runs in the home directory of
// its user, where RunWisp would use the daemon's own. The executor resolves `~`
// against whoever the task runs as.
//
// A HOME= line overrides that, as crond changes into the HOME it hands the job.
// cwd, from a leading `cd DIR &&`, wins over both.
func (cp *crontabParser) applyWorkingDir(b *block, cwd string) {
	if cwd != "" {
		b.set("working_dir", tomlString(cwd))
		return
	}
	if home := cp.env["HOME"]; filepath.IsAbs(home) {
		b.set("working_dir", tomlString(home))
		return
	}
	b.set("working_dir", tomlString("~"))
}

// applyOwner returns the account this job runs as: the line's user column, or the
// owner of a spool crontab. Empty means the daemon's account, as for a piped
// `crontab -l`, which names nobody.
func (cp *crontabParser) applyOwner(j cronJobLine) string {
	if j.user != "" {
		return j.user
	}
	return cp.opts.User
}

// applyFiringPolicies pins two keys where RunWisp's defaults differ from crond.
//
// catch_up = 0, because crond has no missed ticks: a daemon started at 15:00 must
// not re-fire the 02:00 backup. Anacron does run a missed job once, so its jobs
// get 1.
//
// on_overlap is written at its default. crond runs overlapping copies where
// RunWisp queues, and an operator who relied on that should see the key.
func (cp *crontabParser) applyFiringPolicies(b *block, scheduled bool) {
	switch {
	case cp.anacron:
		b.setComment("catch_up", "1",
			"like anacron, run a missed job once when the machine is back")
	case scheduled:
		// A @reboot job has no ticks to miss.
		b.setComment("catch_up", "0",
			"cron never re-fires a missed tick")
	}
	b.setComment("on_overlap", tomlString(string(model.PolicyQueue)),
		"cron would overlap instead of queueing")
}

// cronCommand is a crontab command field with crond's '%' rules applied.
type cronCommand struct {
	// run is everything up to the first unescaped '%', with `\%` collapsed to '%'.
	run string
	// stdin is what crond would write to the command's standard input. Empty
	// without an unescaped '%', or when nothing follows it.
	stdin string
	// truncated means an unescaped '%' ended the command, even if stdin is empty.
	truncated bool
	// unescaped means at least one `\%` was collapsed.
	unescaped bool
}

// splitCronPercent applies crontab(5)'s '%' rules: the command ends at the first
// unescaped '%', the rest is fed to it on standard input with each further '%' as
// a newline, and `\%` is a literal '%'. A shell knows none of this, so importing
// the field verbatim would run something else.
func splitCronPercent(command string) cronCommand {
	var cc cronCommand
	var run strings.Builder
	for i := 0; i < len(command); i++ {
		switch command[i] {
		case '\\':
			if i+1 < len(command) && command[i+1] == '%' {
				run.WriteByte('%')
				cc.unescaped = true
				i++
				continue
			}
			run.WriteByte('\\')
		case '%':
			cc.truncated = true
			cc.run = run.String()
			cc.stdin = cronStdin(command[i+1:])
			return cc
		default:
			run.WriteByte(command[i])
		}
	}
	cc.run = run.String()
	return cc
}

// cronStdin turns the text after the '%' that ended the command into the bytes
// crond would write to standard input.
func cronStdin(rest string) string {
	var b strings.Builder
	for i := 0; i < len(rest); i++ {
		switch rest[i] {
		case '\\':
			if i+1 < len(rest) && rest[i+1] == '%' {
				b.WriteByte('%')
				i++
				continue
			}
			b.WriteByte('\\')
		case '%':
			b.WriteByte('\n')
		default:
			b.WriteByte(rest[i])
		}
	}
	return b.String()
}

// applySchedule sets the schedule and timezone. A cron expression that doesn't
// parse is emitted commented, with a TODO.
func (cp *crontabParser) applySchedule(b *block, ref itemRef, schedule string, runOnStart bool) {
	if runOnStart {
		b.set("run_on_start", tomlString(string(model.RunOnStartBoot)))
		// Nothing tells a one-shot boot script from one that execs a server, so every
		// @reboot gets this hint. As a task, a server would sit "running" forever and
		// race the real service for its port.
		const asService = "If this command never exits (a server, a worker), make it a [services.<name>] instead."
		b.lead = append(b.lead, "@reboot: runs once per machine boot, not on daemon restarts.", asService)
		ref.note(NoteRebootLongRunning, asService)
		// An @reboot job still runs under the crontab's timezone.
		cp.applyTimezone(b, ref)
		return
	}
	// Without the timezone, so a bad CRON_TZ isn't blamed on the cron expression.
	// applyTimezone checks the zone.
	if err := cronspec.Validate(schedule, ""); err != nil {
		b.setComment("cron", tomlString(schedule),
			"TODO: RunWisp couldn't parse this cron expression — fix it.")
		ref.note(NoteCronUnparseable,
			"cron expression "+schedule+" didn't parse: "+err.Error())
	} else {
		b.set("cron", tomlString(schedule))
	}
	cp.applyTimezone(b, ref)
}

// applyTimezone sets the crontab's CRON_TZ on the task. A zone RunWisp can't load
// gets a TODO, since config.Load would reject it.
func (cp *crontabParser) applyTimezone(b *block, ref itemRef) {
	if cp.timezone == "" {
		return
	}
	if cp.timezoneErr != nil {
		b.setComment("timezone", tomlString(cp.timezone),
			"TODO: RunWisp couldn't use this timezone — fix it.")
		ref.note(NoteTimezoneInvalid,
			"the crontab's timezone "+cp.timezone+" isn't one RunWisp can use: "+cp.timezoneErr.Error())
		return
	}
	b.set("timezone", tomlString(cp.timezone))
}

// isCrontabSpoolHeader matches the three lines Debian's `crontab` writes atop
// every spool file:
//
//	# DO NOT EDIT THIS FILE - edit the master and reinstall.
//	# (- installed on Fri Oct 16 10:00:00 2026)
//	# (Cron version -- $Id: crontab.c,v 2.13 1994/01/17 03:20:37 vixie Exp $)
func isCrontabSpoolHeader(comment string) bool {
	if strings.HasPrefix(comment, "DO NOT EDIT THIS FILE") {
		return true
	}
	inner, ok := strings.CutPrefix(comment, "(")
	if !ok || !strings.HasSuffix(inner, ")") {
		return false
	}
	return strings.Contains(inner, " installed on ") || strings.HasPrefix(inner, "Cron version")
}

// isCronHeaderLegend reports whether a comment is a column legend, and whether it
// has a user column. It covers `# m h dom mon dow [user] command`, Alpine's
// `# min hour day month weekday command` and Debian's `# * * * * * user-name
// command to be executed`. Requiring "command" plus day-field words or five stars
// keeps it from matching prose.
func isCronHeaderLegend(comment string) (legend, hasUser bool) {
	fields := strings.Fields(strings.ToLower(comment))
	words := map[string]bool{}
	for _, w := range fields {
		words[w] = true
	}
	if !words["command"] || !(words["dom"] || words["dow"] || words["weekday"] || startsWithFiveStars(fields)) {
		return false, false
	}
	return true, words["user"] || words["user-name"]
}

// noteShape records whether a job line's schedule reads as cron fields or as
// words, for the not-a-crontab check at the end of ParseCrontab.
func (cp *crontabParser) noteShape(j cronJobLine) {
	if j.runOnStart || looksLikeCronFields(j.schedule) {
		cp.cronShaped = true
	} else {
		cp.proseJobs = true
	}
}

// looksLikeCronFields reports whether a schedule is made of cron field characters
// and names, valid or not: `61 * * * *` is, `Edit your crontab with crontab` isn't.
func looksLikeCronFields(schedule string) bool {
	if strings.HasPrefix(schedule, "@") {
		return true
	}
	for _, word := range strings.FieldsFunc(strings.ToLower(schedule), func(r rune) bool {
		return strings.ContainsRune(" \t0123456789*/,-?#~", r)
	}) {
		if !cronNames[word] {
			return false
		}
	}
	return true
}

// cronNames are the names and special letters a cron field may hold.
var cronNames = map[string]bool{
	"jan": true, "feb": true, "mar": true, "apr": true, "may": true, "jun": true,
	"jul": true, "aug": true, "sep": true, "oct": true, "nov": true, "dec": true,
	"sun": true, "mon": true, "tue": true, "wed": true, "thu": true, "fri": true, "sat": true,
	"l": true, "w": true, "lw": true, "h": true, // last, weekday, hashed
}

// startsWithFiveStars matches the schedule placeholder in Debian's /etc/crontab
// legend.
func startsWithFiveStars(fields []string) bool {
	if len(fields) < 5 {
		return false
	}
	for _, f := range fields[:5] {
		if f != "*" {
			return false
		}
	}
	return true
}

// looksLikeUserColumn reports whether a line parsed as per-user looks like a
// system one. It is conservative: a valid schedule, then an account on this
// machine that is not also a program on PATH, so `rsync -a a b` never trips it.
func (cp *crontabParser) looksLikeUserColumn(line string) bool {
	j, ok := splitCronJobLine(line, true)
	if !ok {
		return false
	}
	// Without the timezone: a bad CRON_TZ doesn't change what a line looks like.
	if !j.runOnStart && !validSchedule(j.schedule) {
		return false
	}
	if !isLikelyUsername(j.user) {
		return false
	}
	exists, onPath := cp.opts.UserExists, cp.opts.OnPath
	if exists == nil {
		exists = account.Exists
	}
	if onPath == nil {
		onPath = func(name string) bool { _, err := exec.LookPath(name); return err == nil }
	}
	return exists(j.user) && !onPath(j.user)
}

// isLikelyUsername reports whether s has the shape of a login name and isn't a
// known interpreter or wrapper.
func isLikelyUsername(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	if s[0] >= '0' && s[0] <= '9' {
		return false // leading digit → cron value, not a username
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c == '_' || c == '-' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
			return false
		}
	}
	return !cronWrappers[s] && !cronInterpreters[s]
}

// cronEnvLine parses a `NAME = value` assignment, unquoting the value.
func cronEnvLine(line string) (name, value string, ok bool) {
	name, value, ok = strings.Cut(line, "=")
	if !ok {
		return "", "", false
	}
	name = strings.TrimSpace(name)
	if name == "" || strings.ContainsAny(name, " \t/") || (name[0] >= '0' && name[0] <= '9') {
		return "", "", false
	}
	for _, rn := range name {
		if !(rn == '_' || (rn >= 'A' && rn <= 'Z') || (rn >= 'a' && rn <= 'z') || (rn >= '0' && rn <= '9')) {
			return "", "", false
		}
	}
	return name, textutil.TrimMatchedQuotes(strings.TrimSpace(value)), true
}

// splitFields returns the first n whitespace-separated tokens of s and the rest.
// ok is false when s has fewer than n.
func splitFields(s string, n int) (tokens []string, rest string, ok bool) {
	tokens = make([]string, 0, n)
	i := 0
	for len(tokens) < n {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) {
			return tokens, "", false
		}
		start := i
		for i < len(s) && s[i] != ' ' && s[i] != '\t' {
			i++
		}
		tokens = append(tokens, s[start:i])
	}
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return tokens, s[i:], true
}
