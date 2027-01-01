// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/charmbracelet/colorprofile"
	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runlog"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/spf13/cobra"
)

var logsFlags struct {
	Follow bool
	Lines  string
	JSON   bool
	Grep   string
	Since  string
	Until  string
}

// logsCmd is read-only: targets use the stop/start grammar, but a glob also
// matches manual_trigger = false entries, since reading a log isn't control.
var logsCmd = &cobra.Command{
	Use:   "logs <target...>",
	Short: "Print or follow the output of tasks, services, and runs",
	Long: `Prints the captured output of one or more tasks, services, or runs from a
running daemon, then exits.

A target is a task name, a service name, a run ID, or a quoted shell-style
glob matched against task and service names ('web*', or '*' for everything).
A run ID selects that run. A name selects its active runs, or its most recent
finished run when none is active, so a crashed service still shows why it
died.

Each run's full log is printed by default. -n N prints only its last N lines,
-n +N only its first N. Lines keep their stream: what the task wrote to stderr
goes to stderr, so use 2>&1 to grep both. When the output mixes several tasks,
or several instances of one service, each line is prefixed with its source
('web#2 | ...'). How each finished run ended is reported on stderr.

With -f, runwisp logs keeps streaming new output, starting from the last 10
lines of each run. With a name or glob it also follows every new run of the
matching tasks, including tasks a later 'runwisp reload' adds, until you stop
it with Ctrl+C. With only run IDs it exits once those runs end.

With --grep, it searches every run that is still kept instead of printing one:
each match comes with its run's time, run ID and line number, newest run first.
The pattern is a regular expression (RE2) that ignores case; start it with (?-i)
to respect case. --since and --until pick the runs as in 'runwisp runs'. -n is
then how many matches to show, 50 by default. With --json, matches are
{"type":"match", ...} and a closing {"type":"summary", ...} says how many runs
were searched.

With --json, stdout carries one JSON object per line: {"type":"line", ...} for
each log line, and {"type":"end", ...} with the run's outcome (the same fields
as 'runwisp run --json') when a run ends.

The exit code reports whether the logs could be shown, not how the runs ended;
'runwisp run' is the command that exits with a task's exit code.

With --url (or RUNWISP_URL), logs come from a remote daemon instead, with the
same CHAP login and session caching as 'runwisp run --url'.`,
	Example: `  runwisp logs backup
  runwisp logs backup -n 50 | grep -i error
  runwisp logs -f web worker
  runwisp logs -f '*'
  runwisp logs 01J8Z3K9QK6VN8XG2R5F7T1C4M -n +20
  runwisp logs '*' --grep 'disk full|no space' --since 7d
  runwisp logs -f --json 'batch-*' | jq -r 'select(.type == "line") | .text'`,
	Args: func(_ *cobra.Command, args []string) error {
		if len(args) == 0 {
			return errors.New("name a task, a service or a run ID, or '*' for all of them")
		}
		return nil
	},
	RunE: func(cmd *cobra.Command, args []string) error {
		opts, err := parseLogsOptions(logsFlags.Follow, logsFlags.Lines, logsFlags.JSON)
		if err != nil {
			return err
		}
		if err := refuseEmptyFlags(cmd, "since", "until"); err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if cmd.Flags().Changed("grep") {
			return runLogsGrep(ctx, cmd.OutOrStdout(), cmd.ErrOrStderr(), flags, controlRemote, args, grepOptions{logsFlags.Grep, logsFlags.Since, logsFlags.Until}, opts)
		}
		if cmd.Flags().Changed("since") || cmd.Flags().Changed("until") {
			return errors.New("--since and --until only work with --grep; to find a run by time, use 'runwisp runs --since'")
		}
		return runLogs(ctx, cmd.OutOrStdout(), cmd.ErrOrStderr(), flags, controlRemote, args, opts)
	},
}

