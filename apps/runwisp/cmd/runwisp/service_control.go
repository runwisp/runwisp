// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/autostart"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/spf13/cobra"
)

// remoteFlags is what the control verbs share to reach a remote daemon.
type remoteFlags struct {
	URL      string
	Password string
	// Token is a unit's hook token: it acts through the hook routes instead of a
	// password session.
	Token string
}

// controlRemote is shared by the control verbs, as only one command runs per
// process.
var controlRemote remoteFlags

func addRemoteFlags(cmd *cobra.Command) {
	cmd.Flags().StringVar(&controlRemote.URL, "url", "", "act on a remote daemon at this base URL (env: RUNWISP_URL)")
	cmd.Flags().StringVar(&controlRemote.Password, "password", "", "remote daemon password for --url (env: RUNWISP_PASSWORD)")
}

func addTokenFlag(cmd *cobra.Command) {
	cmd.Flags().StringVar(&controlRemote.Token, "token", "", "act with one of the unit's hook_tokens instead of a password; needs --url (env: RUNWISP_HOOK_TOKEN)")
}

// controlAttach backs --attach, shared like controlRemote.
var controlAttach bool

func addAttachFlag(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&controlAttach, "attach", false, "then follow the targets' logs, like 'runwisp logs -f'")
}

var errAttachNeedsTarget = errors.New("--attach needs a target: it follows the logs of the tasks and services you name")

// resolve falls back to RUNWISP_URL and RUNWISP_PASSWORD.
func (rf remoteFlags) resolve() (url, password string) {
	return cmp.Or(rf.URL, os.Getenv("RUNWISP_URL")), cmp.Or(rf.Password, os.Getenv("RUNWISP_PASSWORD"))
}

func (rf remoteFlags) hookToken() string {
	return cmp.Or(rf.Token, os.Getenv("RUNWISP_HOOK_TOKEN"))
}

// controlFunc matches method expressions like (*apiclient.Client).StopTask.
type controlFunc func(c *apiclient.Client, ctx context.Context, name string) error

type targetFilter struct {
	eligible func(model.TaskResponse) bool
	noun     string
}

// controlVerb is one control action. replaces marks a verb that ends the active
// runs to start new ones, so --attach follows only the new ones. hook is the hook
// action behind --token, empty when no hook route performs the verb.
type controlVerb struct {
	verb, done   string
	act, stopRun controlFunc
	filter       targetFilter
	replaces     bool
	hook         model.HookAction
}

var (
	startVerb = controlVerb{verb: "start", done: "started", filter: controllableTargets, hook: model.HookStart,
		act: func(c *apiclient.Client, ctx context.Context, name string) error {
			return c.StartTask(ctx, name, "cli")
		}}
	stopVerb = controlVerb{verb: "stop", done: "stopped", filter: controllableTargets, hook: model.HookStop,
		act: (*apiclient.Client).StopTask, stopRun: (*apiclient.Client).StopRun}
	restartVerb = controlVerb{verb: "restart", done: "restarted", filter: controllableTargets, replaces: true, hook: model.HookRestart,
		act: func(c *apiclient.Client, ctx context.Context, name string) error {
			return c.RestartTask(ctx, name, "cli")
		}}
	pauseVerb  = controlVerb{verb: "pause", done: "paused", filter: pausableTargets, act: (*apiclient.Client).PauseTask}
	resumeVerb = controlVerb{verb: "resume", done: "resumed", filter: pausedTargets, act: (*apiclient.Client).ResumeTask}
)

var controllableTargets = targetFilter{
	eligible: func(t model.TaskResponse) bool { return t.ManuallyControllable() },
	noun:     "controllable task or service",
}

// allTargets is for logs: reading a log isn't control, so a glob matches locked
// entries too.
var allTargets = targetFilter{
	eligible: func(model.TaskResponse) bool { return true },
	noun:     "task or service",
}

