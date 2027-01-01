// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"log/slog"

	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/datadir"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/procstat"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/spf13/cobra"
)

var runFlags struct {
	remoteFlags
	Daemon     bool
	Standalone bool
	Detach     bool
	JSON       bool
	Params     []string
}

// runLineOut is where a run's stdout lines go: stderr in --json mode, so stdout
// carries only the final document.
func runLineOut(asJSON bool) io.Writer {
	if asJSON {
		return os.Stderr
	}
	return os.Stdout
}

// runCmd dispatches over the REST API when a daemon owns this data dir, and
// otherwise runs the task in-process.
var runCmd = &cobra.Command{
	Use:        "run <task-name>",
	SuggestFor: []string{"trigger", "exec"},
	Short:      "Run a task and stream its output",
	Long: `Runs the named task and streams its log lines to stdout/stderr. Exits with
the task's exit code.

With --url (or RUNWISP_URL) set, the run is dispatched to a remote daemon over
the network: RunWisp logs in (CHAP), triggers the task, follows its live log
stream, and exits with the task's exit code — ideal for automation scripts and
CI. The password comes from --password or RUNWISP_PASSWORD, and the resulting
session token is cached so repeated calls don't re-authenticate.

Without --url, the run is local. If a daemon is running against the same data
dir, ` + "`runwisp run`" + ` dispatches the run through its REST API and follows the
live log stream. With no daemon running, the task is executed in this CLI
process from runwisp.toml.

Use --daemon to require a running daemon (and fail fast if none is up), or
--standalone to require in-process execution (and refuse if a daemon owns the
data dir). Without either flag, the local mode is auto-detected.

With --detach, the daemon starts the run and the command exits at once with the
run ID on stdout. Look it up later with 'runwisp runs <run-id>'.

With --json, the run's outcome is printed to stdout as a single JSON document
(run id, status, exit code, duration, failed) once it finishes; live log lines
are diverted to stderr so stdout stays machine-readable.`,
	Example: `  runwisp run backup
  runwisp run backup --json          # print the run outcome as JSON
  runwisp run backup --detach        # print the run ID, don't wait
  runwisp run deploy --standalone    # run in-process, no daemon needed
  runwisp run build --url https://ci.example.com --password "$RUNWISP_PASSWORD"
  runwisp run backup --param source=/data --param dest=/mnt/backup`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		exitCode, err := runTaskCLI(cmd.Context(), os.Stdout, args[0], flags)
		if err != nil {
			return err
		}
		if exitCode != 0 {
			os.Exit(exitCode)
		}
		return nil
	},
}

// runTaskCLI writes the --json error document to w on failure, since the run
// never produced its own.
func runTaskCLI(ctx context.Context, w io.Writer, taskName string, f Flags) (int, error) {
	var exitCode int
	var err error
	if runFlags.Daemon && runFlags.Standalone {
		err = errors.New("--daemon and --standalone are mutually exclusive")
	} else {
		exitCode, err = runExec(ctx, taskName, f)
	}
	if err != nil {
		if runFlags.JSON {
			_ = writeJSON(w, newExecErrorJSONDoc(taskName, err))
		}
		return exitCode, err
	}
	return exitCode, nil
}

func init() {
	runCmd.Flags().BoolVar(&runFlags.Daemon, "daemon", false, "require a running daemon and dispatch through its API")
	runCmd.Flags().BoolVar(&runFlags.Standalone, "standalone", false, "require no daemon and run the task in-process")
	runCmd.Flags().StringVar(&runFlags.URL, "url", "", "trigger the task on a remote daemon at this base URL (env: RUNWISP_URL)")
	runCmd.Flags().StringVar(&runFlags.Password, "password", "", "remote daemon password for --url (env: RUNWISP_PASSWORD)")
	runCmd.Flags().BoolVar(&runFlags.Detach, "detach", false, "start the run on the daemon, print its run ID and exit without waiting for it")
	runCmd.Flags().BoolVar(&runFlags.JSON, "json", false, "print the run outcome as a JSON document to stdout (log lines go to stderr)")
	runCmd.Flags().StringArrayVar(&runFlags.Params, "param", nil, "supply a task parameter as key=value (repeatable); unset parameters use their declared default")
}

