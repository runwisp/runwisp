// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package dashboard

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// fixture is a dashboard with one failing, one running and one healthy task,
// and the task state the model would hand it.
func fixture() (*Dashboard, Data) {
	start, ended := *at(-2), *at(-1)
	fail, ok := model.ReasonFailed, model.ReasonSuccess
	d := New()
	act := &model.RunActivity{Since: ActivityWindowStart(t0)}
	for i := range ActivityHours {
		act.Buckets = append(act.Buckets, model.RunActivityBucket{Succeeded: int64(i % 7), Failed: int64(i % 5 / 4)})
	}
	d.SetActivity(act)
	d.SetStats(&model.SystemStats{CPUUsage: 23, MemUsage: 61, MemUsed: 4e9, MemTotal: 8e9, OS: "linux", Arch: "amd64", Host: "box"})
	backupRun := model.Run{ID: "01A", TaskName: "backup", Status: model.PhaseEnded, EndReason: &fail, IsFailure: true, ExitCode: 2, StartedAt: &start, EndedAt: &ended, CreatedAt: start}
	d.SetRuns(
		[]model.Run{backupRun, {ID: "01B", TaskName: "report", Status: model.PhaseEnded, EndReason: &ok, StartedAt: &start, EndedAt: &ended, CreatedAt: start}},
		[]model.Run{{ID: "01C", TaskName: "worker", Status: model.PhaseRunning, StartedAt: &start, CreatedAt: start, TriggeredBy: model.TriggeredByService}},
		1234,
	)
	return d, Data{
		Tasks:            []model.Task{{Name: "backup", Cron: "0 3 * * *"}, {Name: "report", Cron: "*/5 * * * *"}, {Name: "worker", Kind: model.KindService}},
		LastRuns:         map[string]model.Run{"backup": backupRun},
		NextRuns:         map[string]time.Time{"backup": *at(300), "report": *at(3)},
		SchedulingActive: true,
		Loc:              time.UTC,
	}
}

func keyText(s string) tea.KeyPressMsg {
	if s == "esc" {
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	}
	return tea.KeyPressMsg{Code: []rune(s)[0], Text: s}
}

// render returns every line of the dashboard, scrolled to the top, as plain
// text.
func render(d *Dashboard, data Data, w int) []string {
	d.View(data, "", w, 1000, t0)
	out := make([]string, len(d.lines))
	for i, l := range d.lines {
		out[i] = ansi.Strip(l)
	}
	return out
}

func lineWith(lines []string, s string) int {
	for i, l := range lines {
		if strings.Contains(l, s) {
			return i
		}
	}
	return -1
}

func TestView_EveryLineFillsTheWidth(t *testing.T) {
	for _, w := range []int{60, 80, 100, 120, 200} {
		d, data := fixture()
		out := d.View(data, "", w, 40, t0)
		lines := strings.Split(out, "\n")
		require.Len(t, lines, 40, "w=%d", w)
		for i, l := range lines {
			assert.Equal(t, w, ansi.StringWidth(l), "w=%d line %d: %q", w, i, ansi.Strip(l))
		}
	}
}

func TestView_GridWhenWideStackedWhenNarrow(t *testing.T) {
	d, data := fixture()
	wide := render(d, data, 200)
	assert.Equal(t, lineWith(wide, "Last "), lineWith(wide, "System"), "hero and System side by side")
	assert.Equal(t, lineWith(wide, "Needs attention"), lineWith(wide, "Recent activity"), "triage and Recent activity side by side")

	narrow := render(d, data, 80)
	assert.Less(t, lineWith(narrow, "Last "), lineWith(narrow, "System"))
	assert.Less(t, lineWith(narrow, "Needs attention"), lineWith(narrow, "Running now"))
	assert.Less(t, lineWith(narrow, "Running now"), lineWith(narrow, "Recent activity"))
}

func TestView_Panels(t *testing.T) {
	d, data := fixture()
	out := strings.Join(render(d, data, 120), "\n")
	for _, want := range []string{"backup", "exit 2", "worker", "report", "View all runs", "1.2k total", "Up next", "23%", "linux/amd64"} {
		assert.Contains(t, out, want)
	}
}

func TestView_StationModeHidesSchedulingPanels(t *testing.T) {
	d, data := fixture()
	data.SchedulingActive = false
	data.NextRuns = nil
	out := strings.Join(render(d, data, 120), "\n")
	assert.NotContains(t, out, "Up next")
	assert.NotContains(t, out, "Scheduled")
	assert.NotContains(t, out, "Manual")
}

func TestView_EmptyStates(t *testing.T) {
	out := strings.Join(render(New(), Data{SchedulingActive: true}, 120), "\n")
	for _, want := range []string{"All clear", "Nothing is running", "Nothing scheduled", "No recent activity", "No tasks match"} {
		assert.Contains(t, out, want)
	}
}

func TestView_HighLoad(t *testing.T) {
	d, data := fixture()
	d.ApplySample(model.MetricsSample{CPUUsage: 91, MemUsage: 40}, "")
	assert.Contains(t, strings.Join(render(d, data, 120), "\n"), "High load")
}