func init() {
	logsCmd.Flags().BoolVarP(&logsFlags.Follow, "follow", "f", false, "keep streaming new output; with a name or glob, also follow new runs")
	logsCmd.Flags().StringVarP(&logsFlags.Lines, "lines", "n", "", "print the last N lines of each run, or the first N with +N (default: all; 10 with --follow)")
	logsCmd.Flags().StringVar(&logsFlags.Grep, "grep", "", "search all kept runs for lines matching this regular expression, ignoring case")
	logsCmd.Flags().StringVar(&logsFlags.Since, "since", "", "with --grep, only runs still going or ended since: 24h, 7d, 2026-12-31 or an RFC3339 time")
	logsCmd.Flags().StringVar(&logsFlags.Until, "until", "", "with --grep, only runs created until, same forms as --since")
	logsCmd.Flags().BoolVar(&logsFlags.JSON, "json", false, "print one JSON object per line: log lines and run outcomes")
	addRemoteFlags(logsCmd)
}

// followTailLines is how much backlog -f replays per run when -n isn't given.
const followTailLines = 10

// logsOptions is the parsed flag set. Lines < 0 means every line; Head picks
// the first Lines lines instead of the last.
type logsOptions struct {
	Follow bool
	Head   bool
	Lines  int64
	JSON   bool
}

// parseLogsOptions takes -n as a string, because an int flag would read "+20"
// (a head) as 20 (a tail).
func parseLogsOptions(follow bool, lines string, jsonOut bool) (logsOptions, error) {
	opts := logsOptions{Follow: follow, Lines: -1, JSON: jsonOut}
	if lines == "" {
		if follow {
			opts.Lines = followTailLines
		}
		return opts, nil
	}
	digits, head := strings.CutPrefix(lines, "+")
	n, err := strconv.ParseUint(digits, 10, 63)
	if err != nil {
		return logsOptions{}, fmt.Errorf("invalid --lines %q: use N for the last N lines or +N for the first N", lines)
	}
	if head && follow {
		return logsOptions{}, errors.New("--lines +N (the first lines) can't be combined with --follow")
	}
	opts.Head, opts.Lines = head, int64(n)
	return opts, nil
}

func runLogs(ctx context.Context, out, errOut io.Writer, f Flags, rf remoteFlags, args []string, opts logsOptions) error {
	client, baseURL, tasks, err := connectAndListTasks(ctx, f, rf)
	if err != nil {
		return err
	}
	targets, runIDs, err := resolveTargets(args, tasks, true, allTargets)
	if err != nil {
		return err
	}

	// Subscribe before selecting runs, so a run starting in between is seen
	// either in the listing or as an event; the follower dedupes by ID.
	var events <-chan apiclient.RunStreamEvent
	if opts.Follow && len(targets) > 0 {
		if events, err = client.StreamRunEvents(ctx, ""); err != nil {
			return fmt.Errorf("open event stream: %w", err)
		}
	}

	// With --json or --follow, stdout carries records or the live stream, so the
	// "hasn't run yet" note goes to stderr.
	notRun := out
	if opts.JSON || opts.Follow {
		notRun = errOut
	}
	runs, err := selectRuns(ctx, client, baseURL, targets, runIDs, notRun)
	if err != nil {
		return err
	}
	sink := newLogSink(out, errOut, opts.JSON, tasks, targets, runIDs, runs)
	if opts.Follow {
		return followLogs(ctx, client, sink, runs, nil, events, livePatterns(args, runIDs), opts)
	}
	return printSnapshots(ctx, client, sink, runs, opts)
}

// logAttach is what --attach sets up before the verb dispatches: the stream is
// open and active runs are known, so a run the verb starts is seen as an event
// and streamed from its first line.
type logAttach struct {
	client *apiclient.Client
	tasks  []model.TaskResponse
	events <-chan apiclient.RunStreamEvent
	runs   []*model.Run
}

