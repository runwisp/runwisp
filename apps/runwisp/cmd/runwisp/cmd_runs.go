// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/spf13/cobra"
)

// runsOptions are the filters of `runwisp runs` as the caller wrote them.
type runsOptions struct {
	Target  string // task name or run ID, empty for every task
	Failed  bool
	Status  []string
	Since   string
	Until   string
	Trigger string
	Sort    string
	Limit   int
	// EachSkip lists every skipped run instead of one row per streak.
	EachSkip bool
}

var runsFlags struct {
	runsOptions
	JSON bool
}

var runsCmd = &cobra.Command{
	Use:   "runs [task | run-id]",
	Short: "List past and current runs, newest first",
	// What people and agents try first.
	SuggestFor: []string{"history", "show", "ps"},
	Long: `Lists the runs a daemon remembers, newest first: when each one ran, how long it
took, how it ended and what started it. Name a task to see only its runs, or
pass a run ID to see that one run.

--failed keeps every run its task counts as failed, whatever the reason.
--status is exact: 'failed' leaves out timeouts and crashes. It takes one or
more of: ` + strings.Join(runsStatuses, ", ") + `.

--since and --until take how long ago ('24h', '7d'), a local date
('2026-12-31', where --until includes that day), a local time
('2026-12-31 03:00') or an RFC3339 time. --since keeps the runs that are still
going or ended after it, so it finds a service that crashed today after a month.
--until keeps the runs created before it. Together they find the runs that were
pending or running at some point in between.

A task that was removed from the config keeps its runs here until retention
deletes them. In the table, consecutive skipped runs share one row.

--sort duration puts the longest first and runs that haven't ended last. A
service's run lasts as long as the service, so add --trigger cron to compare
scheduled tasks. A failed run with "(retry 1)" was the
first retry; a newer run may have succeeded.

Scripts should read --json, as the table can change between versions. It prints
one document: "total" counts every match, "runs" has all fields the REST API
has, such as memory, CPU time and parameters, in UTC. Each skipped run is an
entry of its own.

The exit code says whether the runs could be read, not how they ended: it is 0
when none match, and 1 for a task or run ID that doesn't exist.

'runwisp logs <run-id> -n 50' prints the last lines a run wrote.

With --url (or RUNWISP_URL), the runs come from a remote daemon instead, with
the same CHAP login and session caching as 'runwisp run --url'.`,
	Example: `  runwisp runs backup -n 1                      # the latest run
  runwisp runs --failed --since 24h             # what failed since yesterday
  runwisp runs --since 7d --trigger cron --sort duration -n 5  # the slowest this week
  runwisp runs --status running,pending
  runwisp runs 01J8Z3K9QK6VN8XG2R5F7T1C4M       # one run
  runwisp runs backup --json | jq '.runs[0].exitCode'`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		opts := runsFlags.runsOptions
		if len(args) == 1 {
			if args[0] == "" {
				return errors.New("the task name is empty; leave it out to list the runs of every task")
			}
			opts.Target = args[0]
		}
		if err := refuseEmptyFlags(cmd, "status", "since", "until", "trigger", "sort"); err != nil {
			return err
		}
		opts.EachSkip = runsFlags.JSON
		return runRuns(cmd.Context(), cmd.OutOrStdout(), flags, controlRemote, opts, runsFlags.JSON)
	},
}

func init() {
	fl := runsCmd.Flags()
	fl.BoolVar(&runsFlags.Failed, "failed", false, "only failed runs, as each task's failures policy defines them")
	fl.StringSliceVar(&runsFlags.Status, "status", nil, "only runs with one of these results, comma-separated")
	fl.StringVar(&runsFlags.Since, "since", "", "only runs still going or ended since: 24h, 7d, 2026-12-31 or an RFC3339 time")
	fl.StringVar(&runsFlags.Until, "until", "", "only runs created until, same forms as --since")
	fl.StringVar(&runsFlags.Trigger, "trigger", "", "only runs started by: cron, api, ui, cli, station, service, startup, hook")
	fl.StringVar(&runsFlags.Sort, "sort", "created", "created (newest first) or duration (longest first)")
	fl.IntVarP(&runsFlags.Limit, "limit", "n", 20, "how many runs to show, up to 1000")
	fl.BoolVar(&runsFlags.JSON, "json", false, "emit a machine-readable JSON document to stdout instead of the table")
	addRemoteFlags(runsCmd)
}

