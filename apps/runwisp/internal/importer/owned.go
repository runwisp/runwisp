// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package importer

import (
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// Owned are the entries a live config defines outside the staging file, keyed by
// name. Without it, re-importing a crontab after a `promote` would emit a task the
// config already defines and fail the load.
type Owned map[string]OwnedEntry

type OwnedEntry struct {
	Kind model.TaskKind
	// Run is empty for a compose-backed task, which then never matches an
	// imported command and forces a rename.
	Run string
	// User is empty for the daemon's own account. The same command in two users'
	// crontabs is two jobs.
	User string
	// Schedule is set only for an entry read live from a crontab: its cron
	// expression, or "@reboot". The same command on another schedule is then
	// another job. An operator's own entry leaves it empty and matches any
	// schedule, as a promoted job may have been retimed.
	Schedule string
}

// OwnedFrom snapshots the config's tasks and services, except staged ones, which
// an import replaces. Cron-sourced tasks are kept: their names are taken, and
// sameEntry skips the job when it is the one being imported.
func OwnedFrom(tasks []model.Task) Owned {
	owned := make(Owned, len(tasks))
	for i := range tasks {
		t := &tasks[i]
		if t.Source == model.SourceStaged {
			continue
		}
		e := OwnedEntry{Kind: t.Kind, Run: t.Run, User: t.RunUser}
		if t.Source == model.SourceCron {
			e.Schedule = cronSchedule(t.Cron, t.RunOnStart)
		}
		owned[t.Name] = e
	}
	return owned
}

// cronSchedule is a job's cron expression, or "@reboot" for a run-on-start job.
func cronSchedule(cron string, runOnStart bool) string {
	if runOnStart && cron == "" {
		return "@reboot"
	}
	return cron
}

// namer gives each imported entry a name that is unique within this import and in
// the live config.
type namer struct {
	res   *Result
	dd    *deduper
	owned Owned
	// suffix is appended to a name something else owns, so the result depends on
	// the job's source and not on read order. Empty for a single-source import.
	suffix string
}

// newNamer reserves every owned name.
func newNamer(res *Result, owned Owned, suffix string) *namer {
	n := &namer{res: res, dd: newDeduper(), owned: owned, suffix: suffix}
	for name := range owned {
		n.dd.reserve(name)
	}
	return n
}

// unique numbers a repeat inside this source (-2, -3). A name owned outside it
// first gets the source's suffix.
func (n *namer) unique(base string) string {
	if _, elsewhere := n.owned[base]; elsewhere && n.suffix != "" {
		base += "-" + n.suffix
	}
	return n.dd.unique(base)
}

// resolve opens the job's report row and picks its name. source is what the source
// file called the job, base that name sanitized, and line the 1-based source line,
// or 0. skip is true when the live config already owns this very job.
//
// The row is opened before the skip return, so a skipped job is still reported.
//
// legacy are the names and identities older releases gave the job. A task imported
// under one is this job too, so it skips rather than running twice.
func (n *namer) resolve(source, base string, id OwnedEntry, line int, legacy ...namedEntry) (ref itemRef, name string, skip bool) {
	ref = n.res.addItemAt(source, line)
	existing, reserved := n.owned[base]
	if reserved && sameEntry(existing, id) || n.ownsAny(legacy) {
		ref.note(NoteAlreadyDefined, "already defined in runwisp.toml with the same command")
		return ref, "", true
	}
	name = n.unique(base)
	switch {
	case name == base:
	case reserved:
		ref.note(NoteRenamedOwned,
			"runwisp.toml already defines \""+base+"\" as a different job — imported this one as \""+name+"\".")
	default:
		ref.note(NoteRenamedCollision,
			"another job in this import already took the name \""+base+"\" — imported this one as \""+name+"\".")
	}
	return ref, name, false
}

type namedEntry struct {
	name string
	id   OwnedEntry
}

func (n *namer) ownsAny(entries []namedEntry) bool {
	for _, e := range entries {
		if existing, ok := n.owned[e.name]; ok && sameEntry(existing, e.id) {
			return true
		}
	}
	return false
}

// sameEntry reports whether an imported entry is the job the live config already
// owns: same kind, command and user, and the same schedule when the owned entry
// has one. An empty command never matches.
//
// A false match would silently drop a job, so every doubt resolves to a rename.
func sameEntry(existing, incoming OwnedEntry) bool {
	command := strings.TrimSpace(incoming.Run)
	return command != "" &&
		existing.Kind == incoming.Kind &&
		strings.TrimSpace(existing.Run) == command &&
		strings.TrimSpace(existing.User) == strings.TrimSpace(incoming.User) &&
		(existing.Schedule == "" || existing.Schedule == incoming.Schedule)
}
