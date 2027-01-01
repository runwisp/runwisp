// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync"
	"time"

	"log/slog"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/cronprobe"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
)

// Reconciler applies a `runwisp reload` or SIGHUP. Everything is loaded, validated
// and prepared before a live task is touched, so a rejected reload changes
// nothing. Added tasks get no catch-up and no run_on_start. One mutex keeps two
// reloads apart. A nil scheduler (station mode) skips the cron entries.
type Reconciler struct {
	source    config.Source
	registry  *TaskRegistry
	scheduler *Scheduler
	manager   TaskManager
	db        storage.RunRepository
	snapshot  *config.Snapshot
	settings  SettingsHook
	now       func() time.Time

	mu       sync.Mutex // serialises reloads
	baseline *config.Config

	// Both drive WatchCronHolds and are guarded by mu.
	cronProbe   func() cronprobe.State
	cronWatcher *cronHoldWatcher
}

// ReconcilerDeps wires a Reconciler. Baseline is the config the daemon booted
// with, replaced on every successful reload; Snapshot is re-pinned then, so
// config_stale is right. Settings may be nil.
type ReconcilerDeps struct {
	Source    config.Source
	Baseline  *config.Config
	Registry  *TaskRegistry
	Scheduler *Scheduler
	Manager   TaskManager
	DB        storage.RunRepository
	Snapshot  *config.Snapshot
	Settings  SettingsHook
	Now       func() time.Time
}

// SettingsHook prepares the daemon-wide side of a reload: notifiers, storage
// limits and the live [daemon] keys. It must change nothing itself; an error
// rejects the reload. It returns the changed TOML keys and the commit that applies
// them, which runs before the tasks change, so runs the reload starts already use
// the new settings and notifiers.
type SettingsHook func(old, updated *config.Config) (keys []string, commit func(), err error)

func NewReconciler(deps ReconcilerDeps) *Reconciler {
	return &Reconciler{
		source:    deps.Source,
		registry:  deps.Registry,
		scheduler: deps.Scheduler,
		manager:   deps.Manager,
		db:        deps.DB,
		snapshot:  deps.Snapshot,
		settings:  deps.Settings,
		now:       deps.Now,
		baseline:  deps.Baseline,
	}
}

// Reconcile brings the daemon in line with the config source and returns what
// changed. On an error (invalid config, a setting that needs a restart) the live
// set is untouched.
func (r *Reconciler) Reconcile() (model.ReloadResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	// The same load as at boot, trust check and env overrides included.
	newCfg, err := r.source.Load()
	if err != nil {
		return model.ReloadResult{}, reloadRejected(err)
	}

	if err := CheckNonReloadable(r.baseline, newCfg); err != nil {
		return model.ReloadResult{}, err
	}

	// Without a [daemon] timezone every load resolves the host zone. Keep the
	// boot's: a changed host zone needs a restart, not whichever reload comes
	// next.
	if newCfg.Scheduler.Source == config.TimezoneSourceSystem && r.baseline.Scheduler.Source == config.TimezoneSourceSystem {
		newCfg.Scheduler.Timezone = r.baseline.Scheduler.Timezone
	}

	var settings []string
	var newLoc *time.Location
	if newCfg.Scheduler.Timezone != r.baseline.Scheduler.Timezone {
		if newLoc, err = config.ResolveTimezone("daemon.timezone", newCfg.Scheduler.Timezone); err != nil {
			return model.ReloadResult{}, reloadRejected(err)
		}
		settings = append(settings, "daemon.timezone")
	}

	commitSettings := func() {}
	if r.settings != nil {
		keys, commit, err := r.settings(r.baseline, newCfg)
		if err != nil {
			return model.ReloadResult{}, reloadRejected(err)
		}
		settings, commitSettings = append(settings, keys...), commit
	}

	oldTasks := r.registry.Snapshot()
	newTasks := tasksByName(newCfg)
	diff := config.DiffTasks(oldTasks, newTasks)

	commitSettings()
	if newLoc != nil {
		r.manager.SetDaemonLocation(newLoc)
	}
	applyWarnings := r.apply(diff, oldTasks, newTasks)
	if newLoc != nil && r.scheduler != nil {
		// After apply, so it re-bases the new task set's entries.
		applyWarnings = append(applyWarnings, r.scheduler.SetLocation(newLoc, newTasks)...)
	}

	result := diff.ToResult()
	result.Settings = settings
	result.Warnings = append(config.Warnings(newCfg), applyWarnings...)

	r.baseline = newCfg
	r.snapshot.Refresh(r.source.Path(), newCfg, r.now())
	r.syncCronWatcher()

	slog.Info("Configuration reloaded",
		"added", len(result.Added), "removed", len(result.Removed), "changed", len(result.Changed),
		"settings", result.Settings)
	return result, nil
}

