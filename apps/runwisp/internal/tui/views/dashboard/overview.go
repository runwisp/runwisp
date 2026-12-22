// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package dashboard renders the TUI's Home page: the overview the Web UI
// shows (apps/ui/src/lib/components/dashboard/OverviewPage.svelte), laid out
// in terminal cells, without its Recent activity (Runs is one row down the
// sidebar). The pure task and activity logic mirrors the web's overview.ts
// and overview-activity.ts so both surfaces agree on what needs attention.
package dashboard

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// State is a task's overview state. The order is the priority sort order.
type State int

const (
	StateAttention State = iota
	StateRunning
	StateStopped
	StatePaused
	StateScheduled
	StateManual
	StateIdle
)

// Filter is a task-list tab.
type Filter int

const (
	FilterAll Filter = iota
	FilterAttention
	FilterRunning
	FilterScheduled
	FilterManual
)

// Filters lists the tabs in display order.
var Filters = []Filter{FilterAll, FilterAttention, FilterRunning, FilterScheduled, FilterManual}

func (f Filter) String() string {
	switch f {
	case FilterAttention:
		return "Attention"
	case FilterRunning:
		return "Running"
	case FilterScheduled:
		return "Scheduled"
	case FilterManual:
		return "Manual"
	}
	return "All"
}

// schedulingOwned reports whether the tab only makes sense while the local
// scheduler computes next-run times (not when a station owns scheduling).
func (f Filter) schedulingOwned() bool {
	return f == FilterScheduled || f == FilterManual
}

// SortKey orders the task list.
type SortKey int

const (
	SortPriority SortKey = iota
	SortLastActivity
	SortNextRun
	SortName
)

// SortKeys lists the sort options in cycle order.
var SortKeys = []SortKey{SortPriority, SortLastActivity, SortNextRun, SortName}

func (s SortKey) String() string {
	switch s {
	case SortLastActivity:
		return "last activity"
	case SortNextRun:
		return "next run"
	case SortName:
		return "name"
	}
	return "priority first"
}

// TaskOverview is one task as the overview sees it.
type TaskOverview struct {
	Task    *model.Task
	LastRun *model.Run // the running run, else the newest that started or failed
	// Attention is the run that makes the task need attention: one whose agent
	// waits for an answer, else the last ended run when it failed. A failure
	// counts even while a new run is going, unless it is a service that is
	// running again.
	Attention *model.Run
	State     State
	NextRun   *time.Time
	Paused    bool
	Stopped   bool
	// APIOnly: a task with manual_trigger and no cron, only ever run on demand.
	APIOnly bool
}

// Inputs is what Build reads: the task definitions and the live state the
// model keeps for them.
type Inputs struct {
	Tasks    []model.Task
	LastRuns map[string]model.Run
	Running  []model.Run
	// LastEnded is each task's newest ended run.
	LastEnded map[string]model.Run
	NextRuns  map[string]time.Time
	Paused    map[string]time.Time
	Stopped   map[string]bool
}

// Build classifies every task, in the web overview's precedence: an agent that
// waits for an answer, running, then a failed last run, then a stopped service,
// a paused schedule, a next run, manual only. A failed last ended run marks a
// task as failing on its own, so it stays in Needs attention while its next run
// goes.
func Build(in Inputs) []TaskOverview {
	// Talking about a run is not a run of the task: it neither fails nor fixes it.
	running := latestByTask(in.Running, func(r model.Run) bool { return r.Message == nil })
	waiting := latestByTask(in.Running, func(r model.Run) bool { return r.WaitingSince != nil })
	out := make([]TaskOverview, 0, len(in.Tasks))
	for i := range in.Tasks {
		t := &in.Tasks[i]
		o := TaskOverview{Task: t, Stopped: t.Kind.IsService() && in.Stopped[t.Name]}
		_, o.Paused = in.Paused[t.Name]
		if run, ok := running[t.Name]; ok {
			o.LastRun = &run
		} else if run, ok := in.LastRuns[t.Name]; ok {
			o.LastRun = &run
		}
		if next, ok := in.NextRuns[t.Name]; ok && !o.Paused {
			o.NextRun = &next
		}
		// A service is never API-triggered: its manual_trigger gates stop/start.
		o.APIOnly = !t.Kind.IsService() && t.ManualTrigger && strings.TrimSpace(t.Cron) == ""
		o.Attention = lastFailure(o.LastRun, in.LastEnded[t.Name])
		o.State = o.state()
		if o.State == StateRunning && t.Kind.IsService() {
			o.Attention = nil // a service that is running again has recovered
		}
		if run, ok := waiting[t.Name]; ok {
			o.State, o.Attention = StateAttention, &run
		}
		out = append(out, o)
	}
	return out
}

// state is the task's state as its other fields have it, the first that holds.
func (o TaskOverview) state() State {
	switch {
	case o.LastRun != nil && o.LastRun.Status == model.PhaseRunning:
		return StateRunning
	case o.Attention != nil:
		return StateAttention
	case o.Stopped:
		return StateStopped
	case o.Paused:
		return StatePaused
	case o.NextRun != nil:
		return StateScheduled
	case o.APIOnly:
		return StateManual
	default:
		return StateIdle
	}
}

