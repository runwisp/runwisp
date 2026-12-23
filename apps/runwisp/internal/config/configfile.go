// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import "strings"

// The config templates RunWisp scaffolds from. internal/configedit writes them
// to disk; this package only reads.

// ComposeStarterConfig returns a runwisp.toml that imports the compose file
// next to it as [compose.<alias>].
func ComposeStarterConfig(composeFilename, alias string) string {
	return fillCompose(composeStarterConfig, composeFilename, alias)
}

// ComposeJobsStarterConfig is for a stack that keeps running under `docker
// compose up`, with RunWisp only scheduling jobs in it. The example jobs are
// commented out: which service they target is the operator's call.
func ComposeJobsStarterConfig(composeFilename string) string {
	return fillCompose(composeJobsStarterConfig, composeFilename, "")
}

func fillCompose(body, composeFilename, alias string) string {
	return strings.NewReplacer("{{compose}}", composeFilename, "{{alias}}", alias).Replace(body)
}

// CronStarterConfig returns a runwisp.toml that reads crontabs live via
// `[daemon] include_cron`.
func CronStarterConfig(patterns []string) string {
	return SchemaDirective + `# runwisp.toml
# Docs: https://docs.runwisp.com/coming-from/cron/
#
# RunWisp found cron jobs on this box and scaffolded this file to read them
# live. Nothing is converted or rewritten: crontab -e keeps working, and
# ` + "`runwisp reload`" + ` picks up edits. Run ` + "`runwisp promote <task>`" + ` when
# you're ready to move one into native TOML.

` + cronIncludeBlock(patterns)
}

// ComposeAndCronStarterConfig covers a first run that finds both a compose file
// and a crontab: the scaffold asks one yes/no question for both.
func ComposeAndCronStarterConfig(composeFilename, alias string, patterns []string) string {
	body := SchemaDirective + `# runwisp.toml
# Docs: https://docs.runwisp.com/configuration/compose/ and
#       https://docs.runwisp.com/coming-from/cron/
#
# RunWisp detected {{compose}} alongside, and found cron jobs it can read
# live. Neither is converted or rewritten.

[compose.{{alias}}]
file = "./{{compose}}"

` + cronIncludeBlock(patterns)
	return fillCompose(body, composeFilename, alias)
}

// cronIncludeBlock is a whole `[daemon]` table holding only include_cron.
func cronIncludeBlock(patterns []string) string {
	return "[daemon]\n" + CronIncludeArray(patterns)
}

// CronIncludeArray renders the `include_cron = [...]` key without a table
// header. Scaffolding and internal/configedit share it so both format alike.
func CronIncludeArray(patterns []string) string {
	var b strings.Builder
	b.WriteString("include_cron = [\n")
	for _, p := range patterns {
		b.WriteString("  \"")
		b.WriteString(p)
		b.WriteString("\",\n")
	}
	b.WriteString("]\n")
	return b.String()
}

// TwoTierRootConfig is the root runwisp.toml `runwisp import` writes when none
// exists. The operator owns it; imported jobs land in runwisp.d/imported.toml
// until `runwisp promote` moves them here.
const TwoTierRootConfig = SchemaDirective + `# runwisp.toml
# Docs: https://docs.runwisp.com/coming-from/cron/#staging-and-promoting
#
# Your imported jobs live in ` + ImportedStagingSubdir + `/` + ImportedStagingBase + ` (machine-managed by
# ` + "`runwisp import`" + `). This root file is yours: add native [tasks.*] here,
# and ` + "`runwisp promote <name>`" + ` graduates an imported job into it. Keep
# this file in version control.

[daemon]
include = ["` + StagingIncludeGlob + `"]
`

// StarterConfig is the minimal runwisp.toml the first run writes.
const StarterConfig = SchemaDirective + `# runwisp.toml
# Docs: https://docs.runwisp.com/configuration/overview/

[tasks.hello]
description = "Example task. Trigger it from the TUI (press r) or the Web UI."
run = "echo hello from runwisp"

# Schedule a task with cron:
# [tasks.heartbeat]
# cron = "* * * * *"
# run  = "date"

# Long-running service (auto-restart, supports multiple instances):
# [services.worker]
# instances = 1
# run       = "node ./worker.js"
`

const composeStarterConfig = SchemaDirective + `# runwisp.toml
# Docs: https://docs.runwisp.com/configuration/compose/
#
# RunWisp detected {{compose}} next to this file and scaffolded a
# compose import. Every service in the compose file becomes an observable
# RunWisp service — logs, restart policies, notifications, trigger/stop.

[compose.{{alias}}]
file = "./{{compose}}"

# Per-service overrides go in their own sub-table:
# [compose.{{alias}}.web]
# restart           = "always"
# notify = ["slack-prod"]
`

const composeJobsStarterConfig = SchemaDirective + `# runwisp.toml
# Docs: https://docs.runwisp.com/recipes/docker/
#
# RunWisp detected {{compose}} next to this file. Your stack keeps running from
# ` + "`docker compose up`" + `; RunWisp only schedules jobs in it and records what each
# one printed and how it ended. Add RunWisp to the stack as a service (see
# https://docs.runwisp.com/getting-started/docker/) or run it on the host.

[tasks.hello]
description = "Example task. Trigger it from the TUI (press r) or the Web UI."
run = "echo hello from runwisp"

# Run a command inside a running service of the stack:
# [tasks.schedule]
# cron            = "* * * * *"
# compose_file    = "./{{compose}}"
# compose_service = "app"
# run             = "php artisan schedule:run"

# Start a fresh container of a service on a schedule (a job service in {{compose}}):
# [tasks.backup]
# cron            = "0 3 * * *"
# compose_file    = "./{{compose}}"
# compose_service = "backup"
`