// WatchCronHolds releases held jobs when the operator retires cron, and holds them
// again before both fire if it comes back, without a reload. probe says whether a
// system cron daemon is live. It is asked only while the config reads a crontab,
// or every ordinary install would exec systemctl each minute. stop ends the watch
// for good.
func (r *Reconciler) WatchCronHolds(probe func() cronprobe.State) (stop func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cronProbe = probe
	r.syncCronWatcher()
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.cronProbe = nil
		r.syncCronWatcher()
	}
}

// syncCronWatcher starts or stops the watcher to match the baseline. The caller
// holds r.mu. A running one is replaced: the reload probed cron again, and a
// watcher remembering the old answer would miss a flip back to it.
func (r *Reconciler) syncCronWatcher() {
	if r.cronWatcher != nil {
		r.cronWatcher.stop()
		r.cronWatcher = nil
	}
	if state, readsCron := config.CronHold(r.baseline); readsCron && r.cronProbe != nil {
		w := &cronHoldWatcher{probe: r.cronProbe, last: state}
		w.refresh = func(state cronprobe.State) CronHoldChange {
			r.mu.Lock()
			defer r.mu.Unlock()
			if r.cronWatcher != w {
				return CronHoldChange{}
			}
			return r.refreshCronHolds(state)
		}
		w.start()
		r.cronWatcher = w
	}
}

// CronHoldChange lists the tasks RunWisp now schedules and those cron owns again.
type CronHoldChange struct {
	Released []string
	Held     []string
}

// refreshCronHolds applies a new cron-liveness answer to the live tasks. It is not
// a reload: runwisp.toml isn't read. Without it, retiring cron and forgetting to
// reload would leave jobs nobody runs. The caller holds r.mu.
func (r *Reconciler) refreshCronHolds(state cronprobe.State) CronHoldChange {
	updated, changed := config.WithCronHold(r.baseline, state)
	if len(changed) == 0 {
		return CronHoldChange{}
	}
	newTasks := tasksByName(updated)

	var out CronHoldChange
	for _, name := range changed {
		newTask, ok := newTasks[name]
		if !ok {
			continue
		}
		oldTask, ok := r.registry.Get(name)
		if !ok {
			// No longer registered; publishing it would bring it back.
			continue
		}
		// The same steps as applyChanged for a schedule change.
		// trackSchedulable stamps the catch-up anchor at the moment RunWisp takes
		// over the ticks.
		r.publishTask(newTask)
		r.trackSchedulable(oldTask, newTask)
		if r.scheduler != nil {
			r.rescheduleChanged(newTask)
		}
		if newTask.Held() {
			out.Held = append(out.Held, name)
		} else {
			out.Released = append(out.Released, name)
		}
	}

	// A hold flip changes which tasks are schedulable, so jitter is placed anew.
	if r.scheduler != nil && len(out.Held)+len(out.Released) > 0 {
		r.scheduler.RecomputeJitter(newTasks)
	}

	// Last, so Warnings answers from the holds now in force.
	r.baseline = updated
	return out
}

// Warnings are the live config's non-fatal findings, chiefly crontab jobs that
// include_cron skipped. A reload can change them.
func (r *Reconciler) Warnings() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return config.Warnings(r.baseline)
}

// apply removes, adds, changes and then restamps, an order that leaves no half
// state. It returns notices for the reload result.
func (r *Reconciler) apply(diff config.Diff, oldTasks, newTasks map[string]*model.Task) []string {
	for _, name := range diff.Removed {
		r.applyRemoved(name)
	}
	if len(diff.Removed) > 0 {
		// Forget the first-seen time, last run and pause of removed tasks. If one
		// comes back, catch-up would otherwise report its absence as missed. Its runs
		// stay.
		if err := r.db.ForgetTaskRegistrationsExcept(context.Background(), slices.Collect(maps.Keys(newTasks))); err != nil {
			slog.Warn("Failed to forget registrations of removed tasks", "err", err)
		}
	}
	for _, name := range diff.Added {
		r.applyAdded(newTasks[name])
	}
	var warnings []string
	for _, change := range diff.Changed {
		if w := r.applyChanged(change, oldTasks[change.Name], newTasks[change.Name]); w != "" {
			warnings = append(warnings, w)
		}
	}
	// Restamped tasks differ only in where they came from (`runwisp promote`), so
	// nothing is rescheduled or recycled.
	for _, name := range diff.Restamped {
		r.publishTask(newTasks[name])
	}

	// Restamps don't touch scheduling, so they don't move jitter slots.
	if r.scheduler != nil && (len(diff.Added) > 0 || len(diff.Removed) > 0 || len(diff.Changed) > 0) {
		r.scheduler.RecomputeJitter(newTasks)
	}
	// A pause the new config no longer allows is cleared: TOML wins.
	if r.scheduler != nil {
		warnings = append(warnings, r.scheduler.PrunePauses(newTasks)...)
	}
	return warnings
}

