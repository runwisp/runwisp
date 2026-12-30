// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package procstat

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

const (
	// ReportMinutes is how many minutes a report covers. While the machine is short
	// of memory each minute is a report, so an OOM kill loses little.
	ReportMinutes = 10
	// maxReportSeries is usage:report's maxItems.
	maxReportSeries = 2000
)

// Ledger adds up what the machine, RunWisp and every task used, minute by minute,
// for the station. A few minutes make a report, which is closed for good and handed
// to save.
type Ledger struct {
	save func(model.UsageReport)

	mu      sync.Mutex
	startMs int64 // of the open report; 0 is none
	report  model.UsageReport
	seconds []float64
	series  map[string][]use // by series key, one per minute
}

type use struct {
	cpu    time.Duration
	kibSec float64
	peak   int64 // bytes
	runs   int
}

// NewLedger returns a Ledger that hands closed reports to save, which must not call
// back.
func NewLedger(save func(model.UsageReport)) *Ledger {
	return &Ledger{save: save}
}

// record takes one reading, the dt before now. dt is 0 when the machine wasn't
// measured since the reading before.
func (l *Ledger) record(now time.Time, dt time.Duration, urgent bool, m Machine, host, self Reading, tasks map[string]Reading) {
	l.mu.Lock()
	defer l.mu.Unlock()
	i := int(now.UnixMilli()/60_000 - l.startMs/60_000)
	if l.startMs != 0 && (i < 0 || i >= ReportMinutes || urgent && i >= len(l.seconds)) {
		l.close()
	}
	if l.startMs == 0 {
		l.startMs, i = now.UnixMilli(), 0
		l.report = model.UsageReport{StartMs: l.startMs, Cores: max(1, m.Cores), MemoryTotalKiB: m.MemoryTotal / 1024}
		l.seconds, l.series = nil, make(map[string][]use)
	}
	for len(l.seconds) <= i {
		l.seconds = append(l.seconds, 0)
	}
	l.seconds[i] += dt.Seconds()
	for key, r := range map[string]Reading{HostSeries: host, SelfSeries: self} {
		r.KiBSeconds, r.Peak = float64(r.RSS)/1024*dt.Seconds(), r.RSS
		l.add(key, i, r)
	}
	for name, r := range tasks {
		l.add(taskPrefix+name, i, r)
	}
}

func (l *Ledger) add(key string, i int, r Reading) {
	list := l.series[key]
	for len(list) <= i {
		list = append(list, use{})
	}
	u := &list[i]
	u.cpu += r.CPU + r.LateCPU
	u.kibSec += r.KiBSeconds
	u.peak = max(u.peak, r.Peak)
	u.runs += r.Runs
	l.series[key] = list
}

// Open returns the report being filled; ok is false before the first reading.
func (l *Ledger) Open() (r model.UsageReport, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.build(), l.startMs != 0
}

func (l *Ledger) end() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.startMs != 0 {
		l.close()
	}
}

func (l *Ledger) close() {
	l.save(l.build())
	l.startMs = 0
}

func (l *Ledger) build() model.UsageReport {
	r, n := l.report, len(l.seconds)
	r.Seconds = make([]int64, n)
	for i, s := range l.seconds {
		r.Seconds[i] = min(60, int64(math.Ceil(s)))
	}
	keys := slices.Sorted(maps.Keys(l.series))
	if len(keys) > maxReportSeries {
		cpu := func(key string) (sum time.Duration) {
			for _, u := range l.series[key] {
				sum += u.cpu
			}
			return sum
		}
		slices.SortStableFunc(keys, func(a, b string) int { return cmp.Compare(cpu(b), cpu(a)) })
		keys = keys[:maxReportSeries]
	}
	r.Series = make([]model.UsageReportLine, 0, len(keys))
	for _, key := range keys {
		list := l.series[key]
		column := func(of func(use) float64) []int64 {
			out, any := make([]int64, n), false
			for i, u := range list {
				out[i] = roundUp(of(u))
				any = any || out[i] != 0
			}
			if !any {
				return nil
			}
			return out
		}
		line := model.UsageReportLine{
			Series:     key,
			CPUMs:      column(func(u use) float64 { return float64(u.cpu) / float64(time.Millisecond) }),
			KiBSeconds: column(func(u use) float64 { return u.kibSec }),
			PeakKiB:    column(func(u use) float64 { return float64(u.peak) / 1024 }),
			Runs:       column(func(u use) float64 { return float64(u.runs) }),
		}
		if line.CPUMs != nil || line.KiBSeconds != nil || line.Runs != nil {
			r.Series = append(r.Series, line)
		}
	}
	return r
}

// roundUp rounds to 3 significant digits, which more than halves what the station
// stores, and any use to at least 1.
func roundUp(v float64) int64 {
	if v <= 0 {
		return 0
	}
	return max(1, int64(math.Round(threeDigits(v))))
}

// TaskSeries returns the task a series is of. ok is false for HostSeries and
// SelfSeries.
func TaskSeries(key string) (task string, ok bool) { return strings.CutPrefix(key, taskPrefix) }
