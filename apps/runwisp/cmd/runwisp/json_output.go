// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// jsonSchemaVersion versions every --json document. Only additive changes are
// allowed; bump it if a field is removed or its meaning changes.
const jsonSchemaVersion = 1

// writeJSON is the single stdout sink for --json, so stdout stays one valid
// document.
func writeJSON(w io.Writer, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if _, err := w.Write(b); err != nil {
		return err
	}
	_, err = io.WriteString(w, "\n")
	return err
}

// taskKindString turns model.KindTask ("") into an explicit "task".
func taskKindString(k model.TaskKind) string {
	if k.IsService() {
		return string(model.KindService)
	}
	return "task"
}

// --- status ---------------------------------------------------------------

type statusJSONDoc struct {
	SchemaVersion     int              `json:"schemaVersion"`
	Healthy           bool             `json:"healthy"`
	Error             string           `json:"error,omitempty"`
	Version           string           `json:"version,omitempty"`
	Port              int              `json:"port,omitempty"`
	ExternalURL       string           `json:"externalUrl,omitempty"`
	ExternalURLSource string           `json:"externalUrlSource,omitempty"`
	SchedulingActive  bool             `json:"schedulingActive"`
	ConfigStale       bool             `json:"configStale"`
	ConfigWarnings    []string         `json:"configWarnings,omitempty"`
	ResolvedTimezone  string           `json:"resolvedTimezone,omitempty"`
	TimezoneSource    string           `json:"timezoneSource,omitempty"`
	System            *statusSystem    `json:"system,omitempty"`
	Tasks             []statusTaskJSON `json:"tasks"`
}

// statusSystem leaves out the usage percentages of model.SystemStats, which
// change on every call.
type statusSystem struct {
	Version  string `json:"version"`
	Uptime   string `json:"uptime"`
	CPUCores int    `json:"cpuCores"`
	Host     string `json:"host"`
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	Name     string `json:"name"`
	WorkDir  string `json:"workDir"`
}

type statusTaskJSON struct {
	Name          string     `json:"name"`
	Kind          string     `json:"kind"`
	Cron          string     `json:"cron,omitempty"`
	ManualTrigger bool       `json:"manualTrigger"`
	Source        string     `json:"source,omitempty"`
	SourceFile    string     `json:"sourceFile,omitempty"`
	HeldBy        string     `json:"heldBy,omitempty"`
	NextRunAt     *time.Time `json:"nextRunAt,omitempty"`
	PausedAt      *time.Time `json:"pausedAt,omitempty"`
	// Service is omitted for tasks.
	Service *model.ServiceStatus `json:"service,omitempty"`
	LastRun *lastRunJSON         `json:"lastRun"`
}

// lastRunJSON precomputes failed and missed, so an agent needn't know the
// end-reason taxonomy. failed follows the task's `failures` policy and excludes
// missed.
type lastRunJSON struct {
	ID          string     `json:"id"`
	Status      string     `json:"status"`
	EndReason   *string    `json:"endReason,omitempty"`
	ExitCode    *int       `json:"exitCode,omitempty"`
	TriggeredBy string     `json:"triggeredBy"`
	StartedAt   *time.Time `json:"startedAt,omitempty"`
	EndedAt     *time.Time `json:"endedAt,omitempty"`
	DurationMS  *int64     `json:"durationMs,omitempty"`
	Failed      bool       `json:"failed"`
	Missed      bool       `json:"missed"`
}

func newStatusSystem(s *model.SystemStats) *statusSystem {
	if s == nil {
		return nil
	}
	return &statusSystem{
		Version:  s.Version,
		Uptime:   s.Uptime,
		CPUCores: s.CPUCores,
		Host:     s.Host,
		OS:       s.OS,
		Arch:     s.Arch,
		Name:     s.Name,
		WorkDir:  s.WorkDir,
	}
}

func newStatusTaskJSON(tr model.TaskResponse, last *model.Run) statusTaskJSON {
	st := statusTaskJSON{
		Name:          tr.Name,
		Kind:          taskKindString(tr.Kind),
		Cron:          tr.Cron,
		ManualTrigger: tr.ManualTrigger,
		Source:        string(tr.Source),
		SourceFile:    tr.SourceFile,
		HeldBy:        string(tr.HeldBy),
		NextRunAt:     tr.NextRunAt,
		PausedAt:      tr.PausedAt,
		Service:       tr.Service,
	}
	if last != nil {
		lr := newLastRunJSON(last)
		st.LastRun = &lr
	}
	return st
}

