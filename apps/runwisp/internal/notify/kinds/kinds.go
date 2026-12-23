// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package kinds holds the notification kind strings, shared by internal/config
// (TOML validation) and internal/notify without an import cycle.
package kinds

import "github.com/runwisp/runwisp/apps/runwisp/internal/model"

// excludedEndReasons are left out of AllKindStrings so nobody writes a route
// that never fires: skipped and dst_skipped are never notified, and
// start_failed is announced as service.fatal.
var excludedEndReasons = map[model.EndReason]struct{}{
	model.ReasonSkipped:     {},
	model.ReasonDSTSkipped:  {},
	model.ReasonStartFailed: {},
}

const logDiskPressureKind = "log.disk_pressure"

// LongRunningKind is a run still going after its `warn_after`. It is not a
// failure: the outcome is classified on its own.
const LongRunningKind = "long_running"

// NeedsInputKind is a run whose agent waits for a person. It fires when the
// agent stops to ask; the run then ending as needs_input is not announced
// again.
const NeedsInputKind = string(model.ReasonNeedsInput)

// RecoveredKind is a success whose previous run failed, sent alongside that
// run's `succeeded`.
const RecoveredKind = "recovered"

// AllKindStrings lists the tokens match.kinds accepts. End reasons come from
// model.AllEndReasons, so it stays in step with notify.Event.Outcome().
var AllKindStrings = func() []string {
	out := make([]string, 0, len(model.AllEndReasons)+5)
	out = append(out, "started")
	for _, r := range model.AllEndReasons {
		if _, excluded := excludedEndReasons[r]; !excluded {
			out = append(out, string(r))
		}
	}
	return append(out, "service.fatal", logDiskPressureKind, LongRunningKind, RecoveredKind)
}()

// DeliveryFailedKind is raised by a permanently failed delivery. It goes
// straight to the in-app bell and never through a route, which could cause more
// failures; config rejects it in match.kinds.
const DeliveryFailedKind = "notify.delivery_failed"

// NeverFailureKinds are the tokens whose event is never a failure, whatever the
// task's `failures` policy says. A route listing only these with match.failure
// = true could never fire, so config rejects it.
var NeverFailureKinds = []string{"started", string(model.ReasonSuccess), logDiskPressureKind, LongRunningKind, NeedsInputKind, RecoveredKind}
