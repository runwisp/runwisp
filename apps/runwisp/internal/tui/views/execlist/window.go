// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package execlist

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

// windowSize is about 60-80 KB of Run structs, enough to scroll several pages
// without a fetch.
const windowSize = 200

// fetchAheadMargin is in rows from the window's edge.
const fetchAheadMargin = 30

// ExecWindow is a virtual-scrolling source: only a sliding window of the rows is
// in memory, next to the known total. Live runs are prepended, growing the window
// until the next fetch re-anchors it.
type ExecWindow struct {
	mu           sync.Mutex
	client       *apiclient.Client
	filterTask   string
	statusFilter string // "" = all; one of statusFilterCycle
	sort         int    // index into sortCycle; 0 = newest first
	totalCount   int    // server-reported total
	windowStart  int    // offset of items[0] in the full virtual list
	items        []uikit.ExecListItem
	loading      bool
	loc          *time.Location // daemon zone for TimeAgo labels; nil = process zone
	// gen counts filter changes. IsCurrent uses it to drop a fetch that lands after
	// the filter moved on.
	gen uint64
	// baselines caches Baselines, which every frame reads. Nil once the loaded runs
	// changed.
	baselines map[string]rowBaselines
}

type FetchResult struct {
	Items  []uikit.ExecListItem
	Offset int
	Total  int
	Gen    uint64
}

// statusFilterCycle holds the labels `f` cycles through, the web UI's five status
// buckets. "" means no filter.
var statusFilterCycle = []string{"", "running", "succeeded", "failed", "skipped", "stopped"}

// statusFilterWire expands each label to the run statuses sent to the server.
// Keep it in sync with STATUS_BUCKETS in the web UI's run-filters.ts. This filters
// on status, not on a run's is_failure bit.
var statusFilterWire = map[string]string{
	"":          "",
	"running":   "pending,running",
	"succeeded": "succeeded",
	"failed":    "failed,crashed,timeout,log_overflow,start_failed,unhealthy,out_of_memory,missed",
	"skipped":   "skipped,dst_skipped,queue_full",
	"stopped":   "stopped,daemon_stopped",
}

// runSort is one order `o` cycles through. The first entry, newest first, is the
// default and has no label.
type runSort struct{ label, field, direction string }

var sortCycle = []runSort{
	{"", "createdAt", "desc"},
	{"oldest first", "createdAt", "asc"},
	{"longest first", "duration", "desc"},
	{"shortest first", "duration", "asc"},
}

func NewExecWindow(client *apiclient.Client) *ExecWindow {
	return &ExecWindow{client: client}
}

func newExecListItem(run model.Run) uikit.ExecListItem {
	return uikit.ExecListItem{
		Run:      run,
		Duration: uikit.FormatDuration(run),
	}
}

// SetLocation must be called before the first fetch.
func (w *ExecWindow) SetLocation(loc *time.Location) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.loc = loc
}

// Location returns nil for the process zone.
func (w *ExecWindow) Location() *time.Location {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.loc
}

func (w *ExecWindow) TotalCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.totalCount
}

// SetFilter clears the window, so the caller must trigger a fetch.
func (w *ExecWindow) SetFilter(taskName string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.filterTask == taskName {
		return
	}
	w.filterTask = taskName
	w.clearLocked()
}

// CurrentFilter describes the rows on screen, so a MatchAll selector built from it
// targets exactly those.
func (w *ExecWindow) CurrentFilter() model.RunFilter {
	w.mu.Lock()
	defer w.mu.Unlock()
	return model.RunFilter{Status: statusFilterWire[w.statusFilter], TaskName: w.filterTask}
}

// clearLocked needs w.mu held.
func (w *ExecWindow) clearLocked() {
	// Orphan a fetch in flight for the old filter and let the new one start its own.
	w.gen++
	w.loading = false
	w.items = nil
	w.baselines = nil
	w.windowStart = 0
	w.totalCount = 0
}

// CycleStatusFilter clears the window, so the caller must trigger a fetch.
func (w *ExecWindow) CycleStatusFilter() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.statusFilter = next(statusFilterCycle, w.statusFilter)
	w.clearLocked()
}

// CycleSort clears the window, so the caller must trigger a fetch.
func (w *ExecWindow) CycleSort() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.sort = (w.sort + 1) % len(sortCycle)
	w.clearLocked()
}

// SortLabel names the active order, e.g. "longest first", or "" for the default.
func (w *ExecWindow) SortLabel() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return sortCycle[w.sort].label
}

func (w *ExecWindow) HasStatusFilter() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.statusFilter != ""
}

func (w *ExecWindow) StatusFilter() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.statusFilter
}

// next wraps around, and returns the first element when cur is not in cycle.
func next(cycle []string, cur string) string {
	return cycle[(slices.Index(cycle, cur)+1)%len(cycle)]
}

// Item returns nil when virtual index i is outside the loaded window.
func (w *ExecWindow) Item(i int) *uikit.ExecListItem {
	w.mu.Lock()
	defer w.mu.Unlock()
	local := i - w.windowStart
	if local < 0 || local >= len(w.items) {
		return nil
	}
	return &w.items[local]
}