// openLogAttach subscribes to run events, then lists what is already running.
// A finished run is left out: it's not what the verb acted on.
//
// ponytail: nothing reads the event stream while the verb dispatches, so its
// events wait in the client channel and socket buffers. Only a dispatch long
// enough to fill those (a restart draining for minutes) makes the daemon drop
// the stream; reading it in a goroutine from here is the fix if that bites.
func openLogAttach(ctx context.Context, client *apiclient.Client, baseURL string, tasks, targets []model.TaskResponse, runIDs []string) (*logAttach, error) {
	a := &logAttach{client: client, tasks: tasks}
	var err error
	if len(targets) > 0 {
		if a.events, err = client.StreamRunEvents(ctx, ""); err != nil {
			return nil, fmt.Errorf("open event stream: %w", err)
		}
	}
	if a.runs, err = selectRuns(ctx, client, baseURL, targets, runIDs, nil); err != nil {
		return nil, err
	}
	return a, nil
}

// follow streams the runs of the targets the verb succeeded on. With replaced,
// the runs listed before dispatch are the ones the verb ended, so they are
// skipped.
func (a *logAttach) follow(ctx context.Context, out, errOut io.Writer, targets []model.TaskResponse, runIDs []string, replaced bool) error {
	names := responseNames(targets)
	runs := slices.DeleteFunc(a.runs, func(r *model.Run) bool {
		return !slices.Contains(names, r.TaskName) && !slices.Contains(runIDs, r.ID)
	})
	var skip []*model.Run
	if replaced {
		skip, runs = runs, nil
	}
	events := a.events
	if len(names) == 0 {
		events = nil // only run IDs succeeded: exit once they end
	}
	sink := newLogSink(out, errOut, false, a.tasks, targets, runIDs, runs)
	return followLogs(ctx, a.client, sink, runs, skip, events, names, logsOptions{Follow: true, Lines: followTailLines})
}

func selectRuns(ctx context.Context, client *apiclient.Client, baseURL string, targets []model.TaskResponse, runIDs []string, notRun io.Writer) ([]*model.Run, error) {
	runs, err := selectTaskRuns(ctx, client, targets, notRun)
	if err != nil {
		return nil, err
	}
	for _, id := range runIDs {
		run, err := client.GetRun(ctx, id)
		if err != nil {
			return nil, controlError(err, baseURL, "read", id, true)
		}
		runs = append(runs, run)
	}
	return runs, nil
}

// selectTaskRuns gives each task its active runs, oldest first, or else, when
// notRun is non-nil, its latest finished run. A task that never ran is reported
// on notRun.
func selectTaskRuns(ctx context.Context, client *apiclient.Client, targets []model.TaskResponse, notRun io.Writer) ([]*model.Run, error) {
	if len(targets) == 0 {
		return nil, nil
	}
	active, _, err := client.ListRuns(ctx, apiclient.RunsParams{Status: string(model.PhaseRunning), Limit: 1000})
	if err != nil {
		return nil, fmt.Errorf("list active runs: %w", err)
	}
	// ULIDs sort chronologically, so this puts every task's runs oldest first.
	slices.SortFunc(active, func(a, b model.Run) int { return strings.Compare(a.ID, b.ID) })

	var runs []*model.Run
	for _, t := range targets {
		mine := runsOf(active, t.Name)
		if len(mine) == 0 && notRun != nil {
			last, _, err := client.ListRuns(ctx, apiclient.RunsParams{TaskName: t.Name, Status: string(model.PhaseEnded), Limit: 1})
			if err != nil {
				return nil, fmt.Errorf("list runs of %q: %w", t.Name, err)
			}
			if len(last) == 0 {
				_, _ = fmt.Fprintf(notRun, "%s hasn't run yet.\n", t.Name)
				continue
			}
			mine = []*model.Run{&last[0]}
		}
		runs = append(runs, mine...)
	}
	return runs, nil
}

func runsOf(runs []model.Run, taskName string) []*model.Run {
	var out []*model.Run
	for i := range runs {
		if runs[i].TaskName == taskName {
			out = append(out, &runs[i])
		}
	}
	return out
}

