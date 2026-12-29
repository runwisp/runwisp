// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"reflect"
	"slices"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/heartbeat"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runlog"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/runwisp/runwisp/apps/runwisp/internal/update"
)

// settingsApplier is the reconciler's SettingsHook: it swaps changed daemon-wide
// settings into the running subsystems. srv is set before any listener can
// deliver a reload.
type settingsApplier struct {
	svc         *daemonServices
	fingerprint string
	updates     *update.Checker
	heartbeat   *heartbeat.Pinger
	output      *runlog.OutputMirror
	srv         *server.Server
	noAuth      bool // RUNWISP_AUTH=off: API tokens are refused (checkAPITokensNeedAuth)
	// readFile reads template_path files; nil means os.ReadFile.
	readFile func(string) ([]byte, error)
}

// readNotifyTemplates reads every template_path, keyed by path. An unreadable
// file is reported and left out, so one that stays unreadable doesn't count as a
// change.
func readNotifyTemplates(cfg config.NotifyConfig, read func(string) ([]byte, error)) (map[string]string, error) {
	out := make(map[string]string)
	var errs []error
	for _, n := range cfg.Notifiers {
		if n.TemplatePath == "" {
			continue
		}
		body, err := read(n.TemplatePath)
		if err != nil {
			errs = append(errs, fmt.Errorf("read template %s: %w", n.TemplatePath, err))
			continue
		}
		out[n.TemplatePath] = string(body)
	}
	return out, errors.Join(errs...)
}

// prepare builds everything that can fail without touching live state. It returns
// the TOML keys this reload changes and the commit that applies exactly those.
// Notify is rebuilt only when its inputs changed, so other reloads leave
// coalescing windows and retries alone.
func (a *settingsApplier) prepare(old, updated *config.Config) ([]string, func(), error) {
	if err := checkAPITokensNeedAuth(a.noAuth, updated.Daemon); err != nil {
		return nil, nil, err
	}
	var keys []string
	var steps []func()
	set := func(changed bool, key string, apply func()) {
		if changed {
			keys = append(keys, key)
			steps = append(steps, apply)
		}
	}

	notifyChanged, swapNotify, err := a.prepareNotify(old, updated)
	if err != nil {
		return nil, nil, err
	}
	if swapNotify != nil {
		steps = append(steps, swapNotify)
	}

	// Applied by the notify rebuild and the daemon info refresh below.
	set(old.Daemon.Name != updated.Daemon.Name, "daemon.name", func() {})
	set(old.Daemon.ExternalURL != updated.Daemon.ExternalURL, "daemon.external_url", func() {})
	set(old.Daemon.CheckUpdates != updated.Daemon.CheckUpdates, "daemon.check_updates", func() {
		a.updates.SetEnabled(updated.Daemon.CheckUpdates)
	})
	set(old.Daemon.HeartbeatURL != updated.Daemon.HeartbeatURL, "daemon.heartbeat_url", func() {
		a.heartbeat.SetURL(updated.Daemon.HeartbeatURL)
	})
	set(old.Daemon.LogOutput != updated.Daemon.LogOutput, "daemon.log_output", func() {
		a.output.SetEnabled(updated.Daemon.LogOutput)
	})
	set(old.Daemon.ShutdownTimeout != updated.Daemon.ShutdownTimeout, "daemon.shutdown_timeout", func() {
		a.svc.TaskShutdownTimeout.Store(int64(updated.Daemon.ShutdownTimeout))
	})
	set(!slices.Equal(old.Daemon.TrustedProxies, updated.Daemon.TrustedProxies), "daemon.trusted_proxies", func() {
		if a.srv == nil {
			return
		}
		// Config already validated the CIDRs; an error here is a bug, not bad input.
		if err := a.srv.SetTrustedProxies(updated.Daemon.TrustedProxies); err != nil {
			slog.Error("Failed to apply reloaded trusted_proxies; keeping the previous set", "err", err)
		}
	})
	// Token values are secrets: only the key names are reported.
	applyTokens := func() {
		if a.srv != nil {
			a.srv.SetAPITokens(updated.Daemon.APITokens, updated.Daemon.ViewerAPITokens)
		}
	}
	set(!slices.Equal(old.Daemon.APITokens, updated.Daemon.APITokens), "daemon.api_tokens", applyTokens)
	set(!slices.Equal(old.Daemon.ViewerAPITokens, updated.Daemon.ViewerAPITokens), "daemon.viewer_api_tokens", applyTokens)
	set(old.Storage.MaxSize != updated.Storage.MaxSize, "storage.max_size", func() {
		a.svc.RetentionCleaner.SetMaxTotalSize(updated.Storage.MaxSize)
	})
	set(old.Storage.MinFreeSpace != updated.Storage.MinFreeSpace, "storage.min_free_space", func() {
		a.svc.Executor.SetMinFreeDisk(updated.Storage.MinFreeSpace)
	})
	set(old.Daemon.MaxAgents != updated.Daemon.MaxAgents, "daemon.max_agents", func() {
		a.svc.Executor.SetMaxAgents(updated.Daemon.MaxAgents)
	})
	if notifyChanged {
		keys = append(keys, "notifications")
	}

	return keys, func() {
		for _, step := range steps {
			step()
		}
		// Idempotent, so it isn't keyed.
		if a.srv != nil {
			a.srv.UpdateDaemonInfo(func(info *model.DaemonInfo) {
				info.Name = updated.Daemon.Name
				info.ExternalURL = updated.Daemon.ExternalURL
				info.ResolvedTimezone = updated.Scheduler.Timezone
				info.TimezoneSource = updated.Scheduler.Source
				info.CheckUpdates = updated.Daemon.CheckUpdates
			})
		}
	}, nil
}

// prepareNotify builds a replacement notification service when its inputs
// changed. changed covers settings and template bodies, but not the external URL
// and daemon name, which are baked in too. swap is nil when nothing needs
// rebuilding.
func (a *settingsApplier) prepareNotify(old, updated *config.Config) (changed bool, swap func(), err error) {
	read := a.readFile
	if read == nil {
		read = os.ReadFile
	}
	templates, readErr := readNotifyTemplates(updated.Notify, read)
	changed = !reflect.DeepEqual(old.Notify, updated.Notify) || !maps.Equal(a.svc.Notify.templates, templates)
	if !changed && old.Daemon.ExternalURL == updated.Daemon.ExternalURL && old.Daemon.Name == updated.Daemon.Name {
		return false, nil, nil
	}
	if readErr != nil {
		return false, nil, fmt.Errorf("notifications: %w", readErr)
	}
	next, err := initNotify(updated, templates, a.fingerprint, a.svc.DetectedURL, a.svc.BasePath, a.svc.Notify.Hub, a.svc.DB, a.svc.EventBus, slog.Default())
	if err != nil {
		return false, nil, fmt.Errorf("notifications: %w", err)
	}
	return changed, func() {
		a.svc.Notify.swap(next)
		a.svc.Notify.templates = templates
	}, nil
}