func TestObserveRun_MovesARunFromRunningToRecent(t *testing.T) {
	d, data := fixture()
	start := *at(0)
	run := model.Run{ID: "01D", TaskName: "report", Status: model.PhaseRunning, StartedAt: &start, CreatedAt: start}
	d.ObserveRun(run, true)
	assert.Equal(t, []string{"01D", "01C"}, ids(SortRunsByStartDesc(d.running)))

	run.Status = model.PhaseEnded
	d.ObserveRun(run, false)
	assert.Equal(t, []string{"01C"}, ids(d.running))
	assert.Equal(t, "01D", d.recent[0].ID)
	assert.Equal(t, int64(1235), d.total, "a created run counts toward the total")

	d.RemoveRun("01D")
	assert.NotContains(t, ids(d.recent), "01D")
	render(d, data, 120) // still renders after removal
}

func TestNavigation(t *testing.T) {
	d, data := fixture()
	d.View(data, "", 120, 20, t0)
	require.True(t, d.FocusFirst())
	first, _ := d.Current()
	assert.Equal(t, Target{Kind: TargetTask, Task: "backup"}.Kind, first.Kind)
	assert.Equal(t, "backup", first.Task, "the first row is the failing task")

	assert.False(t, d.Move(-1), "can't move above the first row")
	require.True(t, d.Move(1))
	next, _ := d.Current()
	assert.Equal(t, TargetRun, next.Kind)
	assert.Equal(t, "01C", next.RunID)

	d.NextPanel(1)
	cur, _ := d.Current()
	assert.NotEqual(t, next.area, cur.area, "tab leaves the panel")
	d.NextPanel(-1)
	back, _ := d.Current()
	assert.Equal(t, next.area, back.area)

	d.FocusLast()
	last, _ := d.Current()
	assert.Equal(t, TargetTask, last.Kind, "the task list ends the page")
	assert.Positive(t, d.scroll, "focusing the bottom scrolls it into view")
	assert.False(t, d.Move(1))
}

func TestNavigation_ViewAllRunsAndTabs(t *testing.T) {
	d, data := fixture()
	d.View(data, "", 120, 100, t0)
	var kinds []TargetKind
	for _, tg := range d.targets {
		kinds = append(kinds, tg.Kind)
	}
	assert.Contains(t, kinds, TargetAllRuns)
	assert.Contains(t, kinds, TargetTab)

	for _, tg := range d.targets {
		if tg.Kind == TargetTab && tg.Filter == FilterRunning {
			got, ok := d.TargetAt(tg.x0, tg.y)
			require.True(t, ok)
			assert.Equal(t, tg, got, "the mouse finds a tab by its cells")
		}
	}
}

func TestTaskListControls(t *testing.T) {
	d, data := fixture()
	d.View(data, "", 120, 100, t0)
	d.CycleFilter()
	assert.Equal(t, FilterAttention, d.filter)
	d.CycleSort()
	assert.Equal(t, SortLastActivity, d.sort)

	d.StartSearch()
	for _, r := range "wor" {
		d.HandleSearchKey(keyText(string(r)))
	}
	d.filter = FilterAll
	lines := render(d, data, 120)
	tasks := lineWith(lines, "NAME")
	assert.Positive(t, lineWith(lines[tasks:], "worker"))
	assert.Negative(t, lineWith(lines[tasks+1:], "backup"), "search narrows the task list")

	d.HandleSearchKey(keyText("esc"))
	assert.False(t, d.Searching())
	assert.Empty(t, d.query)
}

func TestFocusSurvivesARowGoingAway(t *testing.T) {
	d, data := fixture()
	d.View(data, "", 120, 100, t0)
	for _, tg := range d.targets {
		if tg.RunID == "01C" {
			d.Select(tg)
		}
	}
	ended := d.running[0]
	ended.Status = model.PhaseEnded
	d.ObserveRun(ended, false)
	d.View(data, "", 120, 100, t0)
	_, ok := d.Current()
	assert.True(t, ok, "focus lands on a neighbour when its row goes away")
}

func TestView_RecentActivityFillsItsRow(t *testing.T) {
	d, data := fixture()
	start, ended := *at(-2), *at(-1)
	fail, ok := model.ReasonFailed, model.ReasonSuccess
	var recent []model.Run
	for i := range 12 {
		recent = append(recent, model.Run{ID: fmt.Sprintf("02%02d", i), TaskName: fmt.Sprintf("job-%02d", i), Status: model.PhaseEnded, EndReason: &ok, StartedAt: &start, EndedAt: &ended, CreatedAt: start})
	}
	d.SetRuns(recent, nil, 99)
	// Four failing tasks with long names make Needs attention taller than
	// Recent activity's own six runs.
	for i := range 4 {
		name := fmt.Sprintf("a-failing-task-with-a-long-name-%d", i)
		data.Tasks = append(data.Tasks, model.Task{Name: name})
		data.LastRuns[name] = model.Run{ID: fmt.Sprintf("03%d", i), TaskName: name, Status: model.PhaseEnded, EndReason: &fail, IsFailure: true, ExitCode: 1, StartedAt: &start, EndedAt: &ended, CreatedAt: start}
	}
	lines := render(d, data, 115)
	link := lineWith(lines, "View all runs")
	require.Positive(t, link)
	assert.Contains(t, lines[link+1], "└", "View all runs is the card's last line")
	// Only Recent activity's rows end "1m ago".
	assert.Greater(t, strings.Count(strings.Join(lines[:link], "\n"), "1m ago"), recentActivityLimit, "the taller row is filled with more runs")
}

func TestView_RecentActivityLinkIsLastWhenEmpty(t *testing.T) {
	d, data := fixture()
	d.SetRuns(nil, nil, 0)
	lines := render(d, data, 115)
	link := lineWith(lines, "View all runs")
	require.Positive(t, link)
	assert.Contains(t, lines[link+1], "└")
}