// resolveTargets expands args into tasks, services and run IDs. Task names can't
// contain glob characters, so a literal name is a pattern matching only itself.
// A glob skips entries the filter rejects; naming one literally still gets the
// server's refusal. An arg that matches nothing is an error.
func resolveTargets(args []string, tasks []model.TaskResponse, allowRunIDs bool, filter targetFilter) ([]model.TaskResponse, []string, error) {
	var targets []model.TaskResponse
	var runIDs []string
	seen := map[string]bool{}
	for _, arg := range args {
		matches, err := matchTasks(arg, tasks, filter)
		if err != nil {
			return nil, nil, err
		}
		for _, t := range matches {
			if !seen[t.Name] {
				seen[t.Name] = true
				targets = append(targets, t)
			}
		}
		if len(matches) > 0 {
			continue
		}
		if _, err := ulid.ParseStrict(arg); !allowRunIDs || err != nil {
			return nil, nil, unknownTaskError(arg, responseNames(tasks))
		}
		if !seen[arg] {
			seen[arg] = true
			runIDs = append(runIDs, arg)
		}
	}
	return targets, runIDs, nil
}

// matchTasks errors on a glob that matches nothing; a literal that matches
// nothing returns none, for the caller to judge.
func matchTasks(arg string, tasks []model.TaskResponse, filter targetFilter) ([]model.TaskResponse, error) {
	glob := strings.ContainsAny(arg, "*?[")
	var out []model.TaskResponse
	for _, t := range tasks {
		ok, err := path.Match(arg, t.Name)
		if err != nil {
			return nil, fmt.Errorf("invalid pattern %q: %w", arg, err)
		}
		if ok && (!glob || filter.eligible(t)) {
			out = append(out, t)
		}
	}
	if glob && len(out) == 0 {
		return nil, fmt.Errorf("pattern %q matched no %s", arg, filter.noun)
	}
	return out, nil
}

// controlTargets applies v to every target. Name errors fail before anything is
// dispatched; after that every target is attempted and failures are joined. With
// attach, the event stream opens before dispatch, so every run the action starts
// is followed from its first line.
func controlTargets(cmd *cobra.Command, f Flags, rf remoteFlags, args []string, v controlVerb, attach bool) error {
	ctx := cmd.Context()
	if token := rf.hookToken(); token != "" && v.hook != "" {
		return controlWithToken(ctx, cmd.OutOrStdout(), rf, token, args, v, attach)
	}
	if attach {
		var stop context.CancelFunc
		ctx, stop = signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stop()
	}
	client, baseURL, tasks, err := connectAndListTasks(ctx, f, rf)
	if err != nil {
		return err
	}
	targets, runIDs, err := resolveTargets(args, tasks, v.stopRun != nil, v.filter)
	if err != nil {
		return err
	}

	var att *logAttach
	if attach {
		if att, err = openLogAttach(ctx, client, baseURL, tasks, targets, runIDs); err != nil {
			return err
		}
	}
	targets, runIDs, err = v.dispatch(ctx, cmd.OutOrStdout(), client, baseURL, targets, runIDs)
	if att == nil || len(targets)+len(runIDs) == 0 {
		return err
	}
	if err != nil {
		slog.Warn("Following only the targets that succeeded", "error", err)
	}
	return errors.Join(err, att.follow(ctx, cmd.OutOrStdout(), cmd.ErrOrStderr(), targets, runIDs, v.replaces))
}

// noEffect says why the verb changes nothing for t, or "". busy lists the tasks
// with a queued or running run, nil when unknown.
func (v controlVerb) noEffect(t model.TaskResponse, busy []string) string {
	switch v.verb {
	case "stop":
		if t.Kind.IsService() {
			if t.Service != nil && t.Service.State == "stopped" {
				return "was already stopped"
			}
			return ""
		}
		if busy != nil && !slices.Contains(busy, t.Name) {
			return "was not running"
		}
	case "pause":
		if t.PausedAt != nil {
			return "was already paused"
		}
	case "resume":
		if t.PausedAt == nil {
			return "was not paused"
		}
	}
	return ""
}

// dispatch returns the targets that succeeded and the joined failures. A verb
// with no effect is still sent: a stop also cancels a retry waiting out its
// delay, which the daemon doesn't list.
func (v controlVerb) dispatch(ctx context.Context, out io.Writer, client *apiclient.Client, baseURL string, targets []model.TaskResponse, runIDs []string) ([]model.TaskResponse, []string, error) {
	var errs []error
	var okTargets []model.TaskResponse
	var okRuns []string
	var busy []string
	if v.verb == "stop" && len(targets) > 0 {
		if names, err := client.BusyTasks(ctx); err == nil {
			busy = append([]string{}, names...)
		}
	}
	for _, t := range targets {
		if err := v.act(client, ctx, t.Name); err != nil {
			errs = append(errs, controlError(err, baseURL, v.verb, t.Name, false))
			continue
		}
		label := "Task"
		if t.Kind.IsService() {
			label = "Service"
		}
		fmt.Fprintf(out, "%s %q %s.\n", label, t.Name, cmp.Or(v.noEffect(t, busy), v.done))
		okTargets = append(okTargets, t)
	}
	for _, id := range runIDs {
		if err := v.stopRun(client, ctx, id); err != nil {
			errs = append(errs, controlError(err, baseURL, v.verb, id, true))
			continue
		}
		fmt.Fprintf(out, "Run %s %s.\n", id, v.done)
		okRuns = append(okRuns, id)
	}
	return okTargets, okRuns, errors.Join(errs...)
}

