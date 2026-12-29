// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"context"
	"encoding/base64"
	"log/slog"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/procstat"
)

const (
	minUsageInterval = time.Minute
	// usageUrgentEvery is how often a machine short of memory reports, and how
	// soon a failed report is tried again.
	usageUrgentEvery   = time.Minute
	usageCheckEvery    = 5 * time.Second
	usageReportTimeout = 30 * time.Second
	// maxReportChunks is usage:report's maxItems.
	maxReportChunks = 1000
	// machineChunkOverhead is a chunk's JSON besides its data and task name.
	machineChunkOverhead = 256
)

// UsageHistory is the machine history the station gets a copy of
// (procstat.History).
type UsageHistory interface {
	// Since returns what was measured after since and the time that reaches.
	Since(ctx context.Context, since time.Time) (chunks []model.UsageChunk, until time.Time, err error)
	MemoryTotal() int64
	Urgent() bool
}

// usageLoop sends usage:report, one at a time: on the station's interval, more
// often while memory is short, and when the station asks.
func (s *session) usageLoop() error {
	if s.params.usageInterval == 0 || s.client.deps.UsageHistory == nil || !s.waitSynced() {
		return nil
	}
	r := &usageReporter{sess: s, source: s.client.deps.UsageHistory}
	check := time.NewTicker(usageCheckEvery)
	defer check.Stop()
	last := time.Now()
	err := r.report(s.ctx)
	for {
		select {
		case <-s.ctx.Done():
			return nil
		case answer := <-s.usageDue:
			last, err = time.Now(), r.report(s.ctx)
			answer <- err
		case <-check.C:
			if time.Since(last) < usageWait(s.params.usageInterval, err != nil || r.source.Urgent()) {
				continue
			}
			last, err = time.Now(), r.report(s.ctx)
		}
		if err != nil && s.ctx.Err() == nil {
			slog.Warn("failed to send the machine's CPU and memory history to the station; it is sent with the next report", "err", err)
		}
	}
}

func usageWait(interval time.Duration, soon bool) time.Duration {
	if soon {
		return usageUrgentEvery // the least interval there is
	}
	return interval
}

// refreshUsage serves usage:refresh.
func (s *session) refreshUsage(ctx context.Context) error {
	if s.params.usageInterval == 0 || s.client.deps.UsageHistory == nil {
		return newError(protocol.ErrorCodeUnsupported, "this session sends no usage:report")
	}
	answer := make(chan error, 1)
	select {
	case s.usageDue <- answer:
	case <-ctx.Done():
		return errSessionClosed
	}
	select {
	case err := <-answer:
		return err
	case <-ctx.Done():
		return errSessionClosed
	}
}

// usageReporter knows how far the station's copy goes, once it said so.
type usageReporter struct {
	sess   *session
	source UsageHistory
	asked  bool
	until  time.Time
}

func (r *usageReporter) report(ctx context.Context) error {
	if !r.asked {
		if err := r.send(ctx, nil, time.Time{}); err != nil {
			return err
		}
		r.asked = true
	}
	since := r.until
	// The clock may have been set back since that report.
	if now := time.Now(); since.After(now) {
		since = now
	}
	chunks, until, err := r.source.Since(ctx, since)
	if err != nil || until.IsZero() {
		return err
	}
	var batch []protocol.MachineUsageChunk
	size := 0
	for _, c := range chunks {
		next := r.sess.client.machineChunk(c)
		nextSize := len(next.Data) + 6*len(next.TaskName) + machineChunkOverhead
		if len(batch) == maxReportChunks || size+nextSize > r.sess.params.maxFrameBytes/2 {
			if err := r.send(ctx, batch, time.Time{}); err != nil {
				return err
			}
			batch, size = nil, 0
		}
		batch, size = append(batch, next), size+nextSize
	}
	return r.send(ctx, batch, until)
}

// send sends one report; a zero until says more follow.
func (r *usageReporter) send(ctx context.Context, chunks []protocol.MachineUsageChunk, until time.Time) error {
	report := protocol.UsageReport{MemoryTotalBytes: r.source.MemoryTotal(), Chunks: chunks}
	if chunks == nil {
		report.Chunks = []protocol.MachineUsageChunk{}
	}
	if !until.IsZero() {
		report.Until = until.UnixMilli()
	}
	ctx, cancel := context.WithTimeout(ctx, usageReportTimeout)
	defer cancel()
	env, err := r.sess.command(ctx, typeUsageReport, report)
	if err != nil {
		return err
	}
	res, err := decodeResult[protocol.UsageReportResult](env)
	if err != nil {
		return err
	}
	r.until = time.UnixMilli(res.Until)
	return nil
}

func (client *Client) machineChunk(c model.UsageChunk) protocol.MachineUsageChunk {
	out := protocol.MachineUsageChunk{
		Series:  protocol.MachineUsageSeries(c.Series),
		Boot:    int64(c.Seq),
		StartAt: c.StartMs,
		Data:    base64.StdEncoding.EncodeToString(c.Data),
	}
	if task, ok := procstat.TaskSeries(c.Series); ok {
		ref := client.serviceRefOf(task)
		out.Series, out.TaskID, out.TaskName = protocol.MachineUsageSeriesTask, ref.taskID, ref.taskName
	}
	return out
}
