// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package demo

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/channel/inapp"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/configload"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/render"
)

// unreadFor is how far back seeded bell rows stay unread: older ones count as
// already looked at (this morning's outage included), so the badge shows a
// handful, not a month of history.
const unreadFor = 8 * time.Hour

// bellEvent is a bus event the seeded history would have published, kept
// until every run is written so the bell can replay them in time order.
type bellEvent struct {
	at time.Time
	ev events.Event
}

func (s *seeder) addBell(at time.Time, ev events.Event) {
	ev.Timestamp = at
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bell = append(s.bell, bellEvent{at: at, ev: ev})
}

// replayBell feeds the collected events oldest-first through the daemon's own
// in-app path: notify.MapEvent, the configured routes, and the in-app channel
// whose coalescer sees each event's time as now. Only the in-app channel is
// built; outbound notifiers are never contacted. Rows older than unreadFor are
// then marked read.
func (s *seeder) replayBell(ctx context.Context) error {
	r, err := s.newBellReplay()
	if err != nil {
		return err
	}
	slices.SortStableFunc(s.bell, func(a, b bellEvent) int { return a.at.Compare(b.at) })
	lastFailed := map[string]bool{} // per task: did its previous finished run fail
	for _, b := range s.bell {
		ev := notify.MapEvent(b.ev)
		if ev == nil {
			continue
		}
		r.clock = b.at
		r.deliver(ctx, ev)
		if ev.Run == nil || ev.Kind == notify.KindRunLongRunning || ev.Kind == notify.KindRunNeedsInput || ev.Run.IsSkip() {
			continue
		}
		// What Service.recovery does live: a success after a failure.
		if ev.Kind == notify.KindRunSucceeded && lastFailed[ev.TaskName] {
			rec := *ev
			rec.Kind, rec.Severity, rec.IsFailure = notify.KindRunRecovered, notify.SevInfo, false
			r.deliver(ctx, &rec)
		}
		lastFailed[ev.TaskName] = ev.Run.IsFailure
	}
	return s.markOldRead(ctx)
}

// bellReplay is the in-app channel and routes, with a clock the replay sets
// to each event's time.
type bellReplay struct {
	ch     *inapp.Channel
	router *notify.Router
	clock  time.Time
}

func (s *seeder) newBellReplay() (*bellReplay, error) {
	body, err := render.LoadDefaultTemplate("inapp")
	if err != nil {
		return nil, err
	}
	renderer, err := render.NewTemplateRenderer("inapp", body, render.DefaultTitle, render.TemplateContext{})
	if err != nil {
		return nil, err
	}
	r := &bellReplay{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	coalescer := inapp.NewCoalescer(s.db, inapp.NewHub(1), func() time.Time { return r.clock }, inapp.CoalescerConfig{
		Window:        model.OrDefault(s.cfg.Notify.CoalesceWindow, 0),
		CoalesceLimit: s.cfg.Notify.CoalesceLimit,
	}, log)
	r.ch = inapp.New("inapp", renderer, coalescer)
	r.router = notify.NewRouter(configload.Resolve(s.cfg.Notify, render.TemplateContext{}).Rules, map[string]notify.Channel{"inapp": r.ch})
	return r, nil
}

// deliver does what the dispatcher does for the in-app channel: a success
// resets the task's coalescing, and routed events reach the bell.
func (r *bellReplay) deliver(ctx context.Context, ev *notify.Event) {
	if ev.Kind == notify.KindRunSucceeded {
		r.ch.ResetTask(ctx, ev.TaskName)
	}
	if len(r.router.Route(ev)) > 0 {
		_ = r.ch.Execute(ctx, ev)
	}
}

// markOldRead marks every bell row last seen before now-unreadFor as read.
func (s *seeder) markOldRead(ctx context.Context) error {
	cutoff := s.now.Add(-unreadFor)
	before := ""
	for {
		page, err := s.db.ListNotifications(ctx, 200, before)
		if err != nil || len(page) == 0 {
			return err
		}
		for _, n := range page {
			if n.ReadAt == nil && n.LastOccurredAt.Before(cutoff) {
				if _, err := s.db.MarkNotificationRead(ctx, n.ID, n.LastOccurredAt.Add(20*time.Minute)); err != nil {
					return err
				}
			}
		}
		before = page[len(page)-1].ID
	}
}