// applyRemoved lets cron runs in flight finish under the old definition; services
// are stopped.
func (r *Reconciler) applyRemoved(name string) {
	if r.scheduler != nil {
		r.scheduler.RemoveTask(name)
	}
	r.manager.RemoveTask(name)
	r.registry.Delete(name)
}

// applyAdded registers a new task without run_on_start or catch-up, which are
// boot-only.
func (r *Reconciler) applyAdded(task *model.Task) {
	// As at boot. A held task stamped now would report the hold as missed ticks
	// once it lifts; it gets its anchor from trackSchedulable instead.
	if task.Schedulable() {
		r.register(task, "added")
	}
	r.publishTask(task)

	if task.Kind.IsService() {
		// Does nothing for an autostart = false service, which is created stopped.
		if err := r.manager.StartServiceInstances(task.Name, model.TriggeredByService); err != nil {
			slog.Error("Failed to start instances for added service", "task", task.Name, "err", err)
		}
		return
	}
	if r.scheduler != nil && task.Schedulable() {
		if err := r.scheduler.AddTask(task); err != nil {
			slog.Warn("Failed to schedule added task", "task", task.Name, "err", err)
		}
	}
}

// applyChanged swaps in the new definition. Runs in flight keep the one they
// captured. A service is recycled only when the change reaches its process (see
// model.Task.SpawnDiffers) or its instance count. It returns a notice when the reload deliberately does
// less than an operator might expect.
func (r *Reconciler) applyChanged(change config.TaskChange, oldTask, newTask *model.Task) string {
	// Cancel the old instances before the definition flips, or the supervisor
	// keeps refilling them.
	if oldTask.Kind.IsService() && !newTask.Kind.IsService() {
		if err := r.manager.StopService(oldTask.Name); err != nil {
			slog.Warn("Failed to stop instances of de-serviced task", "task", oldTask.Name, "err", err)
		}
	}

	r.publishTask(newTask)
	r.trackSchedulable(oldTask, newTask)

	if r.scheduler != nil && (change.Has(config.ReasonSchedule) || change.Has(config.ReasonKind)) {
		r.rescheduleChanged(newTask)
	}

	if !newTask.Kind.IsService() {
		return r.autostartFlipWarning(oldTask, newTask)
	}
	if oldTask.Kind.IsService() {
		if oldTask.SpawnDiffers(newTask) || oldTask.Instances != newTask.Instances {
			r.recycleChangedService(newTask)
		}
		return r.autostartFlipWarning(oldTask, newTask)
	}
	// A task became a service. A reload never cancels a run in flight, so let
	// the old one drain and only start the new instances.
	r.startChangedService(newTask)
	return ""
}

// autostartFlipWarning names the autostart changes a reload doesn't act on:
//   - false→true on a service that stays stopped. The live supervisor is asked,
//     so one started by hand doesn't warn.
//   - false on a cron task that keeps firing, since autostart only pauses a task
//     when it is first registered.
func (r *Reconciler) autostartFlipWarning(oldTask, newTask *model.Task) string {
	if !newTask.Kind.IsService() {
		if r.scheduler == nil || oldTask.StartsPaused() || !newTask.StartsPaused() ||
			r.scheduler.IsPaused(newTask.Name) {
			return ""
		}
		return fmt.Sprintf("task %q has autostart = false but its schedule is not paused; autostart only applies when a task is first added; run 'runwisp pause %s' to pause it now",
			newTask.Name, newTask.Name)
	}
	if oldTask.Autostart || !newTask.Autostart {
		return ""
	}
	snap, ok := r.manager.ServiceSnapshot(newTask.Name)
	if !ok || snap.State != model.ServiceStopped {
		return ""
	}
	return fmt.Sprintf("service %q has autostart=true but is stopped; reload never starts a stopped service; run 'runwisp restart %s' to start it now",
		newTask.Name, newTask.Name)
}

// publishTask installs the definition in the registry (API, UI, TUI) and in the
// manager (new runs).
func (r *Reconciler) publishTask(task *model.Task) {
	r.registry.Set(task)
	r.manager.UpsertTask(task)
}

// rescheduleChanged re-adds the cron entry only if the schedule is RunWisp's to
// fire, so a task that just became held loses its entry.
func (r *Reconciler) rescheduleChanged(newTask *model.Task) {
	r.scheduler.RemoveTask(newTask.Name)
	if newTask.Schedulable() {
		if err := r.scheduler.AddTask(newTask); err != nil {
			slog.Warn("Failed to reschedule changed task", "task", newTask.Name, "err", err)
		}
	}
}

