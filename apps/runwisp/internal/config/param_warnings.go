// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"slices"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/shellargs"
)

// paramTargetWarnings reports tasks whose arg, option and flag parameters reach a
// command that has no use for them.
func paramTargetWarnings(cfg *Config) []string {
	var warnings []string
	for name, unit := range cfg.units() {
		if !slices.ContainsFunc(unit.Parameters, func(p model.TaskParam) bool { return p.Kind != model.ParamEnv }) {
			continue
		}
		script, shell := unit.Run, unit.Shell
		if def, ok := unit.ExecutionDef.(*model.ComposeExecution); ok {
			if def.Mode != model.ComposeModeExec {
				continue // the values are the service's command
			}
			script, shell = def.Command, ""
		}
		if script == "" {
			continue
		}
		problem := shellargs.Problem(shell, script)
		if problem != "" {
			warnings = append(warnings, fmt.Sprintf("the arg, option and flag params of %q may not work: %s; "+
				"end run with the command that needs them, or use env params", name, problem))
		}
	}
	return warnings
}
