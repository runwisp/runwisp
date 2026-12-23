// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

var dockerComposeCall = regexp.MustCompile(`\bdocker(-compose|\s+compose)\b`)

// validateNotes are recommendations only `runwisp validate` prints. Nothing is
// wrong with the config, so they stay out of config.Warnings and the boot log.
func validateNotes(cfg *config.Config) []string {
	var names []string
	for i := range cfg.Tasks {
		if se, ok := cfg.Tasks[i].ResolvedExecutionDef().(*model.ShellExecution); ok && dockerComposeCall.MatchString(se.Script) {
			names = append(names, fmt.Sprintf("%q", cfg.Tasks[i].Name))
		}
	}
	if len(names) == 0 {
		return nil
	}
	who := "task " + names[0] + " runs docker compose by hand."
	if len(names) > 1 {
		who = "tasks " + strings.Join(names, ", ") + " run docker compose by hand."
	}
	return []string{who + " RunWisp can manage your compose services for you, with their own logs, restarts and start/stop buttons." +
		" Add a [compose.<name>] section instead: https://docs.runwisp.com/configuration/compose/"}
}
