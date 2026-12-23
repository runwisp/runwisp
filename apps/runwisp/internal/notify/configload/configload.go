// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package configload turns a parsed config.NotifyConfig into the notifier specs
// and routing rules notify.Service needs, so internal/config stays free of
// runtime types.
package configload

import (
	"slices"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/channel"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/render"
)

type ResolvedNotify struct {
	Notifiers []channel.NotifierSpec
	Rules     []notify.Rule
}

// Resolve builds the specs and rules. Secrets are already substituted and
// route-to-notifier references validated at config load.
func Resolve(cfg config.NotifyConfig, renderCtx render.TemplateContext) ResolvedNotify {
	specs := make([]channel.NotifierSpec, 0, len(cfg.Notifiers))
	for _, n := range cfg.Notifiers {
		specs = append(specs, channel.NotifierSpec{NotifierSpec: n, RenderContext: renderCtx})
	}

	rules := make([]notify.Rule, 0, len(cfg.Routes))
	for _, r := range cfg.Routes {
		rules = append(rules, compileRoute(r))
	}

	return ResolvedNotify{
		Notifiers: specs,
		Rules:     rules,
	}
}

func compileRoute(r config.NotificationRoute) notify.Rule {
	preds := make([]notify.Predicate, 0, 3)
	if r.MatchFailure {
		preds = append(preds, notify.MatchFailure())
	}
	if len(r.Kinds) > 0 {
		preds = append(preds, notify.MatchOutcomes(r.Kinds...))
	}
	if r.TaskGlob != "" {
		preds = append(preds, notify.MatchTaskGlob(r.TaskGlob))
	}
	return notify.Rule{
		Match:     notify.And(preds...),
		ActionIDs: slices.Clone(r.NotifierID),
	}
}
