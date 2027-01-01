// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/spf13/cobra"
)

var listJSON bool

var listCmd = &cobra.Command{
	Use:   "list",
	Short: "Show configured tasks and their schedules",
	Long: `Reads the configuration file and displays all configured tasks as a formatted
table. When a daemon is running on this data dir, each task also shows its next
run and each service its live state (RUNNING, DEGRADED, STOPPED or FATAL).
Without one, it says where it looked.

With --url (or RUNWISP_URL), the tasks come from a remote daemon instead of the
local runwisp.toml.`,
	Example: `  runwisp list
  runwisp list --json   # tasks + schedules as JSON
  runwisp list --url https://rw.example.com`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runList(cmd.Context(), cmd.OutOrStdout(), flags, controlRemote, listJSON)
	},
}

func init() {
	listCmd.Flags().BoolVar(&listJSON, "json", false, "emit a machine-readable JSON document to stdout instead of the table")
	addRemoteFlags(listCmd)
}

func runList(ctx context.Context, out io.Writer, f Flags, rf remoteFlags, asJSON bool) error {
	if url, _ := rf.resolve(); url != "" {
		_, _, tasks, err := connectAndListTasks(ctx, f, rf)
		if err != nil {
			return listFailed(out, asJSON, err)
		}
		return writeTaskList(out, tasks, true, asJSON)
	}

	cfg, err := config.Load(f.CfgFile)
	if errors.Is(err, fs.ErrNotExist) && connectedAppDaemon(ctx, f) {
		return listFromDaemon(ctx, out, f, asJSON, "Tasks from the connected app:")
	}
	if configMissing(f, err) && stationDaemon(ctx, f) {
		return listFromDaemon(ctx, out, f, asJSON, "Tasks from the running station daemon:")
	}
	live, cronChanged := liveState(ctx, f)
	if _, unset := errors.AsType[*config.UnsetEnvError](err); unset && live != nil {
		// `docker exec` lacks what the entrypoint exported to the daemon.
		return listFromDaemon(ctx, out, f, asJSON, fmt.Sprintf("Tasks from the running daemon. This shell can't load %s: %v", f.CfgFile, err))
	}
	if err != nil {
		return listFailed(out, asJSON, configLoadError(f, err))
	}
	tasks := make([]model.TaskResponse, len(cfg.Tasks))
	for i, task := range cfg.Tasks {
		now := live[task.Name]
		tasks[i] = model.TaskResponse{Task: task, Service: now.Service, NextRunAt: now.NextRunAt, PausedAt: now.PausedAt}
	}
	if err := writeTaskList(out, tasks, live != nil, asJSON); err != nil || asJSON {
		return err
	}
	if live == nil {
		fmt.Fprintf(out, "\nNo daemon answered at %s, so this is the config alone.\nPass --data if the daemon runs with another data dir.\n",
			absPathOrFallback(localAPISocketPath(f)))
	}
	// A footer, as it is about the config and not one task.
	if footer := promoteStagedFooter(cfg, f.CfgFile); footer != "" {
		fmt.Fprintf(out, "\n%s\n", footer)
	}
	// list reads the files, so an unreloaded crontab edit is already in the
	// table above while the daemon still runs the old one.
	if len(cronChanged) > 0 {
		fmt.Fprintf(out, "\n⚠ %s Until then, this list shows changes the daemon isn't running.\n", cronChangedNotice(cronChanged))
	}
	return nil
}

// listFromDaemon lists a daemon that runs without a runwisp.toml (an app's, or a
// station one): the live task list is the only one.
func listFromDaemon(ctx context.Context, out io.Writer, f Flags, asJSON bool, title string) error {
	tasks, err := apiclient.NewUnix(localAPISocketPath(f)).ListTasks(ctx)
	if err != nil {
		return listFailed(out, asJSON, fmt.Errorf("list tasks: %w", err))
	}
	if !asJSON {
		fmt.Fprintf(out, "%s\n\n", title)
	}
	return writeTaskList(out, tasks, true, asJSON)
}

