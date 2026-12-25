// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"context"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/procstat"
)

// usagePointsWanted is what a long usage history is merged down to; the response
// can hold up to about twice as many.
const usagePointsWanted = 500

func (srv *Server) humaGetRunUsage(ctx context.Context, input *RunUsageInput) (*RunUsageOutput, error) {
	run, err := srv.runService.GetRun(ctx, input.RunID)
	if err != nil {
		return nil, mapDomainError(ctx, err, "Failed to fetch run")
	}
	chunks, err := srv.opts.UsageChunks(ctx, run.ID)
	if err != nil {
		return nil, mapDomainError(ctx, err, "Failed to fetch run usage")
	}
	// Chunks are oldest first. One whose successor starts by since ends before
	// it, so older history isn't decoded at all.
	for len(chunks) > 1 && !input.Since.IsZero() && chunks[1].StartMs <= input.Since.UnixMilli() {
		chunks = chunks[1:]
	}
	points := []model.UsagePoint{}
	for _, c := range chunks {
		p, err := procstat.Decode(c)
		if err != nil {
			return nil, mapDomainError(ctx, err, "Failed to read run usage")
		}
		points = append(points, p...)
	}
	// The last point spans its whole bucket, past the run's end.
	if n := len(points); n > 0 && run.EndedAt != nil {
		last := &points[n-1]
		last.EndAt = max(last.StartAt+1, min(last.EndAt, run.EndedAt.UnixMilli()))
	}
	if !input.Since.IsZero() {
		since := input.Since.UnixMilli()
		points = slices.DeleteFunc(points, func(p model.UsagePoint) bool { return p.EndAt <= since })
	}
	return &RunUsageOutput{Body: RunUsageBody{Points: procstat.Downsample(points, usagePointsWanted)}}, nil
}

// maxUsageRange is what the machine history keeps, plus a day.
const maxUsageRange = 31 * 24 * time.Hour

func (srv *Server) humaGetUsageHistory(ctx context.Context, input *UsageHistoryInput) (*UsageHistoryOutput, error) {
	until := input.Until
	if until.IsZero() {
		until = time.Now()
	}
	since := input.Since
	if since.IsZero() {
		since = until.Add(-time.Hour)
	}
	if !since.Before(until) || until.Sub(since) > maxUsageRange {
		return nil, huma.Error400BadRequest("since must be before until, at most 31 days apart")
	}
	h, err := srv.opts.UsageHistory(ctx, since, until)
	if err != nil {
		return nil, mapDomainError(ctx, err, "Failed to fetch usage history")
	}
	return &UsageHistoryOutput{Body: h}, nil
}
