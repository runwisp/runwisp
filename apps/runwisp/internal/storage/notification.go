// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/storage/sqlcdb"
)

// Notification is one in-app notification, possibly many occurrences of the same
// event. ReadAt is nil while it is unread.
type Notification struct {
	ID             string
	Fingerprint    string
	Kind           string
	Severity       string
	TaskName       string
	RunID          string
	Title          string
	Body           string
	Count          int
	Occurrences    []time.Time
	CreatedAt      time.Time
	LastOccurredAt time.Time
	ReadAt         *time.Time
}

type NotificationRepository interface {
	// UpsertByFingerprint folds an event into the row with its fingerprint if
	// that is within window, else inserts one. ringSize trims the occurrence
	// list (0 = no trim). Folding clears ReadAt, so the row is unread again.
	UpsertByFingerprint(ctx context.Context, n *Notification, window time.Duration, ringSize int) (created bool, err error)
	ListNotifications(ctx context.Context, limit int, before string) ([]Notification, error)
	GetNotificationByID(ctx context.Context, id string) (*Notification, error)
	PruneNotificationsByCount(ctx context.Context, keep int) (int64, error)
	PruneNotificationsByAge(ctx context.Context, olderThan time.Duration) (int64, error)
	CountUnreadNotifications(ctx context.Context) (int64, error)
	MarkNotificationRead(ctx context.Context, id string, at time.Time) (*Notification, error)
	MarkNotificationUnread(ctx context.Context, id string) (*Notification, error)
	MarkAllNotificationsRead(ctx context.Context, at time.Time) error
}

