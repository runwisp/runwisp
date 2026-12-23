// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package notify turns run lifecycle events into notifications: it routes them
// through predicates, renders and delivers them per channel, and reports
// delivery failures in-app. Delivery is best effort and never blocks a run.
package notify

import (
	"fmt"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/kinds"
)

type Severity string

const (
	SevInfo  Severity = "info"
	SevWarn  Severity = "warn"
	SevError Severity = "error"
)

// Kind names an event class. It is stable across releases and matches the SSE
// event type.
type Kind string

const (
	KindRunStarted           Kind = "run.started"
	KindRunLongRunning       Kind = "run.long_running"
	KindRunNeedsInput        Kind = "run.needs_input"
	KindRunSucceeded         Kind = "run.succeeded"
	KindRunRecovered         Kind = "run.recovered"
	KindRunFailed            Kind = "run.failed"
	KindRunTimeout           Kind = "run.timeout"
	KindRunStopped           Kind = "run.stopped"
	KindRunCrashed           Kind = "run.crashed"
	KindRunMissed            Kind = "run.missed"
	KindServiceFatal         Kind = "service.fatal"
	KindLogDiskPressure      Kind = "log.disk_pressure"
	KindNotifyDeliveryFailed Kind = "notify.delivery_failed"
)

func (k Kind) Title(ev *Event) string {
	switch k {
	case KindRunStarted:
		return fmt.Sprintf("%s started", ev.TaskName)
	case KindRunLongRunning:
		return fmt.Sprintf("%s still running", ev.TaskName)
	case KindRunNeedsInput:
		return fmt.Sprintf("%s needs your approval", ev.TaskName)
	case KindRunSucceeded:
		return fmt.Sprintf("%s succeeded", ev.TaskName)
	case KindRunRecovered:
		return fmt.Sprintf("%s recovered", ev.TaskName)
	case KindRunFailed:
		return fmt.Sprintf("%s failed", ev.TaskName)
	case KindRunTimeout:
		return fmt.Sprintf("%s timed out", ev.TaskName)
	case KindRunStopped:
		return fmt.Sprintf("%s stopped", ev.TaskName)
	case KindRunCrashed:
		return fmt.Sprintf("%s crashed", ev.TaskName)
	case KindRunMissed:
		return fmt.Sprintf("%s missed", ev.TaskName)
	case KindServiceFatal:
		return fmt.Sprintf("%s gave up: instance keeps failing to start", ev.TaskName)
	case KindLogDiskPressure:
		return fmt.Sprintf("%s log output paused: low disk", ev.TaskName)
	case KindNotifyDeliveryFailed:
		channel := ""
		if ev.Extra != nil {
			if v, ok := ev.Extra["channel"].(string); ok {
				channel = v
			}
		}
		if channel != "" {
			return fmt.Sprintf("Delivery to %s failed", channel)
		}
		return "Notification delivery failed"
	default:
		return string(k)
	}
}

// Outcome returns the token that match.kinds and a task's `failures` list use:
// the end reason for a finished run, which is more precise than Kind
// (run.failed covers both failed and log_overflow), otherwise a token for the
// event itself.
func (ev *Event) Outcome() string {
	if ev == nil {
		return ""
	}
	switch ev.Kind {
	case KindServiceFatal, KindLogDiskPressure:
		return string(ev.Kind)
	case KindRunStarted:
		return "started"
	case KindRunLongRunning:
		return kinds.LongRunningKind
	case KindRunNeedsInput:
		return kinds.NeedsInputKind
	case KindRunRecovered:
		return kinds.RecoveredKind
	}
	if ev.Run != nil && ev.Run.EndReason != nil {
		return string(*ev.Run.EndReason)
	}
	return string(ev.Kind)
}

// ClosedBySuccess reports whether a later success of the task ends ev's
// coalescing group. A failure after a success is a new incident and pages
// again; a recovery closes too, so the next one isn't folded into the last.
func ClosedBySuccess(ev *Event) bool {
	return ev.IsFailure || ev.Kind == KindRunRecovered
}

// FingerprintKey is the coalescing identity of an event: kind, task and end
// reason (or the failed channel and original kind). Both the in-app and the
// outbound coalescer use it, so what they fold together can't drift apart.
func FingerprintKey(ev *Event) string {
	if ev == nil {
		return ""
	}
	extra := ""
	if ev.Run != nil && ev.Run.EndReason != nil {
		extra = string(*ev.Run.EndReason)
	}
	if ev.Kind == KindNotifyDeliveryFailed && ev.Extra != nil {
		ch, _ := ev.Extra["channel"].(string)
		ok, _ := ev.Extra["original_kind"].(string)
		extra = ch + "|" + ok
	}
	return string(ev.Kind) + "|" + ev.TaskName + "|" + extra
}

type Event struct {
	ID        string
	Kind      Kind
	Severity  Severity
	Timestamp time.Time
	TaskName  string
	// IsFailure is the persisted run.IsFailure (the task's `failures` policy at
	// termination), always true for service.fatal and false for informational
	// events. The built-in failure route matches on it, never on Kind.
	IsFailure bool
	Run       *model.Run
	// LogPath is the run's log on disk, from the executor's event (it isn't stored
	// on the run row), for renderers that quote the output.
	LogPath string
	Reason  string
	Extra   map[string]any
}