func runOutcome(r *model.Run) (endReason *string, failed bool, durationMS *int64) {
	if r.EndReason != nil {
		reason := string(*r.EndReason)
		endReason = &reason
		// missed has its own field, so keep it out of failed.
		failed = r.IsFailure && *r.EndReason != model.ReasonMissed
	}
	if d, ok := r.Duration(); ok {
		ms := d.Milliseconds()
		durationMS = &ms
	}
	return endReason, failed, durationMS
}

func newLastRunJSON(r *model.Run) lastRunJSON {
	lr := lastRunJSON{
		ID:          r.ID,
		Status:      string(r.Status),
		ExitCode:    r.Exit,
		TriggeredBy: string(r.TriggeredBy),
		StartedAt:   r.StartedAt,
		EndedAt:     r.EndedAt,
	}
	lr.EndReason, lr.Failed, lr.DurationMS = runOutcome(r)
	if r.EndReason != nil {
		lr.Missed = *r.EndReason == model.ReasonMissed
	}
	return lr
}

// --- run -------------------------------------------------------------------

// runJSONDoc is the one document `runwisp run --json` writes to stdout, once the
// run ended (or was triggered, under --detach). failed is the run's classified
// failure bit.
type runJSONDoc struct {
	SchemaVersion int    `json:"schemaVersion"`
	Task          string `json:"task"`
	// Error is set only when the run never reached a terminal state. The identity
	// fields below are then omitted; on a real run they are always populated.
	Error     string  `json:"error,omitempty"`
	RunID     string  `json:"runId,omitempty"`
	Status    string  `json:"status,omitempty"`
	EndReason *string `json:"endReason,omitempty"`
	// ExitCode is absent in the error document and until the run has ended.
	ExitCode    *int       `json:"exitCode,omitempty"`
	TriggeredBy string     `json:"triggeredBy,omitempty"`
	StartedAt   *time.Time `json:"startedAt,omitempty"`
	EndedAt     *time.Time `json:"endedAt,omitempty"`
	DurationMS  *int64     `json:"durationMs,omitempty"`
	Failed      bool       `json:"failed"`
}

// newExecErrorJSONDoc is the document for a run that never reached a terminal
// state, so an agent learns of the failure from stdout.
func newExecErrorJSONDoc(taskName string, err error) runJSONDoc {
	return runJSONDoc{
		SchemaVersion: jsonSchemaVersion,
		Task:          taskName,
		Error:         err.Error(),
	}
}

func newExecJSONDoc(taskName string, r *model.Run) runJSONDoc {
	doc := runJSONDoc{
		SchemaVersion: jsonSchemaVersion,
		Task:          taskName,
		RunID:         r.ID,
		Status:        string(r.Status),
		ExitCode:      r.Exit,
		TriggeredBy:   string(r.TriggeredBy),
		StartedAt:     r.StartedAt,
		EndedAt:       r.EndedAt,
	}
	doc.EndReason, doc.Failed, doc.DurationMS = runOutcome(r)
	return doc
}

// --- list ------------------------------------------------------------------

// listJSONDoc is the config plus each service's live state when a daemon
// answers. Last-run state lives in `status --json`.
type listJSONDoc struct {
	SchemaVersion int    `json:"schemaVersion"`
	Error         string `json:"error,omitempty"`
	// DaemonAnswered false means Tasks is the config alone.
	DaemonAnswered bool           `json:"daemonAnswered"`
	Tasks          []listTaskJSON `json:"tasks"`
}

type listTaskJSON struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Schedule  string `json:"schedule"`
	Instances int    `json:"instances,omitempty"`
	// MaxConcurrent and OnOverlap are pointers so services omit them: the config
	// rejects both keys there. ManualTrigger applies to both kinds.
	MaxConcurrent *int    `json:"maxConcurrent,omitempty"`
	OnOverlap     *string `json:"onOverlap,omitempty"`
	ManualTrigger bool    `json:"manualTrigger"`
	Source        string  `json:"source,omitempty"`
	SourceFile    string  `json:"sourceFile,omitempty"`
	HeldBy        string  `json:"heldBy,omitempty"`
	Description   string  `json:"description,omitempty"`
	// State is omitted for tasks and when no daemon answered.
	State string `json:"state,omitempty"`
	// NextRunAt and PausedAt need a daemon too.
	NextRunAt *time.Time `json:"nextRunAt,omitempty"`
	PausedAt  *time.Time `json:"pausedAt,omitempty"`
}