// connectAndListTasks logs in again if a cached remote session has expired.
// baseURL is empty for the local socket.
func connectAndListTasks(ctx context.Context, f Flags, rf remoteFlags) (*apiclient.Client, string, []model.TaskResponse, error) {
	baseURL, password := rf.resolve()
	client, err := controlClient(ctx, f, baseURL, password)
	if err != nil {
		return nil, "", nil, err
	}
	var tasks []model.TaskResponse
	if err := withSessionRetry(ctx, client, baseURL, password, func() (err error) {
		tasks, err = client.ListTasks(ctx)
		return err
	}); err != nil {
		return nil, "", nil, fmt.Errorf("list tasks: %w", err)
	}
	return client, baseURL, tasks, nil
}

func controlClient(ctx context.Context, f Flags, baseURL, password string) (*apiclient.Client, error) {
	if baseURL != "" {
		return connectRemote(ctx, baseURL, password)
	}
	if !isDaemonRunning(f) {
		return nil, noDaemonError(f)
	}
	return connectLocal(ctx, f)
}

// controlNotRunningHint is daemonNotRunningHint, except inside a RunWisp run: a
// task running as another user can't open the socket, and needs a hook token, not
// sudo.
func controlNotRunningHint(f Flags) string {
	if !insideRun() {
		return daemonNotRunningHint(f)
	}
	return "this runs inside a RunWisp task, which can't reach the daemon's socket when it runs as another user. " +
		hookTokenHint
}

const hookTokenHint = "Give the unit hook_tokens in runwisp.toml and pass one with --url <daemon URL> --token <token> (or RUNWISP_URL and RUNWISP_HOOK_TOKEN)"

// controlWithToken applies v through the hook routes. A hook token can't list
// tasks or read logs, so globs, run IDs and --attach are refused up front.
func controlWithToken(ctx context.Context, out io.Writer, rf remoteFlags, token string, args []string, v controlVerb, attach bool) error {
	baseURL, _ := rf.resolve()
	switch {
	case baseURL == "":
		return errors.New("--token needs --url (or RUNWISP_URL): hook tokens work over the daemon's HTTP address, not its local socket")
	case attach:
		return errors.New("--attach can't be used with --token: a hook token can't read logs")
	}
	for _, arg := range args {
		if strings.ContainsAny(arg, "*?[") {
			return fmt.Errorf("--token takes literal task or service names, not the pattern %q: a hook token can't list tasks", arg)
		}
		if _, err := ulid.ParseStrict(arg); err == nil {
			return fmt.Errorf("--token takes task or service names, not the run ID %s", arg)
		}
	}
	client, err := dialRemote(ctx, baseURL, "")
	if err != nil {
		return err
	}
	client.SetToken(token)
	var errs []error
	for _, name := range args {
		if err := client.HookAction(ctx, v.hook, name); err != nil {
			errs = append(errs, hookControlError(err, baseURL, v.verb, name))
			continue
		}
		fmt.Fprintf(out, "%q %s.\n", name, v.done)
	}
	return errors.Join(errs...)
}

// hookControlError maps a hook route's rejections: a 401 is a token the unit
// doesn't have, a 403 one whose allow list leaves the verb out.
func hookControlError(err error, baseURL, verb, name string) error {
	switch {
	case errors.Is(err, apiclient.ErrUnauthorized):
		return fmt.Errorf("%s rejected the hook token for %q: it must be one of that unit's hook_tokens in runwisp.toml", baseURL, name)
	case errors.Is(err, apiclient.ErrRateLimited):
		return fmt.Errorf("%s is refusing hook tokens from this IP after too many wrong ones: wait a minute and try again", baseURL)
	case apiclient.IsHTTPStatus(err, http.StatusForbidden):
		return fmt.Errorf("cannot %s %q: the hook token's allow list in runwisp.toml does not include %q", verb, name, verb)
	}
	return controlError(err, "", verb, name, false)
}