// runsStatuses is what --status takes: everything the API does, except its token
// for --failed, which reads like the end reason "failed".
var runsStatuses = slices.DeleteFunc(model.RunStatuses(), func(s string) bool { return s == model.FailureStatusToken })

// runsSortFields has only the orders that answer a question. Names are the
// command's own, so the API's fields can change without breaking a script.
var runsSortFields = map[string]string{"created": "createdAt", "duration": "duration"}

// refuseEmptyFlags: in a script an empty value is an unset variable, and would
// silently list everything.
func refuseEmptyFlags(cmd *cobra.Command, names ...string) error {
	for _, name := range names {
		if fl := cmd.Flags().Lookup(name); fl.Changed && strings.Trim(fl.Value.String(), "[]") == "" {
			return fmt.Errorf("--%s is empty; give it a value or leave it out", name)
		}
	}
	return nil
}

// params turns the flags into an API query. The API checks the values that are
// passed on as they are.
func (o runsOptions) params(now time.Time) (apiclient.RunsParams, error) {
	p := apiclient.RunsParams{
		TaskName: o.Target, Limit: o.Limit,
		Status: strings.Join(o.Status, ","), TriggeredBy: o.Trigger,
		SortField: runsSortFields[o.Sort], SortDirection: "desc", CollapseSkips: !o.EachSkip,
	}
	if p.SortField == "" {
		return p, fmt.Errorf("invalid --sort %q; use created or duration", o.Sort)
	}
	if o.Limit < 1 || o.Limit > runsMaxLimit {
		return p, fmt.Errorf("--limit must be between 1 and %d", runsMaxLimit)
	}
	if o.isRunID() && (o.Failed || len(o.Status) > 0 || o.Since != "" || o.Until != "" || o.Trigger != "") {
		return p, errors.New("a run ID already names one run, so it can't be combined with filters")
	}
	for _, s := range o.Status {
		if !slices.Contains(runsStatuses, s) {
			return p, fmt.Errorf("invalid --status %q; use one or more of: %s", s, strings.Join(runsStatuses, ", "))
		}
	}
	if o.Failed {
		if len(o.Status) > 0 {
			return p, errors.New("use either --failed or --status, not both")
		}
		p.Status = model.FailureStatusToken
	}
	var err error
	if p.ActiveSince, err = parseWhen("--since", o.Since, now, false); err != nil {
		return p, err
	}
	p.CreatedBefore, err = parseWhen("--until", o.Until, now, true)
	return p, err
}

// runsMaxLimit is the API's own cap on limit.
const runsMaxLimit = 1000

// parseWhen reads a duration ago, a date or a time. With endOfDay, a bare date
// means its last moment, so --until includes that day.
func parseWhen(flag, raw string, now time.Time, endOfDay bool) (time.Time, error) {
	if raw == "" {
		return time.Time{}, nil
	}
	if day, err := time.ParseInLocation(time.DateOnly, raw, now.Location()); err == nil {
		if endOfDay {
			return day.AddDate(0, 0, 1).Add(-time.Nanosecond), nil
		}
		return day, nil
	}
	for _, layout := range []string{time.RFC3339, time.DateTime, "2006-01-02 15:04", "2006-01-02T15:04:05", "2006-01-02T15:04"} {
		if at, err := time.ParseInLocation(layout, raw, now.Location()); err == nil {
			return at, nil
		}
	}
	if ago, err := config.ParseDuration(raw); err == nil && ago > 0 {
		return now.Add(-ago), nil
	}
	return time.Time{}, fmt.Errorf("invalid %s %q; use how long ago (24h, 7d), a date (2026-12-31), a time (\"2026-12-31 03:00\") or RFC3339", flag, raw)
}

// runsJSONDoc holds the first Limit matches. Total counts all of them.
type runsJSONDoc struct {
	SchemaVersion int         `json:"schemaVersion"`
	Error         string      `json:"error,omitempty"`
	Total         int64       `json:"total"`
	Runs          []model.Run `json:"runs"`
}

func runRuns(ctx context.Context, out io.Writer, f Flags, rf remoteFlags, opts runsOptions, asJSON bool) error {
	runs, total, err := fetchRuns(ctx, f, rf, opts)
	if err != nil {
		if asJSON {
			if werr := writeJSON(out, runsJSONDoc{SchemaVersion: jsonSchemaVersion, Runs: []model.Run{}, Error: err.Error()}); werr != nil {
				return werr
			}
		}
		return err
	}
	if asJSON {
		return writeJSON(out, runsJSONDoc{SchemaVersion: jsonSchemaVersion, Total: total, Runs: runs})
	}
	return renderRuns(out, runs, total)
}

