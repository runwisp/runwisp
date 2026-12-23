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

// jsonSchemaVersion identifies the shape of every --json document RunWisp's
// read commands emit. Agents branch on it to trust the fields below. It is a
// compatibility promise: once shipped, only additive changes are allowed —
// bump it if a field is ever removed or its meaning changes.
const jsonSchemaVersion = 1

// writeJSON marshals v as an indented JSON document with a trailing newline.
// It is the single stdout sink for every --json code path, so stdout stays a
// single valid JSON document and nothing else.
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

// taskKindString normalizes model.KindTask ("") to the explicit "task" so the
// JSON always carries a concrete kind an agent can switch on.
func taskKindString(k model.TaskKind) string {
	if k.IsService() {
		return string(model.KindService)
	}
	return "task"
}

// --- status ---------------------------------------------------------------

// statusJSONDoc is the machine-readable form of `runwisp status`. It is the
// live snapshot: daemon reachability, a system summary, and every task with
// its last run. See statusTaskJSON / lastRunJSON.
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

// statusSystem is a curated subset of model.SystemStats — the identity and
// resource fields an operator or agent branches on, without the churny
// percentages that would make golden output non-deterministic.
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
	// Service is the supervisor's view of a service (state, instance counts);
	// omitted for tasks.
	Service *model.ServiceStatus `json:"service,omitempty"`
	LastRun *lastRunJSON         `json:"lastRun"`
}

