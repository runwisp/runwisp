// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package logsearch

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"golang.org/x/sync/errgroup"
)

const (
	DefaultMaxHits = 200

	// MaxHitsCeiling bounds the result whatever a caller asks for.
	MaxHitsCeiling = 1000

	// ScanWorkers bounds parallel I/O: four keep a spinning disk busy without
	// hammering an SSD.
	ScanWorkers = 4
)

// Hit is one match. TS is the run's CreatedAt in Unix ms, since not every line
// has a timestamp. server.LogSearchHit must stay convertible from Hit.
type Hit struct {
	RunID  string
	N      int64
	Stream string
	Text   string
	TS     int64
}

type RunRef struct {
	ID        string
	LogPath   string
	CreatedAt time.Time
}

type ScanOpts struct {
	// MaxHits <= 0 means DefaultMaxHits; MaxHitsCeiling caps it.
	MaxHits int
	// FirstPerRun returns only each run's first match, so one chatty run can't
	// fill a page.
	FirstPerRun bool
}

// Cursor says where the next page starts. NextN is the first line of RunID still
// to scan.
type Cursor struct {
	RunID string `json:"run_id"`
	NextN int64  `json:"next_n"`
}

// ScanRun scans one run from line firstN, in line order, until maxHits or ctx is
// done. more=true means it stopped at maxHits: resume from hits[last].N+1.
func ScanRun(ctx context.Context, run RunRef, m Matcher, maxHits int, firstN int64) (hits []Hit, more bool, err error) {
	// Also clamped here because the station's log search skips ScanTask.
	maxHits = clampMaxHits(maxHits)
	tsMs := run.CreatedAt.UnixMilli()
	hits = make([]Hit, 0, min(maxHits, 16))
	err = logutil.ScanLines(ctx, run.LogPath, firstN, func(rec logutil.LogLineRecord) bool {
		if !m.Match([]byte(VisibleText(rec.Text))) {
			return true
		}
		hits = append(hits, Hit{
			RunID:  run.ID,
			N:      rec.LineNum,
			Stream: rec.Stream,
			Text:   rec.Text,
			TS:     tsMs,
		})
		if len(hits) >= maxHits {
			more = true
			return false
		}
		return true
	})
	return hits, more, err
}

// VisibleText strips ANSI escapes, so a query matches what the operator sees
// even when colour codes split the words.
func VisibleText(line string) string {
	if strings.IndexByte(line, 0x1b) < 0 {
		return line
	}
	return ansi.Strip(line)
}

// VisibleBytes is VisibleText for bytes; it copies only a line with escapes.
func VisibleBytes(line []byte) []byte {
	if bytes.IndexByte(line, 0x1b) < 0 {
		return line
	}
	return []byte(ansi.Strip(string(line)))
}

// ScanTask scans runs in the given order, ScanWorkers at a time, and returns the
// hits in that order. At MaxHits it stops and returns a Cursor for the rest.
func ScanTask(ctx context.Context, runs []RunRef, matcherFactory func() Matcher, opts ScanOpts, startAfterRunID string, firstN int64) ([]Hit, *Cursor, int, error) {
	maxHits := clampMaxHits(opts.MaxHits)
	if len(runs) == 0 {
		return nil, nil, 0, nil
	}

	start := runStartIndex(runs, startAfterRunID)
	if start < 0 {
		// The cursor's run left the window (retention deleted it). Its line
		// offset says nothing about runs[0], so scan that run from the start.
		start, firstN = 0, 0
	}
	pending := runs[start:]
	if len(pending) == 0 {
		return nil, nil, 0, nil
	}

	results, scanned, err := scanPending(ctx, pending, matcherFactory, maxHits, opts.FirstPerRun, firstN)
	if err != nil {
		return nil, nil, scanned, err
	}

	flat, cursor := flattenResults(results, pending, maxHits)
	return flat, cursor, scanned, nil
}

type runResult struct {
	hits []Hit
	more bool
}

func clampMaxHits(maxHits int) int {
	if maxHits <= 0 {
		return DefaultMaxHits
	}
	return min(maxHits, MaxHitsCeiling)
}

// runStartIndex is 0 for an empty ID and -1 when runs lacks it.
func runStartIndex(runs []RunRef, startAfterRunID string) int {
	if startAfterRunID == "" {
		return 0
	}
	return slices.IndexFunc(runs, func(r RunRef) bool { return r.ID == startAfterRunID })
}

// scanPending scans the runs in parallel and returns their results in input
// order plus how many it scanned. firstN applies to the first run only.
//
// A run beyond the first ScanWorkers starts once an earlier one finished, so it
// looks only for the hits still missing. The first wave each gets the full
// maxHits: sharing one budget would make results depend on goroutine timing.
func scanPending(ctx context.Context, pending []RunRef, matcherFactory func() Matcher, maxHits int, firstPerRun bool, firstN int64) ([]runResult, int, error) {
	results := make([]runResult, len(pending))

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(ScanWorkers)

	var (
		mu        sync.Mutex
		scanned   int
		remaining atomic.Int64
	)
	remaining.Store(int64(maxHits))
	for i, r := range pending {
		var skipN int64
		if i == 0 {
			skipN = firstN
		}
		g.Go(func() error {
			perRunMax := maxHits
			if i >= ScanWorkers {
				budget := remaining.Load()
				if budget <= 0 {
					// Earlier runs already found maxHits. flattenResults still
					// leaves a cursor pointing here.
					return nil
				}
				perRunMax = int(budget)
			}
			res, err := scanOne(gctx, r, matcherFactory(), perRunMax, firstPerRun, skipN)
			if err != nil {
				return err
			}
			remaining.Add(-int64(len(res.hits)))
			mu.Lock()
			results[i] = res
			scanned++
			mu.Unlock()
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, scanned, err
	}
	return results, scanned, nil
}

// scanOne scans one run. With firstPerRun its first match finishes the run.
func scanOne(ctx context.Context, r RunRef, m Matcher, maxHits int, firstPerRun bool, skipN int64) (runResult, error) {
	if firstPerRun {
		maxHits = 1
	}
	hits, more, err := ScanRun(ctx, r, m, maxHits, skipN)
	return runResult{hits: hits, more: more && !firstPerRun}, err
}

// flattenResults joins the hits in run order up to maxHits, with a Cursor for
// the rest. A run that hit its own cap (more) leaves one even with room left.
func flattenResults(results []runResult, pending []RunRef, maxHits int) ([]Hit, *Cursor) {
	flat := make([]Hit, 0, maxHits)
	for i, r := range results {
		room := maxHits - len(flat)
		if room <= 0 {
			// This run's hits don't fit any more: scan it again from its first
			// line on the next page rather than drop them.
			return flat, &Cursor{RunID: pending[i].ID, NextN: 0}
		}
		if len(r.hits) <= room {
			flat = append(flat, r.hits...)
			if r.more {
				return flat, &Cursor{RunID: pending[i].ID, NextN: r.hits[len(r.hits)-1].N + 1}
			}
			continue
		}
		flat = append(flat, r.hits[:room]...)
		return flat, &Cursor{RunID: pending[i].ID, NextN: r.hits[room-1].N + 1}
	}
	return flat, nil
}
