// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package importer

import (
	"slices"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// The report has one row per job in the source, whatever became of it. It is
// separate from the emitted TOML, so a job that produced none still shows up.

// NoteKind identifies what a note is about. Severity belongs to the kind, not to
// the call site; see info.
type NoteKind int

const (
	NoteShellNotAbsolute NoteKind = iota
	NoteMailto
	NoteSystemAmbiguous
	NoteLineUnparseable
	NoteCronUnparseable
	NoteTimezoneInvalid
	// Split because the severity differs: collapsing `\%` is faithful, input
	// piped on stdin can't be expressed.
	NotePercentTranslated
	NotePercentStdin
	NoteUserColumnSuspect
	NoteCronTZIgnored
	NoteNoopHere
	NoteAnacronPeriod
	NoteOutputRedirected
	NoteDevNullDropped
	NoteRebootLongRunning
	NoteNotACrontab
	NoteOwnerUnknown
	NoteProgramNotOnPath
	NoteRandomTimePicked
	NoteHourlyAnacron

	NoteAlreadyDefined
	NoteRenamedOwned
	NoteRenamedCollision

	NoteIncludeUnresolved
	NoteIncludeNoMatch
	NoteIncludeUnreadable
	NoteGroup
	NoteSectionUnsupported
	NoteSectionDaemon
	NoteSectionUnrecognized
	NoteAutorestartUnexpected
	NoteNoCommand
	NoteCommandExpansion
	NoteRunOnce
	NoteLogsDropped
	NoteSignalScope
	NoteRelativeDirectory
	NoteServiceKeyDropped
	NoteInstances
	NoteKeysUnsupported
	NoteKeyUnreadable

	NoteSystemdNoName
	NoteSystemdNoExecStart
	NoteSystemdMultiExec
	NoteSystemdExecPrefix
	NoteSystemdType
	NoteSystemdTemplate
	NoteSystemdSandbox
	NoteSystemdSocketActivation
	NoteSystemdRestartBehavior
	NoteSystemdOneshot
	NoteSystemdEnvFileMulti
	NoteSystemdEnvFileMissing
	NoteSystemdTimerNoService
	NoteSystemdTimerMultiCalendar
	NoteSystemdTimerApprox
	NoteSystemdStartedByTimer
	NoteSystemdDropIns

	NotePM2Instances
	NotePM2Ready
	NotePM2ShellEnv

	// noteKindCount bounds the enum and must stay last.
	noteKindCount
)

// info returns the kind's slug and its two severity answers.
//
// blocking: a human must look before relying on the job, because the TOML has a
// TODO, the command is wrong, or nothing was imported.
//
// unsafeLive: the job must not run as imported, so include_cron leaves it out. The
// two are independent: a MAILTO blocks but the job itself is safe to run.
//
// An unlisted kind returns an empty slug.
func (k NoteKind) info() (slug string, blocking, unsafeLive bool) {
	inf := noteKindInfo[k]
	return inf.slug, inf.blocking, inf.unsafeLive
}

// noteSeverity is one kind's entry in noteKindInfo. See NoteKind.info.
type noteSeverity struct {
	slug                 string
	blocking, unsafeLive bool
}

var noteKindInfo = map[NoteKind]noteSeverity{
	NoteShellNotAbsolute: {
		// A bash-ism fails visibly, with the error in the run's output.
		slug: "shell-not-absolute", blocking: true, unsafeLive: false,
	},
	NoteMailto: {
		// Nobody gets the mail until a notifier exists, but the job runs as before.
		slug: "mailto", blocking: true, unsafeLive: false,
	},
	NoteSystemAmbiguous: {
		// The command may still have a username glued to its front.
		slug: "system-crontab-ambiguous", blocking: true, unsafeLive: true,
	},
	NoteLineUnparseable: {slug: "line-unparseable", blocking: true, unsafeLive: true},
	NoteCronUnparseable: {slug: "cron-unparseable", blocking: true, unsafeLive: true},
	NoteTimezoneInvalid: {
		// The wrong zone is the wrong schedule.
		slug: "timezone-invalid", blocking: true, unsafeLive: true,
	},
	NotePercentTranslated: {slug: "percent-translated", blocking: false, unsafeLive: false},
	NotePercentStdin: {
		// The command would run without the input it needs.
		slug: "percent-stdin", blocking: true, unsafeLive: true,
	},
	NoteCronTZIgnored: {
		// The job keeps firing when the host's cron fired it.
		slug: "cron-tz-ignored", blocking: true, unsafeLive: false,
	},
	NoteUserColumnSuspect: {
		// Neither the user nor the command is one the operator wrote.
		slug: "user-column-suspect", blocking: true, unsafeLive: true,
	},
	NoteNoopHere: {
		// The job's own guard skips it on this host.
		slug: "noop-here", blocking: false, unsafeLive: false,
	},
	NoteAnacronPeriod:         {slug: "anacron-period", blocking: false, unsafeLive: false},
	NoteOutputRedirected:      {slug: "output-redirected", blocking: false, unsafeLive: false},
	NoteDevNullDropped:        {slug: "devnull-dropped", blocking: false, unsafeLive: false},
	NoteRebootLongRunning:     {slug: "reboot-long-running", blocking: false, unsafeLive: false},
	NoteNotACrontab:           {slug: "not-a-crontab", blocking: true, unsafeLive: true},
	NoteOwnerUnknown:          {slug: "owner-unknown", blocking: false, unsafeLive: false},
	NoteProgramNotOnPath:      {slug: "program-not-on-path", blocking: false, unsafeLive: false},
	NoteRandomTimePicked:      {slug: "random-time-picked", blocking: false, unsafeLive: false},
	NoteHourlyAnacron:         {slug: "hourly-anacron", blocking: false, unsafeLive: false},
	NoteAlreadyDefined:        {slug: "already-defined", blocking: false, unsafeLive: false},
	NoteRenamedOwned:          {slug: "renamed-owned", blocking: false, unsafeLive: false},
	NoteRenamedCollision:      {slug: "renamed-collision", blocking: false, unsafeLive: false},
	NoteIncludeUnresolved:     {slug: "include-unresolved", blocking: true, unsafeLive: false},
	NoteIncludeNoMatch:        {slug: "include-no-match", blocking: true, unsafeLive: false},
	NoteIncludeUnreadable:     {slug: "include-unreadable", blocking: true, unsafeLive: false},
	NoteGroup:                 {slug: "group", blocking: false, unsafeLive: false},
	NoteSectionUnsupported:    {slug: "section-unsupported", blocking: true, unsafeLive: true},
	NoteSectionDaemon:         {slug: "section-daemon", blocking: false, unsafeLive: false},
	NoteSectionUnrecognized:   {slug: "section-unrecognized", blocking: false, unsafeLive: false},
	NoteAutorestartUnexpected: {slug: "autorestart-unexpected", blocking: false, unsafeLive: false},
	NoteNoCommand:             {slug: "no-command", blocking: true, unsafeLive: true},
	NoteCommandExpansion: {
		slug: "command-expansion", blocking: true, unsafeLive: true,
	},
	NoteRunOnce:           {slug: "run-once", blocking: false, unsafeLive: false},
	NoteLogsDropped:       {slug: "logs-dropped", blocking: false, unsafeLive: false},
	NoteSignalScope:       {slug: "signal-scope", blocking: false, unsafeLive: false},
	NoteRelativeDirectory: {slug: "relative-directory", blocking: false, unsafeLive: false},
	NoteServiceKeyDropped: {slug: "service-key-dropped", blocking: false, unsafeLive: false},
	NoteInstances:         {slug: "instances", blocking: false, unsafeLive: false},
	NoteKeysUnsupported:   {slug: "keys-unsupported", blocking: false, unsafeLive: false},
	NoteKeyUnreadable:     {slug: "key-unreadable", blocking: false, unsafeLive: false},
	NoteSystemdNoName: {
		// The operator must set a real name; the mapping itself is intact.
		slug: "systemd-no-name", blocking: false, unsafeLive: false,
	},
	NoteSystemdNoExecStart: {
		slug: "systemd-no-execstart", blocking: true, unsafeLive: true,
	},
	NoteSystemdMultiExec: {
		// RunWisp runs one command; the unit's others were left as a TODO.
		slug: "systemd-multi-exec", blocking: true, unsafeLive: true,
	},
	NoteSystemdExecPrefix: {
		// The prefix changed argv[0] or privileges, which RunWisp doesn't reproduce.
		slug: "systemd-exec-prefix", blocking: false, unsafeLive: false,
	},
	NoteSystemdType: {
		// RunWisp doesn't track readiness or a forked main PID: the process would
		// count as up too early, or the wrong PID be supervised.
		slug: "systemd-type-unsupported", blocking: true, unsafeLive: true,
	},
	NoteSystemdTemplate: {
		// Unfilled %i / %I / %n specifiers: no instance would run this command.
		slug: "systemd-template", blocking: true, unsafeLive: true,
	},
	NoteSystemdSandbox: {
		// Without the sandboxing the process has more access than the unit gave it.
		slug: "systemd-sandbox-dropped", blocking: true, unsafeLive: true,
	},
	NoteSystemdSocketActivation: {
		// RunWisp has no socket activation, so the service gets no socket.
		slug: "systemd-socket-activation", blocking: true, unsafeLive: true,
	},
	NoteSystemdRestartBehavior: {
		// The nearest restart policy was imported.
		slug: "systemd-restart-behavior", blocking: false, unsafeLive: false,
	},
	NoteSystemdOneshot: {slug: "systemd-oneshot", blocking: false, unsafeLive: false},
	NoteSystemdEnvFileMulti: {
		// RunWisp takes one env_file; the others were dropped.
		slug: "systemd-env-file-multi", blocking: false, unsafeLive: false,
	},
	NoteSystemdEnvFileMissing: {
		// RunWisp's env_file must exist, so a missing optional one was left out.
		slug: "systemd-env-file-missing", blocking: false, unsafeLive: false,
	},
	NoteSystemdTimerNoService: {
		slug: "systemd-timer-no-service", blocking: true, unsafeLive: true,
	},
	NoteSystemdTimerMultiCalendar: {
		// Fires less often than the timer did, but runs the right command.
		slug: "systemd-timer-multi-calendar", blocking: true, unsafeLive: false,
	},
	NoteSystemdTimerApprox: {
		slug: "systemd-timer-approx", blocking: false, unsafeLive: false,
	},
	NoteSystemdStartedByTimer: {
		// Imported alone it runs at boot instead of on the timer's schedule.
		slug: "systemd-started-by-timer", blocking: true, unsafeLive: false,
	},
	NoteSystemdDropIns: {
		slug: "systemd-drop-ins", blocking: false, unsafeLive: false,
	},
	NotePM2Instances: {
		// Copies that shared a port in cluster mode fail to bind it here.
		slug: "pm2-instances", blocking: true, unsafeLive: true,
	},
	NotePM2Ready:    {slug: "pm2-ready", blocking: false, unsafeLive: false},
	NotePM2ShellEnv: {slug: "pm2-shell-env", blocking: false, unsafeLive: false},
}

// Note is one observation about the conversion. A note about a job lives on its
// Item, one about the file on the Result.
type Note struct {
	Kind    NoteKind
	Message string
}

// Blocking reports whether this note needs a human. See NoteKind.info.
func (n Note) Blocking() bool { _, blocking, _ := n.Kind.info(); return blocking }

// UnsafeLive reports whether the job must not run as imported. See NoteKind.info.
func (n Note) UnsafeLive() bool { _, _, unsafe := n.Kind.info(); return unsafe }

// ItemStatus is the mark one source job earned. It is derived, never stored.
type ItemStatus int

const (
	StatusClean   ItemStatus = iota // mapped with nothing lost
	StatusChanged                   // imported, but not identically
	StatusBlocked                   // carries an unresolved # TODO, or didn't import
	StatusSkipped                   // recognized and deliberately not imported
)

// Item is one row of the report, one per job in the source, including jobs that
// weren't imported and lines that couldn't be read.
type Item struct {
	// Source is what the source file called this job, or the raw line when it
	// wouldn't parse.
	Source string
	// Name, Kind and Schedule are empty when nothing was emitted.
	Name string
	Kind model.TaskKind
	// Schedule is a cron expression, "@reboot", or "service".
	Schedule string
	// Run may be multi-line; the CLI wraps and truncates it.
	Run   string
	Notes []Note
	// Line is the 1-based source line, or 0 when the source isn't line-oriented.
	Line int
}

// LiveEligible reports whether include_cron may schedule this job as imported: it
// must have emitted TOML and carry no UnsafeLive note.
func (i Item) LiveEligible() bool {
	return i.Name != "" && !slices.ContainsFunc(i.Notes, Note.UnsafeLive)
}

// Status is computed on every call. A stored one would default to StatusClean, the
// safest-looking mark.
func (i Item) Status() ItemStatus { return deriveStatus(i) }

// NoopHere returns why this job was left out for doing nothing on this host (see
// noopGuard), or "".
func (i Item) NoopHere() string {
	for _, n := range i.Notes {
		if n.Kind == NoteNoopHere {
			return n.Message
		}
	}
	return ""
}

// SkipReason is why a skipped row was skipped, or "" for any other status.
func (i Item) SkipReason() string {
	if i.Status() != StatusSkipped {
		return ""
	}
	if len(i.Notes) > 0 {
		return i.Notes[0].Message
	}
	return "not imported"
}

// deriveStatus decides a row's mark. Blocking outranks skipped: an [eventlistener]
// emits nothing, but the operator has to reimplement it.
func deriveStatus(it Item) ItemStatus {
	switch {
	case slices.ContainsFunc(it.Notes, Note.Blocking):
		return StatusBlocked
	case it.Name == "":
		return StatusSkipped
	case len(it.Notes) > 0:
		return StatusChanged
	default:
		return StatusClean
	}
}

// Items returns a copy of the report rows, in source order.
func (r *Result) Items() []Item {
	return slices.Clone(r.items)
}

// Notes returns the notes about the source file itself. Per-job notes live on
// their Item.
func (r *Result) Notes() []Note { return r.notes }

// Tally counts the report. Clean, Changed, Blocked and Skipped add up to the row
// count; Tasks and Services count only the rows that emitted something.
type Tally struct {
	Tasks, Services                  int
	Clean, Changed, Blocked, Skipped int
}

func (r *Result) Tally() Tally {
	var t Tally
	for _, it := range r.Items() {
		switch it.Status() {
		case StatusClean:
			t.Clean++
		case StatusChanged:
			t.Changed++
		case StatusBlocked:
			t.Blocked++
		case StatusSkipped:
			t.Skipped++
		}
		switch it.Kind {
		case model.KindService:
			t.Services++
		case model.KindTask:
			t.Tasks++
		}
	}
	return t
}

// The parsers record only through the methods below, so every job gets a row.

// itemRef points at an open row. A row is opened before anything about the job can
// go wrong, so an unreadable job is still reported.
type itemRef struct {
	res *Result
	i   int
}

func (r *Result) addItemAt(source string, line int) itemRef {
	r.items = append(r.items, Item{Source: source, Line: line})
	return itemRef{res: r, i: len(r.items) - 1}
}

// emit records what this job became and its TOML in one call. It is the only way
// to add a block, so no table appears without a report row.
func (ir itemRef) emit(name string, kind model.TaskKind, schedule, run string, blocks ...block) {
	it := &ir.res.items[ir.i]
	it.Name, it.Kind, it.Schedule, it.Run = name, kind, schedule, run
	// The row index lets tomlFor render a subset without guessing ownership from
	// table names, which would get a `[tasks.x.env]` child wrong.
	for _, b := range blocks {
		b.item = ir.i
		ir.res.blocks = append(ir.res.blocks, b)
	}
}

func (ir itemRef) note(kind NoteKind, msg string) {
	it := &ir.res.items[ir.i]
	it.Notes = append(it.Notes, Note{Kind: kind, Message: msg})
}

// noteOnce records a note unless the job already has one of that kind: several
// supervisord keys share one explanation.
func (ir itemRef) noteOnce(kind NoteKind, msg string) {
	it := &ir.res.items[ir.i]
	for _, n := range it.Notes {
		if n.Kind == kind {
			return
		}
	}
	it.Notes = append(it.Notes, Note{Kind: kind, Message: msg})
}

// fileNote records a note about the source file rather than about one job.
func (r *Result) fileNote(kind NoteKind, msg string) {
	r.notes = append(r.notes, Note{Kind: kind, Message: msg})
}