func encodeOccurrences(ts []time.Time) (string, error) {
	if ts == nil {
		ts = []time.Time{}
	}
	b, err := json.Marshal(ts)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func decodeOccurrences(s string) ([]time.Time, error) {
	if s == "" {
		return nil, nil
	}
	var ts []time.Time
	if err := json.Unmarshal([]byte(s), &ts); err != nil {
		return nil, err
	}
	return ts, nil
}

// UpsertByFingerprint decides and writes in one transaction.
func (db *SQLiteDatabase) UpsertByFingerprint(ctx context.Context, n *Notification, window time.Duration, ringSize int) (bool, error) {
	if n == nil {
		return false, errors.New("notification is nil")
	}

	// Rows compare as text, so every timestamp must be UTC (see utcPtr); the
	// daemon hands in the host's zone.
	lastOccurredAt := n.LastOccurredAt.UTC()
	created := false
	stored := *n
	stored.ReadAt = nil
	err := db.inTx(ctx, func(q *sqlcdb.Queries) error {
		existing, err := q.SelectExistingForFingerprint(ctx, sqlcdb.SelectExistingForFingerprintParams{
			Fingerprint:    n.Fingerprint,
			LastOccurredAt: lastOccurredAt.Add(-window),
		})
		if errors.Is(err, sql.ErrNoRows) {
			created = true
			occJSON, err := encodeOccurrences(n.Occurrences)
			if err != nil {
				return err
			}
			return q.InsertNotification(ctx, sqlcdb.InsertNotificationParams{
				ID:              n.ID,
				Fingerprint:     n.Fingerprint,
				Kind:            n.Kind,
				Severity:        n.Severity,
				TaskName:        n.TaskName,
				RunID:           n.RunID,
				Title:           n.Title,
				Body:            n.Body,
				Count:           n.Count,
				OccurrencesJson: occJSON,
				CreatedAt:       n.CreatedAt.UTC(),
				LastOccurredAt:  lastOccurredAt,
			})
		}
		if err != nil {
			return err
		}

		prev, err := decodeOccurrences(existing.OccurrencesJson)
		if err != nil {
			return fmt.Errorf("decode existing occurrences: %w", err)
		}
		merged := append([]time.Time{n.LastOccurredAt}, prev...)
		if ringSize > 0 && len(merged) > ringSize {
			merged = merged[:ringSize]
		}
		mergedJSON, err := encodeOccurrences(merged)
		if err != nil {
			return err
		}
		stored.ID = existing.ID
		stored.Count = existing.Count + 1
		stored.Occurrences = merged
		// Return what a later read of the row would. run_id follows the newest
		// occurrence, like title and body.
		stored.CreatedAt = existing.CreatedAt
		return q.UpdateNotificationCoalesced(ctx, sqlcdb.UpdateNotificationCoalescedParams{
			Count:           stored.Count,
			OccurrencesJson: mergedJSON,
			LastOccurredAt:  lastOccurredAt,
			Severity:        n.Severity,
			Title:           n.Title,
			Body:            n.Body,
			RunID:           n.RunID,
			ID:              existing.ID,
		})
	})
	if err != nil {
		return false, err
	}
	*n = stored
	return created, nil
}

// ListNotifications returns the newest first. A non-empty before is the cursor:
// only rows with a lower id.
func (db *SQLiteDatabase) ListNotifications(ctx context.Context, limit int, before string) ([]Notification, error) {
	if limit <= 0 {
		limit = 50
	}
	var rows []sqlcdb.Notification
	var err error
	if before != "" {
		rows, err = db.q.ListNotificationsBefore(ctx, sqlcdb.ListNotificationsBeforeParams{
			ID:    before,
			Limit: int64(limit),
		})
	} else {
		rows, err = db.q.ListNotifications(ctx, int64(limit))
	}
	if err != nil {
		return nil, err
	}
	out := make([]Notification, 0, len(rows))
	for _, r := range rows {
		n, err := notificationFromSqlcdb(r)
		if err != nil {
			return nil, fmt.Errorf("decode occurrences for %s: %w", r.ID, err)
		}
		out = append(out, *n)
	}
	return out, nil
}

func (db *SQLiteDatabase) GetNotificationByID(ctx context.Context, id string) (*Notification, error) {
	row, err := db.q.GetNotificationByID(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	n, err := notificationFromSqlcdb(row)
	if err != nil {
		return nil, fmt.Errorf("decode occurrences for %s: %w", row.ID, err)
	}
	return n, nil
}

// PruneNotificationsByCount keeps the newest keep rows.
func (db *SQLiteDatabase) PruneNotificationsByCount(ctx context.Context, keep int) (int64, error) {
	if keep <= 0 {
		return 0, nil
	}
	return db.q.PruneNotificationsByCount(ctx, int64(keep))
}

// PruneNotificationsByAge goes by the last occurrence.
func (db *SQLiteDatabase) PruneNotificationsByAge(ctx context.Context, olderThan time.Duration) (int64, error) {
	if olderThan <= 0 {
		return 0, nil
	}
	cutoff := time.Now().UTC().Add(-olderThan)
	return db.q.PruneNotificationsByAge(ctx, cutoff)
}

func (db *SQLiteDatabase) CountUnreadNotifications(ctx context.Context) (int64, error) {
	return db.q.CountUnreadNotifications(ctx)
}

// MarkNotificationRead returns the updated row. Marking a read row again moves its
// timestamp.
func (db *SQLiteDatabase) MarkNotificationRead(ctx context.Context, id string, at time.Time) (*Notification, error) {
	return db.setNotificationReadAt(ctx, id, &at)
}

func (db *SQLiteDatabase) MarkNotificationUnread(ctx context.Context, id string) (*Notification, error) {
	return db.setNotificationReadAt(ctx, id, nil)
}

func (db *SQLiteDatabase) setNotificationReadAt(ctx context.Context, id string, at *time.Time) (*Notification, error) {
	if id == "" {
		return nil, errors.New("notification id is empty")
	}
	var affected int64
	var err error
	if at != nil {
		affected, err = db.q.MarkNotificationRead(ctx, sqlcdb.MarkNotificationReadParams{
			ReadAt: at,
			ID:     id,
		})
	} else {
		affected, err = db.q.MarkNotificationUnread(ctx, id)
	}
	if err != nil {
		return nil, err
	}
	if affected == 0 {
		return nil, ErrNotFound
	}
	return db.GetNotificationByID(ctx, id)
}

func (db *SQLiteDatabase) MarkAllNotificationsRead(ctx context.Context, at time.Time) error {
	return db.q.MarkAllNotificationsRead(ctx, &at)
}
