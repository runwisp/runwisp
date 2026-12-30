// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package dashboard

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

var t0 = time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

func at(min int) *time.Time {
	t := t0.Add(time.Duration(min) * time.Minute)
	return &t
}

func names(tasks []TaskOverview) []string {
	out := make([]string, len(tasks))
	for i, t := range tasks {
		out[i] = t.Task.Name
	}
	return out
}

func ids(runs []model.Run) []string {
	out := make([]string, len(runs))
	for i, r := range runs {
		out[i] = r.ID
	}
	return out
}

// Mirrors the web's buildTaskOverviews precedence (overview.test.ts).
func TestBuild_StatePrecedence(t *testing.T) {
	running := model.Run{ID: "r", TaskName: "x", Status: model.PhaseRunning, StartedAt: at(0)}
	failed := model.Run{ID: "f", TaskName: "x", Status: model.PhaseEnded, IsFailure: true, StartedAt: at(-5)}
	ok := model.Run{ID: "o", TaskName: "x", Status: model.PhaseEnded, StartedAt: at(-5)}
	cron := model.Task{Name: "x", Cron: "0 3 * * *"}
	for _, tt := range []struct {
		name string
		task model.Task
		in   Inputs
		want State
	}{
		{"no runs, no schedule", model.Task{Name: "x"}, Inputs{}, StateIdle},
		{"active run", cron, Inputs{Running: []model.Run{running}}, StateRunning},
		{"running wins over a failed last run", cron, Inputs{Running: []model.Run{running}, LastRuns: map[string]model.Run{"x": failed}}, StateRunning},
		{"failed last run", cron, Inputs{LastRuns: map[string]model.Run{"x": failed}}, StateAttention},
		{"attention wins over paused", cron, Inputs{LastRuns: map[string]model.Run{"x": failed}, Paused: map[string]time.Time{"x": t0}}, StateAttention},
		{"stopped service", model.Task{Name: "x", Kind: model.KindService}, Inputs{Stopped: map[string]bool{"x": true}}, StateStopped},
		{"paused cron, next run dropped", cron, Inputs{Paused: map[string]time.Time{"x": t0}, NextRuns: map[string]time.Time{"x": t0}}, StatePaused},
		{"next run", cron, Inputs{LastRuns: map[string]model.Run{"x": ok}, NextRuns: map[string]time.Time{"x": t0}}, StateScheduled},
		{"manual only", model.Task{Name: "x", ManualTrigger: true}, Inputs{}, StateManual},
		{"service with manual_trigger is not API-only", model.Task{Name: "x", Kind: model.KindService, ManualTrigger: true}, Inputs{}, StateIdle},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.in.Tasks = []model.Task{tt.task}
			got := Build(tt.in)
			assert.Equal(t, tt.want, got[0].State)
		})
	}
}

// A task whose last ended run failed stays in Attention while its next run
// goes (and shows in Running too), unless it is a service running again.
func TestBuild_FailingWhileRunning(t *testing.T) {
	running := model.Run{ID: "02", TaskName: "x", Status: model.PhaseRunning, StartedAt: at(0)}
	failed := model.Run{ID: "01", TaskName: "x", Status: model.PhaseEnded, IsFailure: true, StartedAt: at(-5)}
	in := Inputs{Running: []model.Run{running}, LastRuns: map[string]model.Run{"x": running}, LastEnded: map[string]model.Run{"x": failed}}

	in.Tasks = []model.Task{{Name: "x", Cron: "* * * * *"}}
	o := Build(in)[0]
	assert.Equal(t, StateRunning, o.State)
	if assert.NotNil(t, o.Attention) {
		assert.Equal(t, "01", o.Attention.ID)
	}
	assert.True(t, o.matches(FilterAttention))
	assert.True(t, o.matches(FilterRunning))

	in.Tasks = []model.Task{{Name: "x", Kind: model.KindService}}
	assert.Nil(t, Build(in)[0].Attention, "a service running again has recovered")

	// A live event ended the run after the poll: the newer outcome wins.
	ok := running
	ok.Status = model.PhaseEnded
	in = Inputs{Tasks: []model.Task{{Name: "x"}}, LastRuns: map[string]model.Run{"x": ok}, LastEnded: map[string]model.Run{"x": failed}}
	assert.Nil(t, Build(in)[0].Attention)
}