// listFailed emits the --json error document, so an agent learns of the failure
// from the JSON. Tasks is an empty slice, not nil, so it still emits "tasks": [].
func listFailed(out io.Writer, asJSON bool, err error) error {
	if asJSON {
		if werr := writeJSON(out, listJSONDoc{SchemaVersion: jsonSchemaVersion, Tasks: []listTaskJSON{}, Error: err.Error()}); werr != nil {
			return werr
		}
	}
	return err
}

func writeTaskList(out io.Writer, tasks []model.TaskResponse, answered, asJSON bool) error {
	if !asJSON {
		return renderTaskTable(out, tasks)
	}
	doc := listJSONDoc{SchemaVersion: jsonSchemaVersion, DaemonAnswered: answered, Tasks: make([]listTaskJSON, 0, len(tasks))}
	for _, task := range tasks {
		doc.Tasks = append(doc.Tasks, newListTaskJSON(task))
	}
	return writeJSON(out, doc)
}

// liveStateTimeout bounds the live-state lookup, so a wedged daemon never
// holds up a listing the config alone can answer.
const liveStateTimeout = 2 * time.Second

// liveState asks the local daemon for each task's live state and the crontabs
// changed since it loaded them. Both are nil when no daemon answers in
// time; list then shows the config alone.
func liveState(ctx context.Context, f Flags) (map[string]model.TaskResponse, []string) {
	ctx, cancel := context.WithTimeout(ctx, liveStateTimeout)
	defer cancel()
	client := apiclient.NewUnix(localAPISocketPath(f))
	tasks, err := client.ListTasks(ctx)
	if err != nil {
		return nil, nil
	}
	live := make(map[string]model.TaskResponse, len(tasks))
	for _, t := range tasks {
		live[t.Name] = t
	}
	var cronChanged []string
	if info, err := client.GetDaemonInfo(ctx); err == nil {
		cronChanged = info.CronChanged
	}
	return live, cronChanged
}

func renderTaskTable(out io.Writer, tasks []model.TaskResponse) error {
	if len(tasks) == 0 {
		fmt.Fprintln(out, "No tasks configured.")
		return nil
	}

	truncate := isTerminal(out)
	w := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	fmt.Fprintln(w, "NAME\tSCHEDULE\tCONCURRENCY\tPOLICY\tTRIGGER\tNEXT RUN\tDESCRIPTION")
	fmt.Fprintln(w, "----\t--------\t-----------\t------\t-------\t--------\t-----------")

	for _, task := range tasks {
		// TRIGGER is a task-only concept: a service's manual_trigger locks stop, restart
		// and start instead, shown as "[locked]" in SCHEDULE.
		trigger := "no"
		policy := string(task.OnOverlap)
		if task.Kind.IsService() {
			trigger = "-"
			policy = "-" // on_overlap doesn't apply; concurrency is `instances`
		} else if task.Triggerable() {
			trigger = "yes"
		}

		desc := task.Description
		if truncate {
			desc = shortDescription(desc)
		}

		fmt.Fprintf(w, "%s\t%s\t%d\t%s\t%s\t%s\t%s\n",
			task.Name,
			scheduleCell(task),
			task.MaxConcurrent,
			policy,
			trigger,
			nextRunCell(task),
			desc,
		)
	}

	return w.Flush()
}

func scheduleCell(t model.TaskResponse) string {
	switch {
	case t.Kind.IsService():
		schedule := fmt.Sprintf("(service x%d)", t.Instances)
		if !t.ManuallyControllable() {
			schedule += " [locked]"
		}
		if t.Service != nil {
			schedule += " " + strings.ToUpper(t.Service.State)
		}
		return schedule
	case t.Cron != "":
		return t.Cron
	case t.RunOnStart && t.RunOnStartMode == model.RunOnStartBoot:
		return "(at boot)"
	case t.RunOnStart:
		return "(at daemon start)"
	default:
		return "(manual)"
	}
}

func shortDescription(s string) string {
	if r := []rune(s); len(r) > 50 {
		return string(r[:47]) + "..."
	}
	return s
}

// nextRunCell is "-" for a task without a schedule and when no daemon answered.
func nextRunCell(t model.TaskResponse) string {
	switch {
	case t.PausedAt != nil:
		return "paused"
	case t.NextRunAt != nil:
		return t.NextRunAt.Local().Format("2006-01-02 15:04")
	default:
		return "-"
	}
}
