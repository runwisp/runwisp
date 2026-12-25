// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"cmp"
	"reflect"
	"slices"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// ChangeReason names one way two definitions of a task differ. The reconciler
// uses it to choose between rescheduling a cron entry, recycling a service, or
// neither.
type ChangeReason string

const (
	// ReasonSchedule: the cron expression, timezone or cron hold changed.
	ReasonSchedule ChangeReason = "schedule"
	ReasonKind     ChangeReason = "kind"
	// ReasonCommand: what the task runs, or how (working dir, shell, umask,
	// user).
	ReasonCommand ChangeReason = "command"
	// ReasonEnv: environment or secrets, inline or from a file.
	ReasonEnv ChangeReason = "env"
	// ReasonSettings: anything else (policies, retention, limits).
	ReasonSettings ChangeReason = "settings"
)

type TaskChange struct {
	Name    string
	Reasons []ChangeReason
}

func (c TaskChange) Has(r ChangeReason) bool {
	return slices.Contains(c.Reasons, r)
}

type Diff struct {
	Added   []string
	Removed []string
	Changed []TaskChange
	// Restamped names tasks whose definition is identical but whose provenance
	// changed, e.g. after `runwisp promote`. The live set must pick up the new
	// Source, but nothing may be rescheduled or recycled.
	Restamped []string
}

// IsEmpty ignores Restamped: nothing the operator runs has changed.
func (d Diff) IsEmpty() bool {
	return len(d.Added) == 0 && len(d.Removed) == 0 && len(d.Changed) == 0
}

// DiffTasks compares two resolved task sets. It is pure and its output is
// sorted. Defaults are merged before it runs, so a [defaults] edit shows up on
// every task it touches.
func DiffTasks(old, updated map[string]*model.Task) Diff {
	var d Diff

	for name, newTask := range updated {
		oldTask, existed := old[name]
		if !existed {
			d.Added = append(d.Added, name)
			continue
		}
		if reasons := changeReasons(oldTask, newTask); len(reasons) > 0 {
			d.Changed = append(d.Changed, TaskChange{Name: name, Reasons: reasons})
			continue
		}
		if oldTask.Source != newTask.Source || oldTask.SourceFile != newTask.SourceFile {
			d.Restamped = append(d.Restamped, name)
		}
	}

	for name := range old {
		if _, stillThere := updated[name]; !stillThere {
			d.Removed = append(d.Removed, name)
		}
	}

	slices.Sort(d.Added)
	slices.Sort(d.Removed)
	slices.Sort(d.Restamped)
	slices.SortFunc(d.Changed, func(a, b TaskChange) int { return cmp.Compare(a.Name, b.Name) })
	return d
}

// changeReasons returns nil when only provenance differs; DiffTasks records
// that as Restamped.
func changeReasons(oldTask, newTask *model.Task) []ChangeReason {
	if sameDefinition(oldTask, newTask) {
		return nil
	}

	var reasons []ChangeReason
	// HeldBy decides whether the cron entry exists at all, so a flip has to take
	// the reconciler's reschedule path.
	if oldTask.Cron != newTask.Cron || oldTask.Timezone != newTask.Timezone ||
		oldTask.HeldBy != newTask.HeldBy {
		reasons = append(reasons, ReasonSchedule)
	}
	if oldTask.Kind != newTask.Kind {
		reasons = append(reasons, ReasonKind)
	}
	if commandChanged(oldTask, newTask) {
		reasons = append(reasons, ReasonCommand)
	}
	if envChanged(oldTask, newTask) {
		reasons = append(reasons, ReasonEnv)
	}
	// Never report a real difference as a no-op.
	if len(reasons) == 0 {
		reasons = append(reasons, ReasonSettings)
	}
	return reasons
}

// sameDefinition ignores provenance (Source and SourceFile), which changes
// without changing what runs. HeldBy is deliberately compared: masking it would
// make retiring cron and reloading a no-op, and the jobs just handed over would
// silently never run. The structs are copied so the caller's config isn't
// mutated.
func sameDefinition(oldTask, newTask *model.Task) bool {
	a, b := *oldTask, *newTask
	a.Source, b.Source = model.SourceNative, model.SourceNative
	a.SourceFile, b.SourceFile = "", ""
	return reflect.DeepEqual(&a, &b)
}

func commandChanged(oldTask, newTask *model.Task) bool {
	return oldTask.Run != newTask.Run ||
		oldTask.Shell != newTask.Shell ||
		oldTask.WorkingDir != newTask.WorkingDir ||
		oldTask.Umask != newTask.Umask ||
		oldTask.RunUser != newTask.RunUser ||
		oldTask.MaxMemoryValue() != newTask.MaxMemoryValue() ||
		oldTask.MaxCPUsValue() != newTask.MaxCPUsValue() ||
		!reflect.DeepEqual(oldTask.ExecutionDef, newTask.ExecutionDef) ||
		!reflect.DeepEqual(oldTask.Agent, newTask.Agent) ||
		!reflect.DeepEqual(oldTask.Parameters, newTask.Parameters)
}

func envChanged(oldTask, newTask *model.Task) bool {
	return oldTask.EnvBase != newTask.EnvBase ||
		oldTask.EnvFile != newTask.EnvFile ||
		oldTask.SecretsFile != newTask.SecretsFile ||
		!reflect.DeepEqual(oldTask.Env, newTask.Env) ||
		!reflect.DeepEqual(oldTask.Secrets, newTask.Secrets)
}

func (d Diff) ToResult() model.ReloadResult {
	res := model.ReloadResult{
		Added:   d.Added,
		Removed: d.Removed,
	}
	for _, c := range d.Changed {
		reasons := make([]string, len(c.Reasons))
		for i, r := range c.Reasons {
			reasons[i] = string(r)
		}
		res.Changed = append(res.Changed, model.ReloadTaskChange{Name: c.Name, Reasons: reasons})
	}
	return res
}