func TestBuild_ServiceWithInstancesDown(t *testing.T) {
	running := model.Run{ID: "02", TaskName: "x", Status: model.PhaseRunning, StartedAt: at(0)}
	failed := model.Run{ID: "01", TaskName: "x", Status: model.PhaseEnded, IsFailure: true, StartedAt: at(-5)}
	stopped := model.Run{ID: "01", TaskName: "x", Status: model.PhaseEnded, StartedAt: at(-5)}
	up := model.ServiceInstanceStatus{State: model.ServiceInstanceRunning}
	fatal := model.ServiceInstanceStatus{State: model.ServiceInstanceFatal, StartFails: 6}
	for _, tt := range []struct {
		name  string
		last  model.Run
		slots []model.ServiceInstanceStatus
		want  State
		label string
	}{
		{"1 of 4 up", failed, []model.ServiceInstanceStatus{up, fatal, fatal, fatal}, StateAttention, "1 of 4 up"},
		{"one exited for good, no failure", stopped, []model.ServiceInstanceStatus{up, {State: model.ServiceInstanceStopped}}, StateAttention, "1 of 2 up"},
		{"crashed, waiting for its restart", failed, []model.ServiceInstanceStatus{up, {State: model.ServiceInstanceRestarting, RestartCount: 1}}, StateAttention, "1 of 2 up"},
		{"starting", failed, []model.ServiceInstanceStatus{up, {State: model.ServiceInstanceRestarting}}, StateRunning, ""},
		{"restarted by an operator", stopped, []model.ServiceInstanceStatus{up, {State: model.ServiceInstanceRestarting, RestartCount: 1}}, StateRunning, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ov := Build(Inputs{
				Tasks:     []model.Task{{Name: "x", Kind: model.KindService}},
				Running:   []model.Run{running},
				LastRuns:  map[string]model.Run{"x": running},
				LastEnded: map[string]model.Run{"x": tt.last},
				Services: map[string]model.ServiceStatus{"x": {
					State: model.ServiceDegraded, DesiredInstances: len(tt.slots), RunningInstances: 1, Instances: tt.slots,
				}},
			})
			assert.Equal(t, tt.want, ov[0].State)
			assert.Equal(t, tt.label, ov[0].DownLabel)
			_, attention, _ := Health(ov)
			assert.Equal(t, tt.want == StateAttention, attention == 1)
			assert.Equal(t, attention, Count(ov)[FilterAttention])
		})
	}
}

func TestBuild_NewestRunningRunWins(t *testing.T) {
	older := model.Run{ID: "a", TaskName: "x", Status: model.PhaseRunning, StartedAt: at(-10)}
	newer := model.Run{ID: "b", TaskName: "x", Status: model.PhaseRunning, StartedAt: at(-1)}
	got := Build(Inputs{Tasks: []model.Task{{Name: "x"}}, Running: []model.Run{newer, older}})
	assert.Equal(t, "b", got[0].LastRun.ID)
}

func overviewFixture() []TaskOverview {
	return Build(Inputs{
		Tasks: []model.Task{
			{Name: "backup", Cron: "0 3 * * *", Group: "Ops"},
			{Name: "api-hook", ManualTrigger: true},
			{Name: "worker", Kind: model.KindService},
			{Name: "Report", Cron: "*/5 * * * *", Description: "weekly numbers"},
		},
		LastRuns: map[string]model.Run{
			"backup": {ID: "b1", TaskName: "backup", Status: model.PhaseEnded, IsFailure: true, StartedAt: at(-30)},
			"Report": {ID: "r1", TaskName: "Report", Status: model.PhaseEnded, StartedAt: at(-2)},
		},
		Running:  []model.Run{{ID: "w1", TaskName: "worker", Status: model.PhaseRunning, StartedAt: at(-60)}},
		NextRuns: map[string]time.Time{"backup": *at(600), "Report": *at(3)},
	})
}

func TestCount(t *testing.T) {
	assert.Equal(t, Counts{FilterAll: 4, FilterAttention: 1, FilterRunning: 1, FilterScheduled: 2, FilterManual: 1}, Count(overviewFixture()))
	assert.Equal(t, Counts{}, Count(nil))
}

func TestSelect_FiltersAndQuery(t *testing.T) {
	ov := overviewFixture()
	assert.Equal(t, []string{"worker"}, names(Select(ov, "", FilterRunning, SortName)))
	assert.Equal(t, []string{"backup"}, names(Select(ov, "", FilterAttention, SortName)))
	assert.Equal(t, []string{"api-hook"}, names(Select(ov, "", FilterManual, SortName)))
	assert.Equal(t, []string{"Report", "backup"}, names(Select(ov, "", FilterScheduled, SortNextRun)))
	// Name, description and group all match, case-insensitively.
	assert.Equal(t, []string{"Report"}, names(Select(ov, "  WEEKLY ", FilterAll, SortName)))
	assert.Equal(t, []string{"backup"}, names(Select(ov, "ops", FilterAll, SortName)))
	assert.Empty(t, Select(ov, "nope", FilterAll, SortName))
}

