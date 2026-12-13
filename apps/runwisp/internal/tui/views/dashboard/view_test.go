// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package dashboard

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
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
	reportRun := model.Run{ID: "01B", TaskName: "report", Status: model.PhaseEnded, EndReason: &ok, StartedAt: &start, EndedAt: &ended, CreatedAt: start}
	d.SetRuns(
		[]model.Run{{ID: "01C", TaskName: "worker", Status: model.PhaseRunning, StartedAt: &start, CreatedAt: start, TriggeredBy: model.TriggeredByService}},
		1234,
	)
	return d, Data{
		Tasks:            []model.Task{{Name: "backup", Cron: "0 3 * * *"}, {Name: "report", Cron: "*/5 * * * *"}, {Name: "worker", Kind: model.KindService}},
		LastRuns:         map[string]model.Run{"backup": backupRun, "report": reportRun},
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
// text, for a screen too short to leave rows spare.
func render(d *Dashboard, data Data, w int) []string {
	return renderH(d, data, w, 1)
}

// renderH is render for a screen h lines tall.
func renderH(d *Dashboard, data Data, w, h int) []string {
	d.View(data, "", w, h, t0)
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

// Wide, the panels form one three-column grid: the chart across two columns
// beside System, the triage lists under them with the same column edges.
func TestView_GridWhenWideStackedWhenNarrow(t *testing.T) {
	for _, w := range []int{115, 208} {
		d, data := fixture()
		wide := render(d, data, w)
		top, triage := lineWith(wide, "System"), lineWith(wide, "Needs attention")
		require.Equal(t, lineWith(wide, "Last "), top, "w=%d: hero and System side by side", w)
		require.Equal(t, triage, lineWith(wide, "Up next"), "w=%d: the triage lists in a row", w)
		system := []rune(wide[top])
		upNext := []rune(wide[triage])
		assert.Equal(t, lastIndex(system, '┌'), lastIndex(upNext, '┌'), "w=%d: System and Up next share a left edge", w)
		assert.NotContains(t, strings.Join(wide, "\n"), "Recent activity")
	}

	d, data := fixture()
	narrow := render(d, data, 80)
	assert.Less(t, lineWith(narrow, "Last "), lineWith(narrow, "System"))
	assert.Less(t, lineWith(narrow, "Needs attention"), lineWith(narrow, "Running now"))
}

func lastIndex(r []rune, c rune) int {
	for i := len(r) - 1; i >= 0; i-- {
		if r[i] == c {
			return i
		}
	}
	return -1
}

// The chart always covers a day, whatever the width: Jan's 236-column
// terminal used to get 22 hours, and the totals changed with the width.
func TestView_ChartCoversTheLastDay(t *testing.T) {
	for _, w := range []int{80, 115, 208} {
		d, data := fixture()
		assert.GreaterOrEqual(t, lineWith(render(d, data, w), "Last 24 hours"), 0, "w=%d", w)
	}
}

// Hovering a bar swaps the chart's footer for that hour; off the bars the
// footer is the day's facts again.
func TestView_HoverABarShowsItsHour(t *testing.T) {
	d, data := fixture()
	render(d, data, 150)
	require.Len(t, d.bars, ActivityHours)
	last := d.bars[len(d.bars)-1] // the current hour: 12:00, i%7 = 23%7 = 2 succeeded
	d.SetHover(last.x0, last.y-d.scroll)
	lines := render(d, data, 150)
	assert.GreaterOrEqual(t, lineWith(lines, "12:00–13:00 · ■ 2 succeeded"), 0, strings.Join(lines, "\n"))
	assert.Less(t, lineWith(lines, "tasks healthy"), 0)

	d.SetHover(0, 0)
	lines = render(d, data, 150)
	assert.Less(t, lineWith(lines, "12:00–13:00"), 0)
	assert.GreaterOrEqual(t, lineWith(lines, "tasks healthy"), 0)
}

func TestView_Panels(t *testing.T) {
	d, data := fixture()
	out := strings.Join(render(d, data, 120), "\n")
	for _, want := range []string{"backup", "exit 2", "worker", "report", "1.2k all time", "Up next", "23%", "linux/amd64"} {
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
	for _, want := range []string{"All clear", "Nothing is running", "Nothing scheduled", "No tasks match"} {
		assert.Contains(t, out, want)
	}
}

func TestView_HighLoad(t *testing.T) {
	d, data := fixture()
	d.ApplySample(model.MetricsSample{CPUUsage: 91, MemUsage: 40}, "")
	assert.Contains(t, strings.Join(render(d, data, 120), "\n"), "High load")
}

func TestObserveRun_TracksRunningAndTheTotal(t *testing.T) {
	d, data := fixture()
	start := *at(0)
	run := model.Run{ID: "01D", TaskName: "report", Status: model.PhaseRunning, StartedAt: &start, CreatedAt: start}
	d.ObserveRun(run, true)
	assert.Equal(t, []string{"01D", "01C"}, ids(SortRunsByStartDesc(d.running)))

	run.Status = model.PhaseEnded
	d.ObserveRun(run, false)
	assert.Equal(t, []string{"01C"}, ids(d.running))
	assert.Equal(t, int64(1235), d.total, "a created run counts toward the total")

	d.RemoveRun("01C")
	assert.Empty(t, d.running)
	assert.Equal(t, int64(1234), d.total)
	render(d, data, 120) // still renders after removal
}

func TestNavigation(t *testing.T) {
	d, data := fixture()
	d.View(data, "", 120, 10, t0)
	require.True(t, d.FocusFirst())
	first, _ := d.Current()
	assert.Equal(t, Target{Kind: TargetTask, Task: "backup"}.Kind, first.Kind)
	assert.Equal(t, "backup", first.Task, "the first row is the failing task")

	assert.False(t, d.MoveDir(DirUp), "can't move above the first row")
	assert.False(t, d.MoveDir(DirLeft), "nothing left of the first panel")
	require.True(t, d.MoveDir(DirRight))
	next, _ := d.Current()
	assert.Equal(t, TargetRun, next.Kind)
	assert.Equal(t, "01C", next.RunID, "→ goes to the panel beside")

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
	assert.False(t, d.MoveDir(DirDown))
}

// ↓ off the end of a panel goes to what sits under it (the task tabs), not
// into the next panel; ↑ comes back to the panel above.
func TestNavigation_ArrowsFollowTheLayout(t *testing.T) {
	d, data := fixture()
	d.View(data, "", 150, 100, t0)
	require.True(t, d.FocusFirst())
	require.True(t, d.MoveDir(DirDown))
	tab, _ := d.Current()
	assert.Equal(t, TargetTab, tab.Kind)
	assert.Equal(t, FilterAll, tab.Filter)

	require.True(t, d.MoveDir(DirRight))
	right, _ := d.Current()
	assert.Equal(t, FilterAttention, right.Filter, "→ steps through the tabs")

	require.True(t, d.MoveDir(DirDown))
	row, _ := d.Current()
	assert.Equal(t, "tasks", row.area)
	require.True(t, d.MoveDir(DirDown))
	below, _ := d.Current()
	assert.Equal(t, row.y+1, below.y, "↓ in a list steps a row")

	d.FocusFirst()
	require.True(t, d.MoveDir(DirDown))
	require.True(t, d.MoveDir(DirUp))
	back, _ := d.Current()
	assert.Equal(t, "attention", back.area)
}

func TestNavigation_Tabs(t *testing.T) {
	d, data := fixture()
	d.View(data, "", 120, 100, t0)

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

// scheduled adds n scheduled tasks, next due in order, to data.
func scheduled(data *Data, n int) {
	for i := range n {
		name := fmt.Sprintf("job-%02d", i)
		data.Tasks = append(data.Tasks, model.Task{Name: name, Cron: "0 * * * *"})
		data.NextRuns[name] = *at(10 + i)
	}
}

func more(d *Dashboard, area string) (Target, bool) {
	for _, tg := range d.targets {
		if tg.Kind == TargetMore && tg.area == area {
			return tg, true
		}
	}
	return Target{}, false
}

// On a short screen a list keeps to its minimum and ends in "+N more", which
// opens the rest as the task list in the panel's own order.
func TestView_UpNextEndsInMoreWhenTheScreenIsFull(t *testing.T) {
	d, data := fixture()
	scheduled(&data, 15)
	lines := render(d, data, 208)
	tg, ok := more(d, "upnext")
	require.True(t, ok)
	assert.Equal(t, Target{Kind: TargetMore, Filter: FilterScheduled, Sort: SortNextRun, area: "upnext"}, Target{Kind: tg.Kind, Filter: tg.Filter, Sort: tg.Sort, area: tg.area})
	// 17 scheduled, one line each on a wide panel: 7 rows and the link.
	assert.Positive(t, lineWith(lines, "+10 more →"))
}

// Rows the page would leave empty go to the lists, so a tall terminal shows
// every task due next and nothing scrolls.
func TestView_ListsGrowIntoSpareRows(t *testing.T) {
	d, data := fixture()
	scheduled(&data, 15)
	lines := renderH(d, data, 208, 73)
	_, ok := more(d, "upnext")
	assert.False(t, ok, "all 17 fit")
	assert.Positive(t, lineWith(lines, "job-14"))
	assert.LessOrEqual(t, len(lines), 73, "the page still fits the screen")
}

// The lists measure the task list at its unfiltered height, so picking a tab
// or searching never resizes the panels above it.
func TestView_ListsKeepTheirSizeAcrossTabs(t *testing.T) {
	d, data := fixture()
	scheduled(&data, 15)
	all := renderH(d, data, 208, 40)
	d.SetFilter(FilterAttention)
	filtered := renderH(d, data, 208, 40)
	tasks := lineWith(all, "Tasks")
	assert.Equal(t, tasks, lineWith(filtered, "Tasks"))
	assert.Equal(t, all[:tasks], filtered[:tasks])
}

// A failure the bell still holds unread is why its badge is red while no task
// is failing: Needs attention says so and links there instead of "All clear".
func TestView_AttentionPointsAtUnreadNotifications(t *testing.T) {
	d, data := fixture()
	delete(data.LastRuns, "backup")
	out := strings.Join(render(d, data, 120), "\n")
	assert.Contains(t, out, "All clear")

	data.Unread = 11
	out = strings.Join(render(d, data, 120), "\n")
	assert.NotContains(t, out, "All clear")
	assert.Contains(t, out, "Nothing failing now")
	assert.Contains(t, out, "11 unread notifications →")
	assert.True(t, slices.ContainsFunc(d.targets, func(tg Target) bool { return tg.Kind == TargetNotifications }))

}

// Rows Needs attention has spare list the unread notifications, past those
// about a failing task already listed, then "+N more" to the rest.
func TestView_AttentionListsUnreadNotifications(t *testing.T) {
	d, data := fixture()
	data.Unread = 11
	data.Notes = []server.NotificationDTO{
		{ID: "n3", Title: "backup failed", TaskName: "backup", Severity: "error", LastOccurredAt: *at(-1)},
		{ID: "n2", Title: "report failed", TaskName: "report", Severity: "error", Count: 2, LastOccurredAt: *at(-30)},
		{ID: "n1", Title: "Delivery failed", Severity: "warn", RunID: "01Z", LastOccurredAt: *at(-60)},
	}
	lines := render(d, data, 120)
	out := strings.Join(lines, "\n")
	assert.Contains(t, out, "✗ backup")
	assert.Contains(t, out, "Unread notifications")
	assert.Contains(t, out, "● report failed ×2")
	assert.Contains(t, out, "● Delivery failed")
	assert.NotContains(t, out, "backup failed", "the failing task is listed already")
	assert.Contains(t, out, "+9 more →")
	note := slices.IndexFunc(d.targets, func(tg Target) bool { return tg.Kind == TargetNote && tg.RunID == "01Z" })
	assert.GreaterOrEqual(t, note, 0, "a notification row opens its run")

	// With none loaded yet, it links to the bell's count.
	d, data = fixture()
	data.Unread, data.Notes = 11, data.Notes[:0]
	assert.Contains(t, strings.Join(render(d, data, 120), "\n"), "11 unread notifications →")
}

// "+N more" opens the task list on its tab in the panel's order, clears what
// would hide part of it, and scrolls the list's title to the top.
func TestShowTasks(t *testing.T) {
	d, data := fixture()
	scheduled(&data, 40)
	d.group, d.query = "Tasks", "zzz"
	d.View(data, "", 120, 20, t0)
	d.ShowTasks(FilterScheduled, SortNextRun)
	d.View(data, "", 120, 20, t0)
	assert.Equal(t, FilterScheduled, d.filter)
	assert.Equal(t, SortNextRun, d.sort)
	assert.Empty(t, d.query)
	assert.Empty(t, d.group)
	cur, ok := d.Current()
	require.True(t, ok)
	assert.Equal(t, TargetTab, cur.Kind)
	assert.Equal(t, cur.y-1, d.scroll, "the list's title tops the screen")
}

// On a wide terminal the task list's columns stay next to the names instead
// of drifting to the far edge.
func TestView_TaskColumnsHugTheNames(t *testing.T) {
	d, data := fixture()
	lines := render(d, data, 208)
	head := lines[lineWith(lines, "NAME")]
	assert.Less(t, strings.Index(head, "SCHEDULE")-strings.Index(head, "NAME"), 20, "%q", head)
	assert.Equal(t, taskCols{name: 13, last: 14, next: 13}, taskColumns(40, 30), "a narrow list still gives the rest to NAME")
}
