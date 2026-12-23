// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/cronprobe"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
)

// heldNamesShown caps the listed names, as a box migrating off cron can have
// dozens.
const heldNamesShown = 8

// heldTaskNames keeps the list's order. HeldBy comes from the same markers the
// scheduler consults, so it can't disagree with what is running.
func heldTaskNames(tasks []model.Task) []string {
	var out []string
	for _, t := range tasks {
		if t.HeldBy != model.HeldByNothing {
			out = append(out, t.Name)
		}
	}
	return out
}

// printHeldBlock says which tasks RunWisp leaves to cron and the command that
// finishes the handover. Held is not a config problem, so it isn't a warning
// line. cronState is an optional full clause ("is running").
func printHeldBlock(w io.Writer, names []string, cronState string) {
	if len(names) == 0 {
		return
	}
	daemon := "cron"
	if cronState != "" {
		daemon = "a system cron daemon " + cronState + " and"
	}
	them := textutil.Pluralize(len(names), "it", "them")
	fmt.Fprintf(w, "\n⏸ %s held — %s still owns %s, so RunWisp is not running %s:\n",
		heldTaskCount(len(names)), daemon, them, them)
	fmt.Fprintf(w, "    %s\n", heldNameList(names))
	if !cronprobe.SystemdBooted() {
		fmt.Fprintf(w, "  Stop the cron process (in a container, drop %s from the CMD or\n", dropCronExample)
		fmt.Fprintf(w, "  entrypoint) and RunWisp picks %s up.\n", them)
		return
	}
	fmt.Fprintf(w, "  Run 'runwisp takeover' to hand %s over, or stop cron and disable it at boot\n", them)
	fmt.Fprintf(w, "  (for example '%s') and RunWisp picks %s up.\n", disableCronExample, them)
}

// disableCronExample must disable cron as well as stop it: a stopped but enabled
// cron starts at the next boot, so RunWisp would keep holding jobs that nothing
// runs. The unit name is Debian's.
const disableCronExample = "sudo systemctl disable --now cron"

// dropCronExample is for hosts without systemd (most containers), where the cron
// process has to go from whatever starts it.
const dropCronExample = "'cron -f' or 'crond'"

func pausedTaskNames(tasks []model.TaskResponse) []string {
	var out []string
	for _, t := range tasks {
		if t.PausedAt != nil {
			out = append(out, t.Name)
		}
	}
	return out
}

// printPausedBlock lists tasks with a paused schedule and how to resume them. They
// record no runs, so status must say why.
func printPausedBlock(w io.Writer, names []string) {
	if len(names) == 0 {
		return
	}
	n := len(names)
	fmt.Fprintf(w, "\n⏸ %s %s paused:\n", textutil.Count(n, "cron schedule", "cron schedules"), textutil.Pluralize(n, "is", "are"))
	fmt.Fprintf(w, "    %s\n", heldNameList(names))
	fmt.Fprintf(w, "  Run 'runwisp resume <task>' to let %s fire again.\n", textutil.Pluralize(n, "it", "them"))
}

func heldNameList(names []string) string {
	if len(names) <= heldNamesShown {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s (+%d more)",
		strings.Join(names[:heldNamesShown], ", "), len(names)-heldNamesShown)
}

func heldTaskCount(n int) string {
	return textutil.Count(n, "task", "tasks") + " " + textutil.Pluralize(n, "is", "are")
}

// printHeldBanner writes to stderr at boot, because the TUI's alt screen hides a
// warning that only went to the log.
func printHeldBanner(w io.Writer, names []string, cronState string) {
	if len(names) == 0 {
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "  HELD: %s not being scheduled by RunWisp.\n", heldTaskCount(len(names)))
	if cronState != "" {
		fmt.Fprintf(&b, "  A system cron daemon %s and still owns the crontabs they came from.\n", cronState)
	}
	b.WriteString("  RunWisp is standing down so nothing fires twice — cron keeps running these\n")
	b.WriteString("  jobs, and RunWisp records no history or output for them.\n")
	fmt.Fprintf(&b, "    %s\n", heldNameList(names))
	if !cronprobe.SystemdBooted() {
		b.WriteString("  Stop the cron process: in a container, drop " + dropCronExample + " from\n")
		b.WriteString("  the CMD or entrypoint. RunWisp notices within a minute and takes them on,\n")
		b.WriteString("  no reload needed.\n")
		printBanner(w, b.String())
		return
	}
	fmt.Fprintf(&b, "  Run 'runwisp takeover' to hand them over. Or stop cron and disable it at\n")
	fmt.Fprintf(&b, "  boot (for example '%s'): RunWisp notices within a\n", disableCronExample)
	b.WriteString("  minute and takes them on, no reload needed. A stopped cron that is still\n")
	b.WriteString("  enabled keeps them held.\n")
	printBanner(w, b.String())
}
