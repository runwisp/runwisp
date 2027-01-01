// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/dashboard"
	"github.com/spf13/cobra"
)

var statusJSON bool

var statusCmd = &cobra.Command{
	Use:   "status",
	Short: "Check if the daemon is alive",
	Long: `Pings the daemon over its local Unix socket to verify it is running and
responsive, prints a short system summary, lists services that are down and
tasks whose last run failed, and warns when runwisp.toml has changed on disk since the daemon
started (apply them with 'runwisp reload').

With --url (or RUNWISP_URL), it asks a remote daemon instead, with the same
CHAP login and session caching as 'runwisp run --url'.`,
	Example: `  runwisp status
  runwisp status --json   # daemon + per-task snapshot as JSON
  runwisp status --url https://rw.example.com`,
	Args:       cobra.NoArgs,
	SuggestFor: []string{"health"},
	RunE: func(cmd *cobra.Command, args []string) error {
		return runStatus(cmd.Context(), cmd.OutOrStdout(), flags, controlRemote, statusJSON)
	},
}

func init() {
	statusCmd.Flags().BoolVar(&statusJSON, "json", false, "emit a machine-readable JSON document to stdout instead of the human summary")
	addRemoteFlags(statusCmd)
}

func runStatus(ctx context.Context, out io.Writer, f Flags, rf remoteFlags, asJSON bool) error {
	client, err := statusClient(ctx, f, rf)
	if err != nil {
		if asJSON {
			// An agent learns of the failure from the JSON; the returned error still drives
			// exit 1.
			if werr := writeJSON(out, statusJSONDoc{
				SchemaVersion: jsonSchemaVersion,
				Healthy:       false,
				Error:         err.Error(),
				Tasks:         []statusTaskJSON{},
			}); werr != nil {
				return werr
			}
		}
		return err
	}

	if asJSON {
		return writeJSON(out, buildStatusDoc(ctx, client))
	}

	info, infoErr := client.GetDaemonInfo(ctx)
	switch {
	case infoErr == nil && info.Port == 0:
		fmt.Fprintln(out, "RunWisp is healthy (no HTTP port, started with --no-http)")
	case infoErr == nil:
		fmt.Fprintf(out, "RunWisp is healthy at :%d\n", info.Port)
		printWebUIAddress(out, info)
	default:
		fmt.Fprintln(out, "RunWisp is healthy")
	}

	if stats, err := client.GetSystemStats(ctx); err == nil {
		printSystemStats(out, stats)
	}

	tasks, tasksErr := client.ListTasks(ctx)
	if tasksErr == nil {
		printDownServices(out, tasks)
		printNeedsAttention(out, tasks)
	}
	if infoErr == nil {
		printInfoNotices(ctx, out, client, info)
	}
	if tasksErr == nil {
		printPausedBlock(out, pausedTaskNames(tasks))
	}
	return nil
}

func printInfoNotices(ctx context.Context, out io.Writer, client *apiclient.Client, info *model.DaemonInfo) {
	if len(info.CronChanged) > 0 {
		fmt.Fprintln(out, "\n⚠ "+cronChangedNotice(info.CronChanged))
	} else if info.ConfigStale {
		identity, _ := client.GetInstanceInfo(ctx)
		fmt.Fprintln(out, "\n⚠ "+staleConfigNotice(isAppDaemon(identity)))
	}
	// Re-derived from the live config. Crontab jobs include_cron couldn't schedule
	// have no runs, so `status` is one of the few places they show up.
	for _, w := range info.ConfigWarnings {
		fmt.Fprintf(out, "! %s\n", w)
	}
	// From the daemon's own task list, so this is what the live scheduler does.
	printHeldBlock(out, heldTaskNames(info.Tasks), "")
}

// cronChangedNotice is model.CronChangedNotice from the caller's side: someone
// who reached the daemon through sudo reloads it through sudo too.
func cronChangedNotice(files []string) string {
	return model.CronChangedNotice(files, os.Geteuid() == 0 && os.Getenv("SUDO_USER") != "")
}

// staleConfigNotice: an app supplies the root config itself, so only its included
// and env files are watched.
func staleConfigNotice(appConfig bool) string {
	if appConfig {
		return "An included or env file has changed since the config was loaded, run 'runwisp reload' to apply"
	}
	return "runwisp.toml has changed since it was loaded, run 'runwisp reload' to apply"
}

// statusClient uses the Unix socket locally: it needs no password and, unlike a
// TCP probe, can't hit another process on the port.
func statusClient(ctx context.Context, f Flags, rf remoteFlags) (*apiclient.Client, error) {
	baseURL, password := rf.resolve()
	client, err := connectDaemon(ctx, f, baseURL, password)
	if err != nil || baseURL == "" {
		return client, err
	}
	// Log in again now if a cached session expired, or every probe below would fail
	// quietly and status would show a bare "healthy".
	return client, withSessionRetry(ctx, client, baseURL, password, func() error {
		_, err := client.GetDaemonInfo(ctx)
		return err
	})
}