// connectDaemon skips controlClient's PID-lock check: a read-only probe asks the
// socket itself whether anything answers.
func connectDaemon(ctx context.Context, f Flags, baseURL, password string) (*apiclient.Client, error) {
	if baseURL != "" {
		return connectRemote(ctx, baseURL, password)
	}
	return connectLocal(ctx, f)
}

func connectLocal(ctx context.Context, f Flags) (*apiclient.Client, error) {
	client := apiclient.NewUnix(localAPISocketPath(f))
	if err := client.HealthCheck(ctx); err != nil {
		return nil, localUnreachableError(f, err)
	}
	return client, nil
}

func controlError(err error, baseURL, verb, target string, isRun bool) error {
	if authErr := remoteAuthError(err, baseURL); authErr != nil {
		return authErr
	}
	var statusErr *apiclient.HTTPStatusError
	switch {
	case isRun && apiclient.IsHTTPStatus(err, http.StatusNotFound):
		return fmt.Errorf("no run with ID %s", target)
	case isRun && apiclient.IsHTTPStatus(err, http.StatusBadRequest):
		return fmt.Errorf("run %s is not running", target)
	case isRun:
		return fmt.Errorf("%s run %s: %w", verb, target, err)
	case apiclient.IsHTTPStatus(err, http.StatusForbidden):
		return fmt.Errorf("cannot %s %q: manual_trigger = false in runwisp.toml", verb, target)
	case errors.As(err, &statusErr) && statusErr.StatusCode == http.StatusConflict:
		return fmt.Errorf("cannot %s %q: %s", verb, target, statusErr.Detail())
	}
	return fmt.Errorf("%s %q: %w", verb, target, err)
}

// shouldDelegateStop is true only for a managed unit that is running. A raw
// SIGTERM would leave the service manager's view out of sync.
func shouldDelegateStop(st autostart.Status) bool {
	return st.UnitExists && st.UnitManaged && st.Running
}

// shouldDelegateRestart also delegates for a stopped but enabled unit, as the
// manager's restart starts it.
func shouldDelegateRestart(st autostart.Status) bool {
	return st.UnitExists && st.UnitManaged && (st.Running || st.Autostart)
}

func serviceManagerName(st autostart.Status) string {
	switch st.OS {
	case "linux":
		return "systemd"
	case "darwin":
		return "launchd"
	default:
		return "the service manager"
	}
}

// serviceState probes the installed unit. Any failure returns ok=false and the
// caller falls back to signalling the PID: this layer must never block a plain
// stop. local mirrors --local; without it the scope is detected.
func serviceState(cmd *cobra.Command, f Flags, local bool) (autostart.Installer, autostart.InstallOptions, autostart.Status, bool) {
	// A non-root command against its own data dir means its own daemon, so it looks
	// only at the user unit.
	installer, opts, err := managedInstaller(cmd, f, local || !ownsSystemDaemon(f, os.Geteuid()))
	if err != nil {
		return nil, autostart.InstallOptions{}, autostart.Status{}, false
	}
	// The user unit runs another daemon than the one f names.
	if unit, found := installedUserUnit(); !local && !opts.System && found && !sameFile(unit.DataDir, clientDataDir(f)) {
		return nil, autostart.InstallOptions{}, autostart.Status{}, false
	}
	st, err := installer.Status(context.Background(), opts)
	if err != nil {
		return nil, autostart.InstallOptions{}, autostart.Status{}, false
	}
	return installer, opts, st, true
}

// ownsSystemDaemon reports whether a command could mean the system daemon. A
// non-root `runwisp restart` against its own ./.runwisp must not restart the
// system one through sudo.
func ownsSystemDaemon(f Flags, euid int) bool {
	return euid == 0 || f.DataDir == defaultDataDir(0, "")
}

// stopWaitTimeout is the daemon's shutdownBudget plus headroom for teardown, at
// least 15s. `service install` bakes the same value into the unit as its stop
// timeout.
func stopWaitTimeout(cfgPath string) time.Duration {
	const teardownMargin = 2 * time.Second
	timeout := config.DefaultDaemonShutdown
	if cfg, err := config.Load(cfgPath); err == nil {
		timeout = cfg.Daemon.ShutdownTimeout
	}
	return max(shutdownBudget(timeout)+teardownMargin, 15*time.Second)
}
