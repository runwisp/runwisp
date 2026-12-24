// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"encoding/json"
	"log/slog"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage/sqlcdb"
)

func runFromRow(s sqlcdb.Run) model.Run {
	return model.Run{
		ID:            s.ID,
		ExecutionID:   s.ExecutionID,
		TaskName:      s.TaskName,
		Status:        s.Status,
		EndReason:     s.EndReason,
		Exit:          exitFromRow(s),
		Signal:        int(model.OrDefault(s.Signal, 0)),
		StartedAt:     s.StartedAt,
		EndedAt:       s.EndedAt,
		TriggeredBy:   s.TriggeredBy,
		CreatedAt:     s.CreatedAt,
		RetryAttempt:  s.RetryAttempt,
		RetryOfRunID:  s.RetryOfRunID,
		InstanceIndex: s.InstanceIndex,
		IsFailure:     s.IsFailure != 0,
		Params:        decodeParams(s.ParamsJson, s.ID),

		PeakMemoryBytes: s.PeakMemoryBytes,
		CPUTimeMs:       s.CpuTimeMs,
		StdoutLines:     s.StdoutLines,
		StderrLines:     s.StderrLines,
		Pgid:            int(s.Pgid),
		ProcessStart:    s.ProcessStart,
		StreakID:        s.StreakID,
		SkipReason:      s.SkipReason,
		ChatID:          s.ChatID,
		AgentSession:    s.AgentSession,
		Message:         s.Message,
		WaitingSince:    s.WaitingSince,
		RetryAt:         s.RetryAt,
	}
}

// exitFromRow is nil for a run in progress, whose column still holds the
// default 0.
func exitFromRow(s sqlcdb.Run) *int {
	if s.Status != model.PhaseEnded {
		return nil
	}
	return &s.ExitCode
}

func runPtrFromRow(s sqlcdb.Run) *model.Run {
	r := runFromRow(s)
	return &r
}

func runsFromRows(rows []sqlcdb.Run) []model.Run {
	out := make([]model.Run, 0, len(rows))
	for _, r := range rows {
		out = append(out, runFromRow(r))
	}
	return out
}

func runToCreateParams(r *model.Run) sqlcdb.CreateRunParams {
	return sqlcdb.CreateRunParams{
		ID:            r.ID,
		ExecutionID:   r.ExecutionID,
		TaskName:      r.TaskName,
		Status:        r.Status,
		EndReason:     r.EndReason,
		ExitCode:      r.ExitCode(),
		StartedAt:     utcPtr(r.StartedAt),
		EndedAt:       utcPtr(r.EndedAt),
		TriggeredBy:   r.TriggeredBy,
		CreatedAt:     r.CreatedAt.UTC(),
		RetryAttempt:  r.RetryAttempt,
		RetryOfRunID:  r.RetryOfRunID,
		InstanceIndex: r.InstanceIndex,
		ParamsJson:    encodeParams(r.Params),
		IsFailure:     boolToInt64(r.IsFailure),

		PeakMemoryBytes: r.PeakMemoryBytes,
		CpuTimeMs:       r.CPUTimeMs,
		StdoutLines:     r.StdoutLines,
		StderrLines:     r.StderrLines,
		Signal:          signalColumn(r.Signal),
		StreakID:        r.StreakID,
		SkipReason:      r.SkipReason,
		ChatID:          r.ChatID,
		AgentSession:    r.AgentSession,
		Message:         r.Message,
	}
}

func runToUpdateParams(r *model.Run) sqlcdb.UpdateRunParams {
	return sqlcdb.UpdateRunParams{
		ExecutionID:   r.ExecutionID,
		TaskName:      r.TaskName,
		Status:        r.Status,
		EndReason:     r.EndReason,
		ExitCode:      r.ExitCode(),
		StartedAt:     utcPtr(r.StartedAt),
		EndedAt:       utcPtr(r.EndedAt),
		TriggeredBy:   r.TriggeredBy,
		CreatedAt:     r.CreatedAt.UTC(),
		RetryAttempt:  r.RetryAttempt,
		RetryOfRunID:  r.RetryOfRunID,
		InstanceIndex: r.InstanceIndex,
		ParamsJson:    encodeParams(r.Params),
		IsFailure:     boolToInt64(r.IsFailure),
		ID:            r.ID,

		PeakMemoryBytes: r.PeakMemoryBytes,
		CpuTimeMs:       r.CPUTimeMs,
		StdoutLines:     r.StdoutLines,
		StderrLines:     r.StderrLines,
		Pgid:            int64(r.Pgid),
		ProcessStart:    r.ProcessStart,
		Signal:          signalColumn(r.Signal),
		StreakID:        r.StreakID,
		SkipReason:      r.SkipReason,
		ChatID:          r.ChatID,
		AgentSession:    r.AgentSession,
		Message:         r.Message,
		WaitingSince:    utcPtr(r.WaitingSince),
		RetryAt:         utcPtr(r.RetryAt),
	}
}

// signalColumn stores 0 (no signal) as NULL.
func signalColumn(sig int) *int64 {
	if sig <= 0 {
		return nil
	}
	return new(int64(sig))
}

// utcPtr converts to UTC. SQLite stores the offset as given, so comparisons as
// text only order correctly when all rows share one.
func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

func boolToInt64(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// encodeParams stores an empty map as NULL.
func encodeParams(params map[string]string) *string {
	if len(params) == 0 {
		return nil
	}
	b, err := json.Marshal(params)
	if err != nil {
		return nil
	}
	s := string(b)
	return &s
}

// decodeParams turns NULL into nil. A malformed value only costs the params, with a
// warning, or one row would block a whole batch such as GetPendingRuns at boot.
func decodeParams(raw *string, runID string) map[string]string {
	if raw == nil || *raw == "" {
		return nil
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(*raw), &m); err != nil {
		slog.Warn("ignoring corrupt params_json column", "run", runID, "err", err)
		return nil
	}
	return m
}

func notificationFromSqlcdb(s sqlcdb.Notification) (*Notification, error) {
	occ, err := decodeOccurrences(s.OccurrencesJson)
	if err != nil {
		return nil, err
	}
	return &Notification{
		ID:             s.ID,
		Fingerprint:    s.Fingerprint,
		Kind:           s.Kind,
		Severity:       s.Severity,
		TaskName:       s.TaskName,
		RunID:          s.RunID,
		Title:          s.Title,
		Body:           s.Body,
		Count:          s.Count,
		Occurrences:    occ,
		CreatedAt:      s.CreatedAt,
		LastOccurredAt: s.LastOccurredAt,
		ReadAt:         s.ReadAt,
	}, nil
}

func pendingLogUploadFromRow(s sqlcdb.PendingLogUpload) model.PendingLogUpload {
	return model.PendingLogUpload{
		ExecutionID: s.ExecutionID,
		InsertedAt:  s.InsertedAtUnix,
	}
}