func printSnapshots(ctx context.Context, client *apiclient.Client, sink *logSink, runs []*model.Run, opts logsOptions) error {
	for _, run := range runs {
		if err := printRunLog(ctx, client, sink, run, opts); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
	}
	return nil
}

func printRunLog(ctx context.Context, client *apiclient.Client, sink *logSink, run *model.Run, opts logsOptions) error {
	if opts.Lines != 0 {
		if err := printLogLines(ctx, client, sink, run, opts); err != nil {
			return fmt.Errorf("read log of run %s: %w", run.ID, err)
		}
	}
	if run.Status == model.PhaseEnded {
		sink.end(run)
	}
	return nil
}

// printLogLines stops at the line count the first page saw, so a run still
// writing can't keep it going.
func printLogLines(ctx context.Context, client *apiclient.Client, sink *logSink, run *model.Run, opts logsOptions) error {
	from, limit := opts.firstPage()
	page, err := client.GetLogPage(ctx, run.ID, from, limit)
	if err != nil {
		return err
	}
	start, end := opts.window(page)
	if page.FirstAvailable > start {
		slog.Warn("Earlier log lines were rotated away; raise log_max_size to keep more",
			"task", run.TaskName, "run", run.ID, "first_available_line", page.FirstAvailable)
	}
	for len(page.Lines) > 0 {
		next := sink.lines(run, page.Lines, end)
		if next >= end {
			return nil
		}
		if page, err = client.GetLogPage(ctx, run.ID, next, min(end-next, server.LogPageMaxLimit)); err != nil {
			return err
		}
	}
	return nil
}

func (o logsOptions) tail() bool { return !o.Head && o.Lines > 0 }

func (o logsOptions) firstPage() (from, limit int64) {
	switch {
	case o.tail():
		return -o.Lines, server.LogPageMaxLimit
	case o.Head:
		return 0, min(o.Lines, server.LogPageMaxLimit)
	}
	return 0, server.LogPageMaxLimit
}

// window is the line range [start, end) to print. start is not clamped to
// rotation, so a caller can tell whether rotation cut into the selection.
func (o logsOptions) window(page server.LogPageBody) (start, end int64) {
	end = page.TotalLines
	switch {
	case o.tail():
		start = max(end-o.Lines, 0)
	case o.Head:
		end = min(end, page.FirstAvailable+o.Lines)
	}
	return start, end
}

// livePatterns are the args new runs are matched against: every name and glob
// (so a task added by a reload still matches), minus the run IDs.
func livePatterns(args, runIDs []string) []string {
	return slices.DeleteFunc(slices.Clone(args), func(a string) bool { return slices.Contains(runIDs, a) })
}

func matchesAny(patterns []string, name string) bool {
	return slices.ContainsFunc(patterns, func(p string) bool {
		ok, _ := path.Match(p, name)
		return ok
	})
}

// followLogs streams the selected runs, plus every new run of a matching task
// when events is set, until ctx is cancelled. Without events it returns once all
// runs have ended. Events about the skip runs are ignored.
// ponytail: one SSE stream per followed run. A remote daemon allows 16 streams
// per client IP, so -f over --url tops out around 15 live runs; a server-side
// multiplexed log stream is the upgrade if that ever matters.
func followLogs(ctx context.Context, client *apiclient.Client, sink *logSink, runs, skip []*model.Run, events <-chan apiclient.RunStreamEvent, patterns []string, opts logsOptions) error {
	// Ctrl+C can close the event stream before the cancel reaches the ctx derived
	// here, so a closed stream is judged against the caller's ctx.
	streamCtx := ctx
	ctx, cancel := context.WithCancel(ctx)
	fl := &logFollower{ctx: ctx, cancel: cancel, client: client, sink: sink, patterns: patterns,
		results: make(chan error), tracked: map[string]bool{}}
	for _, r := range skip {
		fl.tracked[r.ID] = true
	}

	if err := fl.start(runs, opts); err != nil {
		return fl.stop(err)
	}
	for events != nil || fl.active > 0 {
		select {
		case <-ctx.Done():
			return fl.stop(nil)
		case err := <-fl.results:
			fl.active--
			if err != nil {
				return fl.stop(err)
			}
		case ev, ok := <-events:
			if !ok {
				if streamCtx.Err() != nil {
					return fl.stop(nil)
				}
				return fl.stop(errors.New("lost the connection to the daemon"))
			}
			fl.onEvent(ev)
		}
	}
	return fl.stop(nil)
}

