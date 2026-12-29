// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/crashguard"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/channel"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/channel/inapp"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/coalesce"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/configload"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/render"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
)

// liveNotify owns the running notify.Service and swaps it on reload. The in-app
// Hub outlives every swap, so open notification streams stay attached.
type liveNotify struct {
	Hub *inapp.Hub

	mu      sync.Mutex
	service *notify.Service // nil when nothing is configured
	stopped bool

	// templates holds the template_path bodies the current service was built from, so
	// a reload notices an edited template. The reconciler serialises writes.
	templates map[string]string

	// retiring tracks replaced services that are still draining, so Stop can wait for
	// them. shutdownCtx cuts their retries when Stop begins; cancelRetire cuts their
	// drain when the shutdown deadline passes.
	retiring      sync.WaitGroup
	shutdownCtx   context.Context
	beginShutdown context.CancelFunc
	retireCtx     context.Context
	cancelRetire  context.CancelFunc
}

func newLiveNotify() *liveNotify {
	l := &liveNotify{Hub: inapp.NewHub(32)}
	l.shutdownCtx, l.beginShutdown = context.WithCancel(context.Background())
	l.retireCtx, l.cancelRetire = context.WithCancel(context.Background())
	return l
}

// swap starts next (nil means no notifications) and retires the old service,
// which drains in the background. next subscribes before the old one detaches, so
// an event in between may be delivered twice but none is dropped. After Stop,
// swap is a no-op.
func (l *liveNotify) swap(next *notify.Service) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped {
		return
	}
	if next != nil {
		next.Start(context.Background())
	}
	old := l.service
	l.service = next
	if old != nil {
		old.Detach()
		l.retiring.Go(func() {
			defer crashguard.Guard()
			defer context.AfterFunc(l.shutdownCtx, old.CutRetries)()
			old.Stop(l.retireCtx)
		})
	}
}

// Stop shuts down the current service and waits for any still draining.
// Deliveries get their current attempt but no retries, and at ctx's deadline they
// are cancelled. Nil-safe.
func (l *liveNotify) Stop(ctx context.Context) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.stopped = true
	svc := l.service
	l.mu.Unlock()

	l.beginShutdown()
	defer context.AfterFunc(ctx, l.cancelRetire)()
	if svc != nil {
		svc.CutRetries()
		svc.Stop(ctx)
	}
	l.retiring.Wait()
}

// initNotify builds but does not start the notification service. templates holds
// the template_path bodies, detected the link base when external_url is unset
// (nil disables that). Returns nil when there are no notifiers and no routes.
func initNotify(
	cfg *config.Config,
	templates map[string]string,
	fingerprint string,
	detected *detectedURL,
	basePath string,
	hub *inapp.Hub,
	db *storage.SQLiteDatabase,
	bus *events.Bus,
	logger *slog.Logger,
) (*notify.Service, error) {
	notifyCfg := cfg.Notify
	inappWanted := routesReferenceInapp(notifyCfg.Routes)
	if len(notifyCfg.Notifiers) == 0 && len(notifyCfg.Routes) == 0 && !inappWanted {
		return nil, nil
	}

	renderCtx := render.TemplateContext{
		ExternalURL: externalURLFor(cfg, detected, basePath),
		Name:        cfg.Daemon.Name,
		Fingerprint: fingerprint,
		OutputTail:  render.NewOutputTail(),
	}
	resolved := configload.Resolve(notifyCfg, renderCtx)
	for i, n := range notifyCfg.Notifiers {
		resolved.Notifiers[i].Template = templates[n.TemplatePath]
	}

	// The server's notification routes still answer from the persistent repo, and the
	// Hub stays attached for a later reload.
	if len(resolved.Notifiers) == 0 && len(resolved.Rules) == 0 {
		return nil, nil
	}

	if override := backoffOverride(notifyCfg.RetryBudget, logger); override != nil {
		for i := range resolved.Notifiers {
			t := override()
			resolved.Notifiers[i].Transport = t
			// SMTP and sendmail don't go through Transport, so without this retry_budget
			// silently has no effect on them.
			resolved.Notifiers[i].Backoff = t.Backoff
		}
	}

	channels := make([]notify.Channel, 0, len(resolved.Notifiers)+1)

	var inappCh *inapp.Channel
	if inappWanted {
		coalescerCfg := inapp.CoalescerConfig{
			// nil and zero fall back to the coalescer's default window: "0s" only disables
			// outbound coalescing.
			Window:        model.OrDefault(notifyCfg.CoalesceWindow, 0),
			CoalesceLimit: notifyCfg.CoalesceLimit,
		}
		coalescer := inapp.NewCoalescer(db, hub, time.Now, coalescerCfg, logger)

		inappRenderer, err := buildInappRenderer()
		if err != nil {
			return nil, err
		}

		inappCh = inapp.New("inapp", inappRenderer, coalescer)
		channels = append(channels, inappCh)
	}

	// On unless coalesce_window = "0s". An omitted window gets coalesce.New's own
	// default.
	outboundCoalesce := notifyCfg.CoalesceWindow == nil || *notifyCfg.CoalesceWindow > 0
	coalesceCfg := coalesce.Config{
		Window:        model.OrDefault(notifyCfg.CoalesceWindow, 0),
		CoalesceLimit: notifyCfg.CoalesceLimit,
	}

	// Computed before the outbound channels, so a coalesce-wrapped one can report its
	// asynchronous window-close failures through it too.
	var failureSink notify.SyntheticIngester
	if inappCh != nil {
		failureSink = inappCh
	}

	outbound, err := buildOutboundChannels(resolved.Notifiers, outboundCoalesce, coalesceCfg, logger, failureSink)
	if err != nil {
		return nil, err
	}
	channels = append(channels, outbound...)

	retentionFn := buildRetentionFn(db, notifyCfg, logger)

	return notify.New(notify.Config{
		Bus:           bus,
		Channels:      channels,
		Rules:         resolved.Rules,
		FailureSink:   failureSink,
		Logger:        logger,
		RetentionFn:   retentionFn,
		PrevRunFailed: db.PreviousRunFailed,
	}), nil
}