func TestSelect_Sorts(t *testing.T) {
	ov := overviewFixture()
	// Attention first, then running, then by last activity.
	assert.Equal(t, []string{"backup", "worker", "Report", "api-hook"}, names(Select(ov, "", FilterAll, SortPriority)))
	assert.Equal(t, []string{"Report", "backup", "worker", "api-hook"}, names(Select(ov, "", FilterAll, SortLastActivity)))
	// Tasks without a next run go last, by last activity.
	assert.Equal(t, []string{"Report", "backup", "worker", "api-hook"}, names(Select(ov, "", FilterAll, SortNextRun)))
	assert.Equal(t, []string{"Report", "api-hook", "backup", "worker"}, names(Select(ov, "", FilterAll, SortName)))
}

func TestGroups(t *testing.T) {
	ov := overviewFixture()
	assert.Equal(t, []string{"Ops", "Tasks"}, Groups(ov))
	assert.Equal(t, []string{"backup"}, names(InGroup(ov, "Ops")))
	assert.Len(t, InGroup(ov, "Tasks"), 3)
	assert.Len(t, InGroup(ov, ""), 4)
}

func TestSortRunsByStartDesc(t *testing.T) {
	runs := []model.Run{
		{ID: "a", StartedAt: at(1)},
		{ID: "b", CreatedAt: *at(5)}, // never started: by creation
		{ID: "c", StartedAt: at(3)},
	}
	assert.Equal(t, []string{"b", "c", "a"}, ids(SortRunsByStartDesc(runs)))
	assert.Equal(t, []string{"a", "b", "c"}, ids(runs), "input untouched")
}

// Mirrors overview-runs.test.ts.
func TestMergeRuns(t *testing.T) {
	run := func(id string, phase model.RunPhase, created int) model.Run {
		return model.Run{ID: id, Status: phase, CreatedAt: *at(created)}
	}
	t.Run("a stale snapshot does not regress a run", func(t *testing.T) {
		got := MergeRuns([]model.Run{run("r1", model.PhaseEnded, 0)}, []model.Run{run("r1", model.PhaseRunning, 0)}, 16, nil)
		assert.Equal(t, model.PhaseEnded, got[0].Status)
	})
	t.Run("pending never undoes running", func(t *testing.T) {
		got := MergeRuns([]model.Run{run("a", model.PhaseRunning, 0)}, []model.Run{run("a", model.PhasePending, 0)}, 16, nil)
		assert.Equal(t, model.PhaseRunning, got[0].Status)
	})
	t.Run("advances in place", func(t *testing.T) {
		got := MergeRuns([]model.Run{run("a", model.PhaseRunning, 0)}, []model.Run{run("a", model.PhaseEnded, 0)}, 16, nil)
		assert.Len(t, got, 1)
		assert.Equal(t, model.PhaseEnded, got[0].Status)
	})
	t.Run("newest first, capped", func(t *testing.T) {
		snap := []model.Run{run("a", model.PhaseEnded, 0), run("c", model.PhaseEnded, 2), run("b", model.PhaseEnded, 1)}
		assert.Equal(t, []string{"c", "b", "a"}, ids(MergeRuns(nil, snap, 16, nil)))
		assert.Equal(t, []string{"c", "b"}, ids(MergeRuns(nil, snap, 2, nil)))
	})
	t.Run("keep drops a finished run's stale running copy", func(t *testing.T) {
		assert.Empty(t, MergeRuns([]model.Run{run("r1", model.PhaseEnded, 0)}, []model.Run{run("r1", model.PhaseRunning, 0)}, 8, IsRunning))
		assert.Len(t, MergeRuns(nil, []model.Run{run("r1", model.PhaseRunning, 0)}, 8, IsRunning), 1)
	})
	t.Run("input untouched", func(t *testing.T) {
		live := []model.Run{run("a", model.PhaseEnded, 0), run("b", model.PhaseEnded, 1)}
		MergeRuns(live, nil, 16, nil)
		assert.Equal(t, []string{"a", "b"}, ids(live))
	})
}

// An agent that waits for an answer puts its task on top; a reply to a chat is
// no run of the task otherwise.
func TestBuild_WaitingAgentNeedsAttention(t *testing.T) {
	in := Inputs{
		Tasks: []model.Task{{Name: "asks"}, {Name: "talks"}},
		Running: []model.Run{
			{ID: "01", TaskName: "asks", Status: model.PhaseRunning, StartedAt: at(-5), WaitingSince: at(-1)},
			{ID: "02", TaskName: "talks", Status: model.PhaseRunning, StartedAt: at(-5), Message: new("why?")},
		},
	}
	got := Build(in)
	assert.Equal(t, StateAttention, got[0].State)
	if assert.NotNil(t, got[0].Attention) {
		assert.Equal(t, "01", got[0].Attention.ID)
	}
	assert.Equal(t, StateIdle, got[1].State)
}