// logFollower is the state of one `logs -f`. Only followLogs' goroutine
// touches it; each run's stream goroutine reports back on results.
type logFollower struct {
	ctx      context.Context
	cancel   context.CancelFunc
	client   *apiclient.Client
	sink     *logSink
	patterns []string
	results  chan error
	// ponytail: tracked keeps every run ID seen for the life of the follow, so
	// a late event never reports a run twice. ~50 bytes a run: a minutely cron
	// adds ~2 MB a month. Prune ended runs after a grace period if that matters.
	tracked map[string]bool
	active  int
}

// start streams each selected run from its backlog. An ended run gets its tail
// and outcome printed instead.
func (fl *logFollower) start(runs []*model.Run, opts logsOptions) error {
	for _, run := range runs {
		if run.Status == model.PhaseEnded {
			fl.tracked[run.ID] = true
			if err := printRunLog(fl.ctx, fl.client, fl.sink, run, opts); err != nil {
				return err
			}
			continue
		}
		from, err := backlogStart(fl.ctx, fl.client, run, opts.Lines)
		if err != nil {
			return err
		}
		fl.follow(run, from)
	}
	return nil
}

func (fl *logFollower) follow(run *model.Run, from int64) {
	fl.tracked[run.ID] = true
	fl.active++
	go func() { fl.results <- followOneRun(fl.ctx, fl.client, fl.sink, run, from) }()
}

// onEvent follows a new run of a matching task from its first line. A run that
// ended without starting (missed, skipped, queue_full) has only an outcome.
func (fl *logFollower) onEvent(ev apiclient.RunStreamEvent) {
	run := fl.newRun(ev)
	switch {
	case run == nil:
	case ev.Type == string(events.EventRunStarted) || run.StartedAt != nil:
		fl.follow(run, 0)
	default:
		fl.tracked[run.ID] = true
		fl.sink.end(run)
	}
}

// stop cancels every stream and waits, so none writes after followLogs returns.
func (fl *logFollower) stop(err error) error {
	fl.cancel()
	for ; fl.active > 0; fl.active-- {
		<-fl.results
	}
	return err
}

// newRun returns the run an event announces when it is new to this follow and
// belongs to a matching task, else nil.
func (fl *logFollower) newRun(ev apiclient.RunStreamEvent) *model.Run {
	switch ev.Type {
	case string(events.EventRunStarted), string(events.EventRunCompleted), string(events.EventRunFailed):
	default:
		return nil
	}
	var body server.RunEventBody
	if err := json.Unmarshal(ev.Data, &body); err != nil || body.Run == nil {
		return nil
	}
	if fl.tracked[body.Run.ID] || !matchesAny(fl.patterns, body.Run.TaskName) {
		return nil
	}
	return body.Run
}

// backlogStart is the line to stream from to replay the last n lines; n == 0
// means the current end of the log.
func backlogStart(ctx context.Context, client *apiclient.Client, run *model.Run, n int64) (int64, error) {
	page, err := client.GetLogPage(ctx, run.ID, -1, 1)
	if err != nil {
		return 0, fmt.Errorf("read log of run %s: %w", run.ID, err)
	}
	return max(page.TotalLines-n, page.FirstAvailable), nil
}