// lastFailure is the newer of the two ended runs when it failed: last is the
// task's newest run (which a live event may have ended after the poll that
// gave ended), ended the newest ended one.
func lastFailure(last *model.Run, ended model.Run) *model.Run {
	if last != nil && last.Status == model.PhaseEnded && last.ID > ended.ID {
		ended = *last
	}
	if ended.ID == "" || !ended.IsFailure {
		return nil
	}
	return &ended
}

// latestByTask keeps each task's newest run by start time, of those that count.
func latestByTask(runs []model.Run, counts func(model.Run) bool) map[string]model.Run {
	out := make(map[string]model.Run, len(runs))
	for _, r := range runs {
		if !counts(r) {
			continue
		}
		if prev, ok := out[r.TaskName]; !ok || startTime(r).After(startTime(prev)) {
			out[r.TaskName] = r
		}
	}
	return out
}

func (o TaskOverview) matches(f Filter) bool {
	switch f {
	case FilterAll:
		return true
	case FilterScheduled:
		return o.NextRun != nil
	case FilterManual:
		return o.APIOnly && o.NextRun == nil
	case FilterAttention:
		return o.Attention != nil
	case FilterRunning:
		return o.State == StateRunning
	}
	return false
}

func (o TaskOverview) matchesQuery(q string) bool {
	for _, v := range []string{o.Task.Name, o.Task.Group, o.Task.Description, o.Task.Cron} {
		if strings.Contains(strings.ToLower(v), q) {
			return true
		}
	}
	return false
}

// Counts is how many tasks each tab holds.
type Counts map[Filter]int

// Count tallies every tab.
func Count(tasks []TaskOverview) Counts {
	c := Counts{}
	for _, f := range Filters {
		for _, t := range tasks {
			if t.matches(f) {
				c[f]++
			}
		}
	}
	return c
}

// TaskGroup is the group a task's sidebar section and filter use: its
// `group`, else "Tasks" (as the web's taskGroup).
func TaskGroup(t *model.Task) string {
	if t.Group == "" {
		return "Tasks"
	}
	return t.Group
}

// Groups lists the task groups in config order.
func Groups(tasks []TaskOverview) []string {
	var out []string
	for _, t := range tasks {
		if g := TaskGroup(t.Task); !slices.Contains(out, g) {
			out = append(out, g)
		}
	}
	return out
}

// InGroup keeps the tasks in group, or all of them when group is "".
func InGroup(tasks []TaskOverview, group string) []TaskOverview {
	if group == "" {
		return tasks
	}
	var out []TaskOverview
	for _, t := range tasks {
		if TaskGroup(t.Task) == group {
			out = append(out, t)
		}
	}
	return out
}

// Select narrows tasks to the tab and query (matched against name, group,
// description and cron) and sorts them.
func Select(tasks []TaskOverview, query string, f Filter, by SortKey) []TaskOverview {
	q := strings.ToLower(strings.TrimSpace(query))
	var out []TaskOverview
	for _, t := range tasks {
		if t.matches(f) && (q == "" || t.matchesQuery(q)) {
			out = append(out, t)
		}
	}
	slices.SortStableFunc(out, comparator(by))
	return out
}

func comparator(by SortKey) func(a, b TaskOverview) int {
	byName := func(a, b TaskOverview) int { return cmp.Compare(a.Task.Name, b.Task.Name) }
	byNext := func(a, b TaskOverview) int { return compareOptional(a.NextRun, b.NextRun, 1) }
	byLast := func(a, b TaskOverview) int {
		return compareOptional(lastActivity(a), lastActivity(b), -1)
	}
	byState := func(a, b TaskOverview) int { return cmp.Compare(a.State, b.State) }
	chain := func(cs ...func(a, b TaskOverview) int) func(a, b TaskOverview) int {
		return func(a, b TaskOverview) int {
			for _, c := range cs {
				if r := c(a, b); r != 0 {
					return r
				}
			}
			return 0
		}
	}
	switch by {
	case SortName:
		return byName
	case SortNextRun:
		return chain(byNext, byLast, byName)
	case SortLastActivity:
		return chain(byLast, byNext, byName)
	}
	return chain(byState, byLast, byNext, byName)
}

func lastActivity(o TaskOverview) *time.Time {
	if o.LastRun == nil {
		return nil
	}
	t := startTime(*o.LastRun)
	return &t
}

// compareOptional orders times by dir (1 ascending, -1 descending); nil sorts last.
func compareOptional(a, b *time.Time, dir int) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return 1
	case b == nil:
		return -1
	}
	return a.Compare(*b) * dir
}

// startTime is when the run started, falling back to when it was created.
func startTime(r model.Run) time.Time {
	if r.StartedAt != nil {
		return *r.StartedAt
	}
	return r.CreatedAt
}

// SortRunsByStartDesc returns runs newest-started first.
func SortRunsByStartDesc(runs []model.Run) []model.Run {
	out := slices.Clone(runs)
	slices.SortStableFunc(out, func(a, b model.Run) int { return startTime(b).Compare(startTime(a)) })
	return out
}
