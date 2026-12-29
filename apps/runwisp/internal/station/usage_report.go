// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/procstat"
)

const (
	usageReportTimeout = 30 * time.Second
	// usageRetryEvery is how soon a report the station didn't take is sent again.
	usageRetryEvery = time.Minute
)

// UsageReportStore keeps the reports the station hasn't got yet
// (storage.SQLiteDatabase).
type UsageReportStore interface {
	NextStationUsage(ctx context.Context) (id int64, r model.UsageReport, ok bool, err error)
	DeleteStationUsage(ctx context.Context, id int64) error
}

// UsageReports is what the station is told about resource use.
type UsageReports struct {
	Ledger *procstat.Ledger
	Store  UsageReportStore
	// Saved has room for one, see Wake.
	Saved chan struct{}
}

// Wake tells the session a report was stored.
func (u *UsageReports) Wake() {
	select {
	case u.Saved <- struct{}{}:
	default:
	}
}

// usageLoop sends the stored reports, oldest first, and then each new one.
func (s *session) usageLoop() error {
	usage := s.client.deps.Usage
	if !s.params.usageReports || usage == nil || !s.waitSynced() {
		return nil
	}
	for {
		if err := s.sendUsage(usage.Store); err != nil && s.ctx.Err() == nil {
			slog.Warn("failed to send the station what tasks used; it is sent again later", "err", err)
		}
		select {
		case <-s.ctx.Done():
			return nil
		case <-usage.Saved:
		case <-time.After(usageRetryEvery):
		}
	}
}

func (s *session) sendUsage(store UsageReportStore) error {
	for {
		id, report, ok, err := store.NextStationUsage(s.ctx)
		if err != nil || !ok {
			return err
		}
		ctx, cancel := context.WithTimeout(s.ctx, usageReportTimeout)
		answer, err := s.command(ctx, typeUsageReport, s.client.usageReport(report))
		cancel()
		if err == nil {
			_, err = decodeResult[protocol.Empty](answer)
		}
		if refusal, ok := errors.AsType[*StationError](err); ok && !refusal.Retryable {
			// It would hold up every later one.
			slog.Warn("skipping a usage report the station can't take", "err", err)
		} else if err != nil {
			return err
		}
		if err := store.DeleteStationUsage(s.ctx, id); err != nil {
			return err
		}
	}
}

// currentUsage serves usage:current.
func (client *Client) currentUsage() (any, error) {
	if client.deps.Usage != nil {
		if r, ok := client.deps.Usage.Ledger.Open(); ok {
			return client.usageReport(r), nil
		}
	}
	return nil, newError(protocol.ErrorCodeUnavailable, "nothing measured yet")
}

func (client *Client) usageReport(r model.UsageReport) protocol.UsageReport {
	out := protocol.UsageReport{
		StartAt:        r.StartMs,
		Cores:          r.Cores,
		MemoryTotalKib: r.MemoryTotalKiB,
		Seconds:        r.Seconds,
		Series:         make([]protocol.UsageReportSeries, len(r.Series)),
	}
	for i, line := range r.Series {
		s := protocol.UsageReportSeries{
			Series:           protocol.UsageSeriesKind(line.Series),
			CpuMs:            line.CPUMs,
			MemoryKibSeconds: line.KiBSeconds,
			PeakMemoryKib:    line.PeakKiB,
			Runs:             line.Runs,
		}
		if task, ok := procstat.TaskSeries(line.Series); ok {
			ref := client.serviceRefOf(task)
			s.Series, s.TaskID, s.TaskName = protocol.UsageSeriesKindTask, ref.taskID, ref.taskName
		}
		out.Series[i] = s
	}
	return out
}