func (w *ExecWindow) NeedsFetch(scroll, vpH int) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.loading || w.client == nil {
		return false
	}
	if len(w.items) == 0 {
		return true
	}
	viewEnd := scroll + vpH
	windowEnd := w.windowStart + len(w.items)
	if viewEnd >= windowEnd-fetchAheadMargin && windowEnd < w.totalCount {
		return true
	}
	return scroll <= w.windowStart+fetchAheadMargin && w.windowStart > 0
}

// FetchAroundCmd returns a function that is safe to call from a tea.Cmd goroutine.
func (w *ExecWindow) FetchAroundCmd(scroll, vpH int) func() (FetchResult, error) {
	w.mu.Lock()
	if w.loading {
		w.mu.Unlock()
		return nil
	}
	w.loading = true
	filter := w.filterTask
	statusFilter := statusFilterWire[w.statusFilter]
	order := sortCycle[w.sort]
	gen := w.gen
	w.mu.Unlock()

	return func() (FetchResult, error) {
		offset := max(scroll-windowSize/2, 0)

		params := apiclient.RunsParams{
			Limit:         windowSize,
			Offset:        offset,
			Status:        statusFilter,
			SortField:     order.field,
			SortDirection: order.direction,
			TaskName:      filter,
		}

		runs, total, err := w.client.ListRuns(context.Background(), params)
		if err != nil {
			w.mu.Lock()
			if w.gen == gen {
				w.loading = false
			}
			w.mu.Unlock()
			return FetchResult{}, err
		}

		items := make([]uikit.ExecListItem, len(runs))
		for i, run := range runs {
			items[i] = newExecListItem(run)
		}

		return FetchResult{Items: items, Offset: offset, Total: int(total), Gen: gen}, nil
	}
}

// IsCurrent reports whether a fetch stamped with gen still belongs to the current
// filter. Applying an old page would mix its rows and total into the new window.
func (w *ExecWindow) IsCurrent(gen uint64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.gen == gen
}

func (w *ExecWindow) ApplyFetch(items []uikit.ExecListItem, offset, total int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.items = items
	w.baselines = nil
	w.windowStart = offset
	w.totalCount = total
	w.loading = false
}

// Baselines is each task's usual run by task name, over the loaded runs rather
// than a server aggregate, like the web UI.
func (w *ExecWindow) Baselines() map[string]rowBaselines {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.baselines != nil {
		return w.baselines
	}
	byTask := make(map[string][]model.Run)
	for i := range w.items {
		run := w.items[i].Run
		byTask[run.TaskName] = append(byTask[run.TaskName], run)
	}
	w.baselines = make(map[string]rowBaselines, len(byTask))
	for task, runs := range byTask {
		var b rowBaselines
		if d, ok := uikit.UsualDuration(runs); ok {
			b.duration = &d
		}
		if u, ok := uikit.UsualUsage(runs); ok {
			b.usage = &u
		}
		if o, ok := uikit.UsualOutput(runs); ok {
			b.output = &o
		}
		w.baselines[task] = b
	}
	return w.baselines
}

// UpsertRun prepends a new run and patches a known one in place.
func (w *ExecWindow) UpsertRun(run model.Run) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.baselines = nil

	if i := w.indexLocked(run.ID); i >= 0 {
		w.items[i] = newExecListItem(run)
		return
	}

	if w.filterTask != "" && run.TaskName != w.filterTask {
		return
	}

	// Under a status filter or another order the run's position is unknown, so leave
	// it to the next fetch.
	if w.statusFilter != "" || w.sort != 0 {
		return
	}

	if w.windowStart == 0 {
		w.items = append([]uikit.ExecListItem{newExecListItem(run)}, w.items...)
		if len(w.items) > windowSize+50 {
			w.items = w.items[:windowSize]
		}
	}
	w.totalCount++
}

// RemoveRun is a no-op for a run outside the window, so a local delete and the
// server's run.deleted echo can't decrement the total twice.
func (w *ExecWindow) RemoveRun(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if i := w.indexLocked(id); i >= 0 {
		w.items = slices.Delete(w.items, i, i+1)
		w.baselines = nil
		w.totalCount = max(w.totalCount-1, 0)
	}
}

// indexLocked returns -1 when the run isn't loaded. It needs w.mu held.
func (w *ExecWindow) indexLocked(id string) int {
	return slices.IndexFunc(w.items, func(item uikit.ExecListItem) bool { return item.Run.ID == id })
}

func (w *ExecWindow) FindRun(id string) *model.Run {
	w.mu.Lock()
	defer w.mu.Unlock()
	i := w.indexLocked(id)
	if i < 0 {
		return nil
	}
	return new(w.items[i].Run)
}

func (w *ExecWindow) LatestRunning(taskName string) *model.Run {
	w.mu.Lock()
	defer w.mu.Unlock()
	for i := range w.items {
		if w.items[i].Run.TaskName == taskName && w.items[i].Run.Status == model.PhaseRunning {
			run := w.items[i].Run
			return &run
		}
	}
	return nil
}

func (w *ExecWindow) UpdateVisibleTimes(scroll, vpH int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	end := min(scroll+vpH-w.windowStart, len(w.items))
	for i := max(scroll-w.windowStart, 0); i < end; i++ {
		if item := &w.items[i]; !item.Run.Status.IsTerminal() {
			item.Duration = uikit.FormatDuration(item.Run)
		}
	}
}