// parseParamFlags leaves unmentioned keys out of the map, so they resolve to the
// task's declared default. The CLI has no syntax for the API's explicit omit (a
// key mapped to nil).
func parseParamFlags(raw []string) (map[string]*string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	params := make(map[string]*string, len(raw))
	for _, kv := range raw {
		key, value, ok := strings.Cut(kv, "=")
		if !ok {
			return nil, fmt.Errorf("invalid --param %q: expected key=value", kv)
		}
		params[key] = &value
	}
	return params, nil
}

func runExec(ctx context.Context, taskName string, f Flags) (int, error) {
	params, err := parseParamFlags(runFlags.Params)
	if err != nil {
		return 0, err
	}

	if remoteURL, password := runFlags.resolve(); remoteURL != "" {
		if runFlags.Daemon || runFlags.Standalone {
			return 0, errors.New("--url cannot be combined with --daemon or --standalone")
		}
		return runExecViaRemote(ctx, taskName, remoteURL, password, runFlags.Detach, runFlags.JSON, params)
	}

	daemonUp := isDaemonRunning(f)

	if runFlags.Detach && runFlags.Standalone {
		return 0, errors.New("--detach cannot be combined with --standalone: without a daemon, the run ends with this command")
	}
	if (runFlags.Daemon || runFlags.Detach) && !daemonUp {
		return 0, noDaemonError(f)
	}
	if runFlags.Standalone && daemonUp {
		return 0, fmt.Errorf("--standalone was set but a daemon is already running on data dir %q", f.DataDir)
	}

	if daemonUp {
		return runExecViaDaemon(ctx, taskName, f, params, runFlags.Detach, runFlags.JSON)
	}
	return runExecStandalone(taskName, f, params, runFlags.JSON)
}

// isDaemonRunning guards the standalone path, as two writers on one SQLite file
// would corrupt state. It checks the lock, not the PID, because a starting
// daemon holds the lock before it writes its PID.
func isDaemonRunning(f Flags) bool {
	return datadir.PidFileLocked(datadir.PidFilePath(clientDataDir(f)))
}

func runExecViaDaemon(ctx context.Context, taskName string, f Flags, params map[string]*string, detach, asJSON bool) (int, error) {
	client, err := connectLocal(ctx, f)
	if err != nil {
		return 0, err
	}

	run, err := client.TriggerRun(ctx, taskName, params, "cli")
	if err != nil {
		if apiclient.IsHTTPStatus(err, http.StatusNotFound) {
			return 0, unknownTaskError(taskName, daemonTaskNames(ctx, client))
		}
		return 0, fmt.Errorf("trigger %q: %w", taskName, err)
	}

	slog.Info("Task triggered", "name", taskName, "run", run.ID)
	if detach {
		return 0, reportDetached(taskName, run, asJSON)
	}
	return followToOutcome(ctx, client, taskName, run.ID, asJSON)
}

func reportDetached(taskName string, run *model.Run, asJSON bool) error {
	if asJSON {
		return writeJSON(os.Stdout, newExecJSONDoc(taskName, run))
	}
	_, err := fmt.Println(run.ID)
	return err
}

func followToOutcome(ctx context.Context, client *apiclient.Client, taskName, runID string, asJSON bool) (int, error) {
	final, err := followRun(ctx, client, taskName, runID, defaultFollowPace, runLineOut(asJSON))
	if err != nil {
		return 0, err
	}
	return reportOutcome(taskName, final, asJSON)
}

func reportOutcome(taskName string, run *model.Run, asJSON bool) (int, error) {
	if asJSON {
		return exitCodeFromRun(run), writeJSON(os.Stdout, newExecJSONDoc(taskName, run))
	}
	logRunOutcome(taskName, run)
	return exitCodeFromRun(run), nil
}