func (o runsOptions) isRunID() bool {
	_, err := ulid.ParseStrict(o.Target)
	return err == nil
}

func fetchRuns(ctx context.Context, f Flags, rf remoteFlags, opts runsOptions) ([]model.Run, int64, error) {
	params, err := opts.params(time.Now())
	if err != nil {
		return nil, 0, err
	}
	client, baseURL, tasks, err := connectAndListTasks(ctx, f, rf)
	if err != nil {
		return nil, 0, err
	}
	if opts.isRunID() {
		run, err := client.GetRun(ctx, opts.Target)
		if err != nil {
			return nil, 0, controlError(err, baseURL, "read", opts.Target, true)
		}
		return []model.Run{*run}, 1, nil
	}
	if !params.ActiveSince.IsZero() {
		if err := requireActiveSince(ctx, client); err != nil {
			return nil, 0, err
		}
	}
	runs, total, err := client.ListRuns(ctx, params)
	if err != nil {
		return nil, 0, fmt.Errorf("list runs: %w", err)
	}
	if len(runs) == 0 && opts.Target != "" {
		return nil, total, checkTaskKnown(ctx, client, tasks, opts.Target)
	}
	return runs, total, nil
}

// requireActiveSince (to be dropped once 1.16 is rare) refuses a daemon from before 1.17, which ignores
// --since instead of failing: it finds runs that end in a far future.
func requireActiveSince(ctx context.Context, client *apiclient.Client) error {
	never := time.Date(9000, 1, 1, 0, 0, 0, 0, time.UTC)
	_, total, err := client.ListRuns(ctx, apiclient.RunsParams{Status: string(model.PhaseEnded), ActiveSince: never, Limit: 1})
	if err == nil && total > 0 {
		return errors.New("the daemon is older than 1.17 and can't search by time: upgrade it, or restart it if you already did")
	}
	return err
}

// checkTaskKnown: a removed task keeps its runs, so a name is unknown only when
// neither the config nor the history has it.
func checkTaskKnown(ctx context.Context, client *apiclient.Client, tasks []model.TaskResponse, name string) error {
	var names []string
	for _, t := range tasks {
		names = append(names, t.Name)
	}
	if slices.Contains(names, name) {
		return nil
	}
	if _, total, err := client.ListRuns(ctx, apiclient.RunsParams{TaskName: name, Limit: 1}); err != nil || total > 0 {
		return err
	}
	return unknownTaskError(name, names)
}

func renderRuns(out io.Writer, runs []model.Run, total int64) error {
	if len(runs) == 0 {
		_, err := fmt.Fprintln(out, "No runs match.")
		return err
	}
	w := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	fmt.Fprintln(w, "RUN ID\tTASK\tRESULT\tEXIT\tSTARTED\tDURATION\tTRIGGER")
	for i := range runs {
		r := &runs[i]
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			r.ID, r.TaskName, runResult(r), runExit(r), runStarted(r), runDuration(r), r.TriggeredBy)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if int64(len(runs)) < total {
		fmt.Fprintf(out, "\n%d of %d runs. Show more with -n, or narrow it down.\n", len(runs), total)
	}
	return nil
}

func runResult(r *model.Run) string {
	result := string(r.Status)
	if r.EndReason != nil {
		result = string(*r.EndReason)
		// The task's failures policy can disagree with the reason's name.
		if r.IsFailure && *r.EndReason == model.ReasonSuccess {
			result += " (counts as failed)"
		}
	}
	if r.RetryAttempt > 0 {
		result += fmt.Sprintf(" (retry %d)", r.RetryAttempt)
	}
	if r.SkipStreak != nil {
		result += fmt.Sprintf(" x%d", r.SkipStreak.Count)
	}
	return result
}

func runExit(r *model.Run) string {
	if r.Exit == nil || *r.Exit < 0 {
		return "-"
	}
	return strconv.Itoa(*r.Exit)
}

func runStarted(r *model.Run) string {
	if r.StartedAt == nil {
		return localTime(&r.CreatedAt)
	}
	return localTime(r.StartedAt)
}

func localTime(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.Local().Format(time.DateTime)
}

func runDuration(r *model.Run) string {
	if d, ok := r.Duration(); ok {
		return uikit.FormatElapsed(d)
	}
	if r.Status == model.PhaseRunning && r.StartedAt != nil {
		return textutil.FormatDuration(time.Since(*r.StartedAt)) + " so far"
	}
	return "-"
}