// trackSchedulable stamps the catch-up anchor when a task becomes schedulable,
// since from then on RunWisp owns its ticks. Without it, a crash before the next
// boot would leave that gap unseen.
//
// The reverse flip marks the registration unscheduled. That mark moves the anchor
// forward once the task is schedulable again, or the hold would count as missed.
func (r *Reconciler) trackSchedulable(oldTask, newTask *model.Task) {
	switch {
	case oldTask.Schedulable() && !newTask.Schedulable():
		if err := r.db.MarkTaskUnscheduled(context.Background(), newTask.Name); err != nil {
			slog.Warn("Failed to mark task as unscheduled", "task", newTask.Name, "err", err)
		}
	case !oldTask.Schedulable() && newTask.Schedulable():
		r.register(newTask, "newly scheduled")
	}
}

// register stamps the catch-up anchor at now. An existing row keeps its pause, and
// its anchor moves only if the task was marked unscheduled. A new autostart =
// false task starts paused: the insert stores that, so only the scheduler's copy
// is set here, before the caller adds the cron entry.
func (r *Reconciler) register(task *model.Task, what string) {
	ctx := context.Background()
	now := r.now()
	paused := task.StartsPaused()
	inserted, err := r.db.EnsureTaskRegistered(ctx, task.Name, now, paused)
	if err != nil {
		slog.Warn("Failed to register "+what+" task for catch-up tracking", "task", task.Name, "err", err)
		return
	}
	if !inserted {
		if err := r.db.AdvanceTaskRegistrationAnchor(ctx, task.Name, now); err != nil {
			slog.Warn("Failed to advance catch-up anchor for "+what+" task", "task", task.Name, "err", err)
		}
		return
	}
	if paused && r.scheduler != nil {
		r.scheduler.adoptPause(task.Name, now)
	}
}

// recycleChangedService never revives a stopped service and never clears a FATAL
// instance: a reload is not a restart.
func (r *Reconciler) recycleChangedService(newTask *model.Task) {
	if err := r.manager.RecycleServiceInstances(newTask.Name); err != nil {
		slog.Error("Failed to recycle changed service", "task", newTask.Name, "err", err)
	}
}

// startChangedService starts a task that just became a service, leaving a run of
// the old definition alone.
func (r *Reconciler) startChangedService(newTask *model.Task) {
	if err := r.manager.StartServiceInstances(newTask.Name, model.TriggeredByService); err != nil {
		slog.Error("Failed to start instances for newly-serviced task", "task", newTask.Name, "err", err)
	}
}

// tasksByName's pointers alias cfg.Tasks: treat them as read-only.
func tasksByName(cfg *config.Config) map[string]*model.Task {
	out := make(map[string]*model.Task, len(cfg.Tasks))
	for i := range cfg.Tasks {
		t := &cfg.Tasks[i]
		out[t.Name] = t
	}
	return out
}

// CheckNonReloadable rejects a change to a restart-only [daemon] key: TLS and the
// metrics listener are bound once at boot. Exported for the test that every
// [daemon] key is either restart-only or applied by the SettingsHook.
func CheckNonReloadable(old, updated *config.Config) error {
	o, n := restartOnly(old.Daemon), restartOnly(updated.Daemon)
	switch {
	case o.TLS != n.TLS || o.TLSCert != n.TLSCert || o.TLSKey != n.TLSKey:
		return nonReloadableErr("[daemon] tls")
	case o.MetricsEnabled != n.MetricsEnabled || o.MetricsListen != n.MetricsListen:
		return nonReloadableErr("[daemon] metrics")
	case !reflect.DeepEqual(o, n):
		return nonReloadableErr("[daemon]")
	}
	return nil
}

// restartOnly zeroes the [daemon] keys a reload applies live. A new key is
// restart-only until it is zeroed here and applied by settingsApplier.prepare in
// cmd/runwisp; TestReloadCoversEveryDaemonKey holds the two in step.
func restartOnly(d config.Daemon) config.Daemon {
	d.ShutdownTimeout = 0
	d.Name = ""
	d.ExternalURL = ""
	d.CheckUpdates = false
	d.MaxAgents = 0
	d.HeartbeatURL = ""
	d.LogOutput = false
	d.TrustedProxies = nil
	d.APITokens = nil
	d.ViewerAPITokens = nil
	return d
}

var ErrRestartRequired = errors.New("requires `runwisp restart`")

func nonReloadableErr(section string) error {
	return reloadRejected(fmt.Errorf("%s changed; %w", section, ErrRestartRequired))
}

// reloadRejected says what every rejection has in common, so the CLI, the TUI
// and the web UI all show it.
func reloadRejected(err error) error {
	return fmt.Errorf("reload rejected, still on the old config: %w", err)
}