// dialRemote returns a cert-pinned client for a remote daemon after a health
// check. It does not authenticate.
func dialRemote(ctx context.Context, baseURL, password string) (*apiclient.Client, error) {
	client := apiclient.NewPinned(baseURL, password, certPinStore{})

	// Health is public, so probing it first reports an unreachable daemon as such
	// rather than as a login failure. A pinned-cert mismatch also surfaces here.
	if err := client.HealthCheck(ctx); err != nil {
		if mismatch, ok := errors.AsType[*apiclient.CertPinMismatchError](err); ok {
			return nil, certPinMismatchError(baseURL, mismatch)
		}
		return nil, remoteUnreachableError(baseURL, err)
	}
	return client, nil
}

// connectRemote dials a remote daemon, then reuses the session password opened
// before or logs in with it.
func connectRemote(ctx context.Context, baseURL, password string) (*apiclient.Client, error) {
	client, err := dialRemote(ctx, baseURL, password)
	if err != nil {
		return nil, err
	}

	// An expired token surfaces as a 401 on the first real call, which the caller
	// re-authenticates and retries.
	if cached := loadCachedToken(baseURL, password); cached != "" {
		client.SetToken(cached)
		return client, nil
	}
	if err := authenticateRemote(ctx, client, baseURL, password); err != nil {
		return nil, err
	}
	return client, nil
}

func runExecViaRemote(ctx context.Context, taskName, baseURL, password string, detach, asJSON bool, params map[string]*string) (int, error) {
	client, err := connectRemote(ctx, baseURL, password)
	if err != nil {
		return 0, err
	}

	run, err := triggerRemote(ctx, client, taskName, baseURL, password, params)
	if err != nil {
		return 0, err
	}

	slog.Info("Task triggered", "name", taskName, "run", run.ID, "url", baseURL)

	if detach {
		return 0, reportDetached(taskName, run, asJSON)
	}
	return followToOutcome(ctx, client, taskName, run.ID, asJSON)
}

// authenticateRemote does nothing for a daemon that runs with RUNWISP_AUTH=off.
func authenticateRemote(ctx context.Context, client *apiclient.Client, baseURL, password string) error {
	if status, err := client.AuthStatus(ctx); err == nil && !status.AuthRequired {
		return nil
	}
	if password == "" {
		return remoteAuthRequiredError(baseURL)
	}
	if err := client.Authenticate(ctx); err != nil {
		return remoteLoginError(err, baseURL)
	}
	storeCachedToken(baseURL, password, client.Token())
	return nil
}

func remoteLoginError(err error, baseURL string) error {
	if authErr := remoteAuthError(err, baseURL); authErr != nil {
		return authErr
	}
	return fmt.Errorf("authenticate with %s: %w", baseURL, err)
}

// withSessionRetry runs call, logging in again and retrying once if a cached
// session expired (401). baseURL is empty for the local socket, which has no
// session.
func withSessionRetry(ctx context.Context, client *apiclient.Client, baseURL, password string, call func() error) error {
	err := call()
	if baseURL != "" && errors.Is(err, apiclient.ErrUnauthorized) {
		if authErr := authenticateRemote(ctx, client, baseURL, password); authErr != nil {
			return authErr
		}
		err = call()
	}
	if authErr := remoteAuthError(err, baseURL); authErr != nil {
		return authErr
	}
	return err
}

func triggerRemote(ctx context.Context, client *apiclient.Client, taskName, baseURL, password string, params map[string]*string) (*model.Run, error) {
	var run *model.Run
	err := withSessionRetry(ctx, client, baseURL, password, func() (err error) {
		run, err = client.TriggerRun(ctx, taskName, params, "cli")
		return err
	})
	if err != nil {
		switch {
		case apiclient.IsHTTPStatus(err, http.StatusNotFound):
			return nil, unknownTaskError(taskName, daemonTaskNames(ctx, client))
		case apiclient.IsHTTPStatus(err, http.StatusForbidden):
			return nil, remoteManualTriggerDisabledError(taskName)
		default:
			return nil, fmt.Errorf("trigger %q: %w", taskName, err)
		}
	}
	return run, nil
}