func newListTaskJSON(tr model.TaskResponse) listTaskJSON {
	t := tr.Task
	lt := listTaskJSON{
		Name:          t.Name,
		Kind:          taskKindString(t.Kind),
		Schedule:      t.Cron,
		Source:        string(t.Source),
		SourceFile:    t.SourceFile,
		HeldBy:        string(t.HeldBy),
		Description:   t.Description,
		ManualTrigger: t.ManualTrigger,
		NextRunAt:     tr.NextRunAt,
		PausedAt:      tr.PausedAt,
	}
	if t.Kind.IsService() {
		lt.Instances = t.Instances
		if tr.Service != nil {
			lt.State = tr.Service.State
		}
	} else {
		mc := t.MaxConcurrent
		lt.MaxConcurrent = &mc
		onOverlap := string(t.OnOverlap)
		lt.OnOverlap = &onOverlap
	}
	return lt
}

// --- validate --------------------------------------------------------------

// validateJSONDoc is emitted on failure too, with valid=false.
type validateJSONDoc struct {
	SchemaVersion  int           `json:"schemaVersion"`
	Valid          bool          `json:"valid"`
	ConfigPath     string        `json:"configPath"`
	Timezone       string        `json:"timezone,omitempty"`
	TimezoneSource string        `json:"timezoneSource,omitempty"`
	Tasks          int           `json:"tasks"`
	Services       int           `json:"services"`
	Warnings       []messageJSON `json:"warnings"`
	Errors         []messageJSON `json:"errors"`
	// Notes are recommendations, not problems; present only when one applies.
	Notes []messageJSON `json:"notes,omitempty"`
	// Schedules is present only with --explain.
	Schedules []scheduleJSON `json:"schedules,omitempty"`
}

// scheduleJSON is one task's `validate --explain` entry, with firings in the zone
// the scheduler uses.
type scheduleJSON struct {
	Task        string `json:"task"`
	Cron        string `json:"cron"`
	Timezone    string `json:"timezone"`
	Description string `json:"description"`
	Jitter      string `json:"jitter,omitempty"`
	// FromStart is an @every schedule, counted from when the daemon registers the
	// task, so Next is empty.
	FromStart bool         `json:"fromStart,omitempty"`
	Next      []firingJSON `json:"next"`
}

// firingJSON is one upcoming tick. DSTShifted: the wall time doesn't exist that
// day, so the run lands at the first valid instant after it. DSTSkipped: a
// fall-back repeat the scheduler drops.
type firingJSON struct {
	At         string `json:"at"`
	DSTShifted bool   `json:"dstShifted,omitempty"`
	DSTSkipped bool   `json:"dstSkipped,omitempty"`
}

// messageJSON is a validation error or warning. Key, line and column are set only
// for parse errors, where the config layer knows the position.
type messageJSON struct {
	Message string `json:"message"`
	Key     string `json:"key,omitempty"`
	Line    int    `json:"line,omitempty"`
	Column  int    `json:"column,omitempty"`
}

func messagesFromStrings(ss []string) []messageJSON {
	out := make([]messageJSON, 0, len(ss))
	for _, s := range ss {
		out = append(out, messageJSON{Message: s})
	}
	return out
}

func messageFromError(err error) messageJSON {
	m := messageJSON{Message: err.Error()}
	if located, ok := errors.AsType[*config.LocatedError](err); ok {
		m.Key = located.Key
		m.Line = located.Line
		m.Column = located.Column
	}
	return m
}

// messagesFromError yields one entry per problem in a joined error, so `validate
// --json` reports every location.
func messagesFromError(err error) []messageJSON {
	if multi, ok := err.(interface{ Unwrap() []error }); ok {
		if errs := multi.Unwrap(); len(errs) > 0 {
			out := make([]messageJSON, 0, len(errs))
			for _, e := range errs {
				out = append(out, messageFromError(e))
			}
			return out
		}
	}
	return []messageJSON{messageFromError(err)}
}