// followOneRun streams run's log from line `from`, then reports its outcome. It
// returns nil when ctx is cancelled.
func followOneRun(ctx context.Context, client *apiclient.Client, sink *logSink, run *model.Run, from int64) error {
	done, err := followRunLog(ctx, client, run.TaskName, run.ID, from, defaultFollowPace, func(l server.LogLineEntry) {
		sink.line(run, l)
	})
	switch {
	case errors.Is(err, errLogStreamStalled):
		return fmt.Errorf("could not open the log stream of run %s: the daemon kept closing it", run.ID)
	case err != nil:
		return fmt.Errorf("follow run %s: %w", run.ID, err)
	case !done:
		return nil
	}
	final, err := fetchTerminalRun(ctx, client, run.TaskName, run.ID)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("fetch final state of run %s: %w", run.ID, err)
	}
	sink.end(final)
	return nil
}

// logSink's mutex keeps lines from concurrently followed runs whole.
type logSink struct {
	mu     sync.Mutex
	out    io.Writer
	errOut io.Writer
	enc    *json.Encoder // nil in text mode

	// prefix depends on the targets and the config only, never on which runs are
	// live, so a script sees the same shape every time.
	prefix bool
	width  int
	color  bool
	colors map[string]string
	multi  map[string]int // instance count of each service with more than one
}

func newLogSink(out, errOut io.Writer, jsonOut bool, tasks, targets []model.TaskResponse, runIDs []string, runs []*model.Run) *logSink {
	s := &logSink{out: out, errOut: errOut, colors: map[string]string{}, multi: map[string]int{}}
	if jsonOut {
		s.enc = json.NewEncoder(out)
		s.enc.SetEscapeHTML(false)
		return s
	}
	for _, t := range tasks {
		if t.Kind.IsService() && t.Instances > 1 {
			s.multi[t.Name] = t.Instances
		}
	}
	s.prefix = len(targets)+len(runIDs) > 1
	for _, t := range targets {
		if s.multi[t.Name] > 0 {
			s.prefix = true
		}
		s.width = max(s.width, len(model.InstanceLabel(t.Name, t.Instances-1, s.multi[t.Name])))
	}
	for _, r := range runs {
		s.width = max(s.width, len(s.label(r)))
	}
	s.color = colorprofile.Detect(out, os.Environ()) >= colorprofile.ANSI
	return s
}

type logLineRecord struct {
	Type  string `json:"type"`
	Task  string `json:"task"`
	RunID string `json:"runId"`
	server.LogLineEntry
}

// logEndRecord is the `run --json` document, tagged so it can share the stream
// with log lines.
type logEndRecord struct {
	Type string `json:"type"`
	runJSONDoc
}

func (s *logSink) line(run *model.Run, l server.LogLineEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.enc != nil {
		_ = s.enc.Encode(logLineRecord{Type: "line", Task: run.TaskName, RunID: run.ID, LogLineEntry: l})
		return
	}
	writeLogLine(s.out, s.errOut, l.Stream, l.Text, s.linePrefix(run))
}

// lines prints a page's lines below end and returns the next line to fetch.
func (s *logSink) lines(run *model.Run, lines []server.LogLineEntry, end int64) int64 {
	for _, l := range lines {
		if l.N >= end {
			return end
		}
		s.line(run, l)
	}
	return lines[len(lines)-1].N + 1
}

func (s *logSink) end(run *model.Run) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.enc != nil {
		_ = s.enc.Encode(logEndRecord{Type: "end", runJSONDoc: newExecJSONDoc(run.TaskName, run)})
		return
	}
	runlog.LogEnded(run)
}

func (s *logSink) label(run *model.Run) string {
	return model.InstanceLabel(run.TaskName, run.InstanceIndex, s.multi[run.TaskName])
}

// Red is left out: the CLI keeps it for errors.
var logPrefixColors = []string{"36", "33", "32", "35", "34", "96", "93", "92", "95", "94"}

func (s *logSink) linePrefix(run *model.Run) string {
	if !s.prefix {
		return ""
	}
	p := padTo(s.label(run), s.width) + " | "
	if !s.color {
		return p
	}
	c, ok := s.colors[run.TaskName]
	if !ok {
		c = logPrefixColors[len(s.colors)%len(logPrefixColors)]
		s.colors[run.TaskName] = c
	}
	return "\x1b[" + c + "m" + p + "\x1b[0m"
}