// backoffOverride shrinks the outbound retry budget when retry_budget is set. It
// builds a transport per channel, so per-channel Body429Fn still applies.
func backoffOverride(d time.Duration, logger *slog.Logger) func() *notify.HTTPProvider {
	if d <= 0 {
		return nil
	}
	logger.Info("notify backoff overridden via retry_budget", "max_elapsed", d)
	return func() *notify.HTTPProvider {
		t := notify.NewHTTPProvider()
		bo := t.Backoff
		bo.MaxElapsedTime = d
		if bo.InitialInterval > d {
			bo.InitialInterval = d / 4
		}
		if bo.MaxInterval > d {
			bo.MaxInterval = d
		}
		t.Backoff = bo
		// The retry loop checks the budget only between attempts, so one hanging request
		// must not be allowed to outlive it.
		if t.Client.Timeout > d {
			t.Client.Timeout = d
		}
		return t
	}
}

func routesReferenceInapp(routes []config.NotificationRoute) bool {
	return slices.ContainsFunc(routes, func(r config.NotificationRoute) bool {
		return slices.Contains(r.NotifierID, "inapp")
	})
}

func buildInappRenderer() (render.Renderer, error) {
	body, err := render.LoadDefaultTemplate("inapp")
	if err != nil {
		return nil, fmt.Errorf("load inapp template: %w", err)
	}
	return render.NewTemplateRenderer("inapp", body, render.DefaultTitle, render.TemplateContext{})
}

func buildOutboundChannels(specs []channel.NotifierSpec, outboundCoalesce bool, coalesceCfg coalesce.Config, logger *slog.Logger, failureSink notify.SyntheticIngester) ([]notify.Channel, error) {
	channels := make([]notify.Channel, 0, len(specs))
	for _, spec := range specs {
		ch, err := channel.Build(spec)
		if err != nil {
			return nil, fmt.Errorf("build notifier %q: %w", spec.ID, err)
		}
		if outboundCoalesce {
			ch = coalesce.New(ch, coalesceCfg, time.Now, logger, failureSink)
		}
		channels = append(channels, ch)
	}
	return channels, nil
}

func buildRetentionFn(repo storage.NotificationRepository, cfg config.NotifyConfig, logger *slog.Logger) func(context.Context) {
	keep := cfg.KeepNotifications
	age := cfg.KeepFor
	if keep <= 0 && age <= 0 {
		return nil
	}
	return func(ctx context.Context) {
		if keep > 0 {
			if _, err := repo.PruneNotificationsByCount(ctx, keep); err != nil {
				logger.Warn("notify retention: prune by count failed", "error", err)
			}
		}
		if age > 0 {
			if _, err := repo.PruneNotificationsByAge(ctx, age); err != nil {
				logger.Warn("notify retention: prune by age failed", "error", err)
			}
		}
	}
}
