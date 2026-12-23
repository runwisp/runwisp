// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package model

import "slices"

// HookAction is what a hook token may do. Each mirrors the session route of the
// same name: /api/hooks/tasks/{name}/<action> and /api/tasks/{name}/<action>.
type HookAction string

const (
	HookRun     HookAction = "run"
	HookStart   HookAction = "start"
	HookStop    HookAction = "stop"
	HookRestart HookAction = "restart"
)

// HookActionsFor lists the actions of a unit; a service has no `run`.
func HookActionsFor(kind TaskKind) []HookAction {
	if kind.IsService() {
		return []HookAction{HookStart, HookStop, HookRestart}
	}
	return []HookAction{HookRun, HookStart, HookStop, HookRestart}
}

// HookToken is one hook_tokens entry. A nil Allow (the short string form) grants
// every action the unit supports.
type HookToken struct {
	Token string
	Allow []HookAction
}

func (h HookToken) Allows(action HookAction) bool {
	return h.Allow == nil || slices.Contains(h.Allow, action)
}