func followRun(ctx context.Context, client *apiclient.Client, taskName, runID string, pace followPace, lineOut io.Writer) (*model.Run, error) {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Line numbers are zero-indexed; from=0 replays every line of a fresh run.
	done, err := followRunLog(ctx, client, taskName, runID, 0, pace, func(l server.LogLineEntry) {
		writeLogLine(lineOut, os.Stderr, l.Stream, l.Text, "")
	})
	if err != nil && !errors.Is(err, errLogStreamStalled) {
		return nil, err
	}
	if done {
		run, getErr := fetchTerminalRun(context.Background(), client, taskName, runID)
		if getErr != nil {
			return nil, fmt.Errorf("fetch final run state: %w", getErr)
		}
		return run, nil
	}
	// The stream never delivered a Done event, so take the exit code from the
	// persisted state. ctx is cancelled after Ctrl+C, hence the fresh context.
	final, err := client.GetRun(context.Background(), runID)
	if err != nil {
		return nil, fmt.Errorf("fetch final run state: %w", err)
	}
	return final, nil
}

// One second in total, far longer than a single row write needs.
const (
	terminalFetchAttempts = 20
	terminalFetchBackoff  = 50 * time.Millisecond
)

// fetchTerminalRun fetches the run behind an SSE Done event, re-reading while the
// row reads non-terminal. Such a row is a write not visible yet; trusting its nil
// end_reason would exit 0 for a failed run. The daemon flushes before publishing,
// so the first read normally succeeds.
func fetchTerminalRun(ctx context.Context, client *apiclient.Client, taskName, runID string) (*model.Run, error) {
	var run *model.Run
	var err error
	for attempt := range terminalFetchAttempts {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(terminalFetchBackoff):
			}
		}
		run, err = client.GetRun(ctx, runID)
		if err == nil && run.Status == model.PhaseEnded {
			return run, nil
		}
	}
	if err != nil {
		return nil, err
	}
	// A wrong exit code must not pass unremarked.
	slog.Warn("Run reported done but its state still reads non-terminal; exit code may be wrong",
		"task", taskName, "run", runID, "status", run.Status)
	return run, nil
}

func daemonTaskNames(ctx context.Context, client *apiclient.Client) []string {
	tasks, err := client.ListTasks(ctx)
	if err != nil {
		return nil
	}
	return responseNames(tasks)
}

func responseNames(tasks []model.TaskResponse) []string {
	names := make([]string, len(tasks))
	for i, t := range tasks {
		names[i] = t.Name
	}
	return names
}

// exitCodeFromRun returns the process's own code when it failed, and 1 when
// RunWisp ended the run as unsuccessful although the process exited 0 or never
// ran (a `failures` match, a handled timeout or stop, a skipped run).
func exitCodeFromRun(run *model.Run) int {
	if run == nil || run.EndReason == nil || *run.EndReason == model.ReasonSuccess {
		return 0
	}
	if run.ExitCode() <= 0 {
		return 1
	}
	return run.ExitCode()
}