// lastRunJSON is the most recent run of a task. failed/missed are precomputed
// so an agent never has to know RunWisp's end-reason taxonomy: failed is the
// run's classified failure bit (the task's `failures` policy) with missed
// excluded, and missed is the single ReasonMissed value.
type lastRunJSON struct {
	ID          string     `json:"id"`
	Status      string     `json:"status"`
	EndReason   *string    `json:"endReason,omitempty"`
	ExitCode    int        `json:"exitCode"`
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

// runOutcome derives the EndReason/Failed/DurationMS fields lastRunJSON and
// runJSONDoc both compute from a run's terminal (or not-yet-terminal) state.
func runOutcome(r *model.Run) (endReason *string, failed bool, durationMS *int64) {
	if r.EndReason != nil {
		reason := string(*r.EndReason)
		endReason = &reason
		// missed is surfaced as its own field, so keep it out of failed (mirrors
		// the stats "failed" tile, which also excludes missed).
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
		ExitCode:    r.ExitCode,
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

// runJSONDoc is the machine-readable outcome of `runwisp run --json`: the one
// document written to stdout once the run reaches a terminal state (or is
// triggered, under --detach). Live log lines are diverted to stderr so stdout
// stays a single JSON document. failed is precomputed (the run's classified
// failure bit) so an agent branches on one boolean without knowing the
// end-reason taxonomy.
type runJSONDoc struct {
	SchemaVersion int    `json:"schemaVersion"`
	Task          string `json:"task"`
	// Error is set only when the run never reached a terminal state (unknown
	// task, daemon unreachable, auth failure). The identity fields below are then
	// empty and omitted; on a real run they are always populated, so omitempty
	// never hides them for a genuine outcome.
	Error     string  `json:"error,omitempty"`
	RunID     string  `json:"runId,omitempty"`
	Status    string  `json:"status,omitempty"`
	EndReason *string `json:"endReason,omitempty"`
	// ExitCode is a pointer so the error document (no run) omits it rather than
	// emitting a misleading "exit_code": 0, while a genuine success still reports
	// an explicit 0.
	ExitCode    *int       `json:"exitCode,omitempty"`
	TriggeredBy string     `json:"triggeredBy,omitempty"`
	StartedAt   *time.Time `json:"startedAt,omitempty"`
	EndedAt     *time.Time `json:"endedAt,omitempty"`
	DurationMS  *int64     `json:"durationMs,omitempty"`
	Failed      bool       `json:"failed"`
}

// newExecErrorJSONDoc is the --json document emitted when a run never reaches a
// terminal state (unknown task, daemon unreachable, auth failure, …). It carries
// the task and the error text and nothing else, so an agent driving
// `run --json` learns of the failure from stdout — matching validate/list/status,
// which also emit a JSON document on failure while still exiting non-zero.
func newExecErrorJSONDoc(taskName string, err error) runJSONDoc {
	return runJSONDoc{
		SchemaVersion: jsonSchemaVersion,
		Task:          taskName,
		Error:         err.Error(),
	}
}

func newExecJSONDoc(taskName string, r *model.Run) runJSONDoc {
	exitCode := r.ExitCode
	doc := runJSONDoc{
		SchemaVersion: jsonSchemaVersion,
		Task:          taskName,
		RunID:         r.ID,
		Status:        string(r.Status),
		ExitCode:      &exitCode,
		TriggeredBy:   string(r.TriggeredBy),
		StartedAt:     r.StartedAt,
		EndedAt:       r.EndedAt,
	}
	doc.EndReason, doc.Failed, doc.DurationMS = runOutcome(r)
	return doc
}

// --- list ------------------------------------------------------------------

// listJSONDoc is the machine-readable form of `runwisp list`. Like the human
// table it is the config (local, or a remote daemon's with --url) plus each
// service's live state when a daemon answers — no last-run state (that lives
// in `status --json`).
type listJSONDoc struct {
	SchemaVersion int            `json:"schemaVersion"`
	Error         string         `json:"error,omitempty"`
	Tasks         []listTaskJSON `json:"tasks"`
}

type listTaskJSON struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Schedule  string `json:"schedule"`
	Instances int    `json:"instances,omitempty"`
	// MaxConcurrent and OnOverlap are pointers so they can be omitted for
	// services: neither applies there (concurrency is `instances`, not an
	// overlap cap). Emitting a fabricated default for either would contradict
	// the config docs, which reject both keys on [services.*] entirely.
	// ManualTrigger applies to both kinds (it gates run-triggering on a task,
	// manual stop/restart/start on a service), so it is always emitted.
	MaxConcurrent *int    `json:"maxConcurrent,omitempty"`
	OnOverlap     *string `json:"onOverlap,omitempty"`
	ManualTrigger bool    `json:"manualTrigger"`
	Source        string  `json:"source,omitempty"`
	SourceFile    string  `json:"sourceFile,omitempty"`
	HeldBy        string  `json:"heldBy,omitempty"`
	Description   string  `json:"description,omitempty"`
	// State is a service's live supervisor state (running, degraded, stopped,
	// fatal); omitted for tasks and when no daemon answered.
	State string `json:"state,omitempty"`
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

// validateJSONDoc is the machine-readable form of `runwisp validate`. valid is
// the single field an agent needs to branch on; errors/warnings carry the
// human messages. On failure the document is still emitted and the command
// still exits non-zero.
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

// scheduleJSON is one task's `validate --explain` entry: the cron in words and
// its next firings in the zone the scheduler evaluates it in.
type scheduleJSON struct {
	Task        string `json:"task"`
	Cron        string `json:"cron"`
	Timezone    string `json:"timezone"`
	Description string `json:"description"`
	Jitter      string `json:"jitter,omitempty"`
	// FromStart: an @every schedule, whose firings are counted from when the
	// daemon registers the task, so Next is empty.
	FromStart bool         `json:"fromStart,omitempty"`
	Next      []firingJSON `json:"next"`
}

// firingJSON is one upcoming tick. DSTShifted: the wall time does not exist
// that day and the run lands at the first valid instant after it. DSTSkipped:
// a fall-back repeat the scheduler drops.
type firingJSON struct {
	At         string `json:"at"`
	DSTShifted bool   `json:"dstShifted,omitempty"`
	DSTSkipped bool   `json:"dstSkipped,omitempty"`
}

// messageJSON is a validation error or advisory warning. For parse-time errors
// the config layer knows the source position, so key/line/column are populated
// (via config.LocatedError) to point an agent straight at the site; semantic
// errors and warnings carry the message only.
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

// messageFromError builds a messageJSON from a config error, lifting the
// structured source location when the error is a config.LocatedError.
func messageFromError(err error) messageJSON {
	m := messageJSON{Message: err.Error()}
	if located, ok := errors.AsType[*config.LocatedError](err); ok {
		m.Key = located.Key
		m.Line = located.Line
		m.Column = located.Column
	}
	return m
}

// messagesFromError expands a config error into one messageJSON per underlying
// problem: a joined error (several unknown keys, or several invalid tasks)
// yields one entry each with its own key/line/column; any other error yields a
// single entry. This is why `validate --json` reports every location, not just
// the first.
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
