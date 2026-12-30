// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package dashboard renders the TUI's Home page, the Web UI's overview in terminal
// cells. The task and activity logic mirrors the web's overview.ts and
// overview-activity.ts, so both agree on what needs attention.
package dashboard

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// State is a task's overview state, in priority sort order.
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

type Filter int

const (
	FilterAll Filter = iota
	FilterAttention
	FilterRunning
	FilterScheduled
	FilterManual
)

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

// schedulingOwned tabs only make sense while the local scheduler computes next-run
// times, not when a station owns scheduling.
func (f Filter) schedulingOwned() bool {
	return f == FilterScheduled || f == FilterManual
}

type SortKey int

const (
	SortPriority SortKey = iota
	SortLastActivity
	SortNextRun
	SortName
)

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

type TaskOverview struct {
	Task    *model.Task
	LastRun *model.Run // the running run, else the newest that started or failed
	// Attention is the run that needs attention: one whose agent waits for an answer,
	// else the last ended run when it failed. A failure counts even while a new run is
	// going, unless it is a service that is running again with no instance down. A
	// service can need attention without such a run: ask needsAttention.
	Attention *model.Run
	// DownLabel says how much of a service with instances down is up: "1 of 4 up",
	// or "down" when it has one. Empty when none is down.
	DownLabel string
	State     State
	NextRun   *time.Time
	Paused    bool
	Stopped   bool
	// APIOnly: manual_trigger without a cron, only ever run on demand.
	APIOnly bool
}

type Inputs struct {
	Tasks     []model.Task
	LastRuns  map[string]model.Run
	Running   []model.Run
	LastEnded map[string]model.Run
	NextRuns  map[string]time.Time
	Paused    map[string]time.Time
	Stopped   map[string]bool
	Services  map[string]model.ServiceStatus
}

// Build classifies tasks in the web overview's precedence: a waiting agent, a
// service with instances down, running, a failed last run, a stopped service, a
// paused schedule, a next run, manual only.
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
		if t.Kind.IsService() {
			o.applyService(in.Services[t.Name])
		}
		if run, ok := waiting[t.Name]; ok {
			o.State, o.Attention = StateAttention, &run
		}
		out = append(out, o)
	}
	return out
}

func (o *TaskOverview) applyService(svc model.ServiceStatus) {
	switch {
	case hasDownInstance(svc, o.Attention != nil):
		o.State, o.DownLabel = StateAttention, "down"
		if svc.DesiredInstances > 1 {
			o.DownLabel = fmt.Sprintf("%d of %d up", svc.RunningInstances, svc.DesiredInstances)
		}
	case o.State == StateRunning:
		o.Attention = nil // a service that is running again has recovered
	}
}

// hasDownInstance reports whether an instance is down after a failure or for good.
// The daemon also calls a service degraded while instances start for the first
// time or after an operator's restart, which is no reason for alarm.
func hasDownInstance(svc model.ServiceStatus, lastRunFailed bool) bool {
	if svc.State != model.ServiceDegraded && svc.State != model.ServiceFatal {
		return false
	}
	return slices.ContainsFunc(svc.Instances, func(i model.ServiceInstanceStatus) bool {
		switch i.State {
		case model.ServiceInstanceFatal, model.ServiceInstanceStopped:
			return true
		case model.ServiceInstanceRestarting:
			return i.StartFails > 0 || (i.RestartCount > 0 && lastRunFailed)
		}
		return false
	})
}

func (o TaskOverview) needsAttention() bool {
	return o.Attention != nil || o.State == StateAttention
}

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

// lastFailure is the newer of the two runs when it failed. last is the task's
// newest run, which a live event may have ended after the poll that gave ended.
func lastFailure(last *model.Run, ended model.Run) *model.Run {
	if last != nil && last.Status == model.PhaseEnded && last.ID > ended.ID {
		ended = *last
	}
	if ended.ID == "" || !ended.IsFailure {
		return nil
	}
	return &ended
}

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
		return o.needsAttention()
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

type Counts map[Filter]int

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

func TaskGroup(t *model.Task) string {
	if t.Group == "" {
		return "Tasks"
	}
	return t.Group
}

func Groups(tasks []TaskOverview) []string {
	var out []string
	for _, t := range tasks {
		if g := TaskGroup(t.Task); !slices.Contains(out, g) {
			out = append(out, g)
		}
	}
	return out
}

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

// Select matches query against name, group, description and cron.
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
	return func(a, b TaskOverview) int {
		byName := cmp.Compare(a.Task.Name, b.Task.Name)
		byNext := compareOptional(a.NextRun, b.NextRun, 1)
		byLast := compareOptional(lastActivity(a), lastActivity(b), -1)
		switch by {
		case SortName:
			return byName
		case SortNextRun:
			return cmp.Or(byNext, byLast, byName)
		case SortLastActivity:
			return cmp.Or(byLast, byNext, byName)
		}
		return cmp.Or(cmp.Compare(a.State, b.State), byLast, byNext, byName)
	}
}

func lastActivity(o TaskOverview) *time.Time {
	if o.LastRun == nil {
		return nil
	}
	t := startTime(*o.LastRun)
	return &t
}

// compareOptional orders times by dir (1 ascending, -1 descending), nil last.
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

func startTime(r model.Run) time.Time {
	if r.StartedAt != nil {
		return *r.StartedAt
	}
	return r.CreatedAt
}

func SortRunsByStartDesc(runs []model.Run) []model.Run {
	out := slices.Clone(runs)
	slices.SortStableFunc(out, func(a, b model.Run) int { return startTime(b).Compare(startTime(a)) })
	return out
}