// printDownServices lists services with a FATAL instance: nothing respawns those
// until an operator starts them.
func printDownServices(out io.Writer, tasks []model.TaskResponse) {
	var down, names []string
	for _, t := range tasks {
		if t.Service == nil || !hasFatalInstance(t.Service) {
			continue
		}
		down = append(down, fmt.Sprintf("%s (%s, %d/%d running)", t.Name,
			strings.ToUpper(t.Service.State), t.Service.RunningInstances, t.Service.DesiredInstances))
		names = append(names, t.Name)
	}
	if len(down) == 0 {
		return
	}
	n := len(down)
	fmt.Fprintf(out, "\n✗ %s %s down: %s\n", textutil.Count(n, "service", "services"), textutil.Pluralize(n, "is", "are"), strings.Join(down, ", "))
	fmt.Fprintf(out, "  Run 'runwisp start %s' once the cause is fixed.\n", strings.Join(names, " "))
}

func hasFatalInstance(s *model.ServiceStatus) bool {
	if s.State == "fatal" {
		return true
	}
	for _, inst := range s.Instances {
		if inst.State == "fatal" {
			return true
		}
	}
	return false
}

// printNeedsAttention lists the services and tasks the overview would, by its
// rules, and stopped services. printDownServices already listed the services that gave up.
func printNeedsAttention(out io.Writer, tasks []model.TaskResponse) {
	var b strings.Builder
	for _, t := range tasks {
		failed := t.LastEndedRun != nil && t.LastEndedRun.IsFailure
		switch {
		case t.ServiceStopped:
			fmt.Fprintf(&b, "- %s is stopped: runwisp start %s\n", t.Name, t.Name)
		case t.Service != nil:
			if dashboard.HasDownInstance(*t.Service, failed) && !hasFatalInstance(t.Service) {
				fmt.Fprintf(&b, "✗ %s is restarting (%d/%d running): runwisp logs %s -n 50\n", t.Name,
					t.Service.RunningInstances, t.Service.DesiredInstances, t.Name)
			}
		case failed:
			fmt.Fprintf(&b, "✗ %s failed on its last run, %s: runwisp logs %s -n 50\n", t.Name,
				localTime(&t.LastEndedRun.CreatedAt), t.LastEndedRun.ID)
		}
	}
	if b.Len() > 0 {
		fmt.Fprint(out, "\n"+b.String())
	}
}

// buildStatusDoc's probes are soft: a failed fetch leaves its fields at zero.
func buildStatusDoc(ctx context.Context, client *apiclient.Client) statusJSONDoc {
	doc := statusJSONDoc{
		SchemaVersion: jsonSchemaVersion,
		Healthy:       true,
		Tasks:         []statusTaskJSON{},
	}

	if info, err := client.GetDaemonInfo(ctx); err == nil {
		doc.Version = info.Version
		doc.Port = info.Port
		doc.ExternalURL = info.ExternalURL
		doc.ExternalURLSource = info.ExternalURLSource
		doc.SchedulingActive = info.SchedulingActive
		doc.ConfigStale = info.ConfigStale
		doc.ConfigWarnings = info.ConfigWarnings
		doc.ResolvedTimezone = info.ResolvedTimezone
		doc.TimezoneSource = info.TimezoneSource
	}

	if stats, err := client.GetSystemStats(ctx); err == nil {
		doc.System = newStatusSystem(stats)
	}

	if tasks, err := client.ListTasks(ctx); err == nil {
		for _, tr := range tasks {
			doc.Tasks = append(doc.Tasks, newStatusTaskJSON(tr, lastRunOf(ctx, client, tr)))
		}
	}

	return doc
}

// lastRunOf is a task's most recent run, or nil when there is none or the fetch
// fails. A reply to an agent chat says nothing about the task, so it is skipped.
func lastRunOf(ctx context.Context, client *apiclient.Client, task model.TaskResponse) *model.Run {
	runs, _, err := client.ListRuns(ctx, apiclient.RunsParams{TaskName: task.Name, Limit: 1})
	if err != nil || len(runs) == 0 {
		return nil
	}
	if runs[0].Message != nil {
		return task.LastRun
	}
	return &runs[0]
}

func printSystemStats(out io.Writer, stats *model.SystemStats) {
	fmt.Fprintf(out, "  Version:  %s\n", stats.Version)
	fmt.Fprintf(out, "  Uptime:   %s\n", stats.Uptime)
	fmt.Fprintf(out, "  CPU:      %d cores\n", stats.CPUCores)
	fmt.Fprintf(out, "  Host:     %s\n", stats.Host)
}

// printWebUIAddress also says where the address came from, to tell a pinned
// external_url from one picked up from a sign-in.
func printWebUIAddress(out io.Writer, info *model.DaemonInfo) {
	switch info.ExternalURLSource {
	case "config":
		fmt.Fprintf(out, "Web UI: %s (external_url)\n", info.ExternalURL)
	case "detected":
		fmt.Fprintf(out, "Web UI: %s (from the last sign-in; set external_url to pin it)\n", info.ExternalURL)
	}
}