// runExecStandalone requires that no daemon owns the data dir; the caller has
// checked isDaemonRunning.
func runExecStandalone(taskName string, f Flags, params map[string]*string, asJSON bool) (int, error) {
	cfg, err := config.Load(f.CfgFile)
	if err != nil {
		return 0, configLoadError(f, err)
	}

	var target *model.Task
	names := make([]string, 0, len(cfg.Tasks))
	for i := range cfg.Tasks {
		names = append(names, cfg.Tasks[i].Name)
		if cfg.Tasks[i].Name == taskName {
			target = &cfg.Tasks[i]
		}
	}
	if target == nil {
		return 0, unknownTaskError(taskName, names)
	}
	// Standalone bypasses the server's trigger guard, so it must enforce
	// manual_trigger and the service rule itself.
	switch target.CheckTrigger() {
	case model.TriggerBlockedService:
		return 0, fmt.Errorf("task %q: %w", taskName, server.ErrServiceNotRunnable)
	case model.TriggerBlockedManualDisabled:
		return 0, standaloneManualTriggerDisabledError(taskName)
	}
	if _, ok := target.ExecutionDef.(*model.SDKExecution); ok {
		return 0, standaloneSDKTaskError(taskName)
	}

	if err := ensureDataDir(f); err != nil {
		return 0, err
	}
	eventBus := events.NewEventBus()
	// An empty fingerprint keeps this run's container labels distinct from any
	// daemon's, so it never reclaims a live daemon's container.
	var sampler *procstat.Sampler // only max_memory needs one here
	if target.MaxMemoryValue() > 0 {
		sampler = procstat.New()
	}
	exec := initExecutor(cfg, eventBus, f.LogDir(), "", sampler, nil, nil)

	taskManager := runtime.NewTaskManager(exec, eventBus, time.Now)
	defer taskManager.Shutdown()

	taskManager.UpsertTask(target)

	done := make(chan *events.RunEvent, 1)
	unsubLog := eventBus.Subscribe(events.EventLogLine, runLogLineHandler(taskName, runLineOut(asJSON)))
	defer unsubLog()

	termHandler := runTerminalHandler(taskName, done)
	unsubComplete := eventBus.Subscribe(events.EventRunCompleted, termHandler)
	defer unsubComplete()
	unsubFailed := eventBus.Subscribe(events.EventRunFailed, termHandler)
	defer unsubFailed()

	run, err := taskManager.TriggerRunWithOptions(taskName, runtime.TriggerRunOptions{
		TriggeredBy: model.TriggeredByCLI,
		Params:      params,
	})
	if err != nil {
		return 0, fmt.Errorf("failed to trigger task %q: %w", taskName, err)
	}

	slog.Info("Task triggered", "name", taskName, "run", run.ID)

	result := <-done

	return reportOutcome(taskName, result.Run, asJSON)
}

func logRunOutcome(taskName string, run *model.Run) {
	level, msg, args := runOutcomeLog(taskName, run)
	if msg != "" {
		slog.Log(context.Background(), level, msg, args...)
	}
}

func runOutcomeLog(taskName string, run *model.Run) (slog.Level, string, []any) {
	if run == nil || run.EndReason == nil {
		return slog.LevelInfo, "", nil
	}
	args := []any{"name", taskName, "reason", string(*run.EndReason)}
	if d, ok := run.Duration(); ok {
		args = append(args, "duration", d.Round(time.Millisecond).String())
	}
	switch {
	case *run.EndReason == model.ReasonSuccess:
		return slog.LevelInfo, "Task completed", args
	case run.NeverStarted():
		return slog.LevelError, "Task didn't start", args
	case run.IsFailure:
		return slog.LevelError, "Task failed", append(args, "exit", exitCodeFromRun(run))
	default:
		return slog.LevelWarn, "Task did not complete", append(args, "exit", exitCodeFromRun(run))
	}
}

func runLogLineHandler(taskName string, lineOut io.Writer) func(events.Event) {
	return func(e events.Event) {
		ll, ok := e.Data.(events.LogLineEvent)
		if !ok || ll.TaskName != taskName {
			return
		}
		writeLogLine(lineOut, os.Stderr, ll.Stream, ll.Text, "")
	}
}

func runTerminalHandler(taskName string, done chan<- *events.RunEvent) func(events.Event) {
	return func(e events.Event) {
		if re, ok := e.Data.(events.RunEvent); ok && re.Run != nil && re.Run.TaskName == taskName {
			done <- &re
		}
	}
}
