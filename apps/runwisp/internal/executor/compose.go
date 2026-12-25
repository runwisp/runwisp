// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"log/slog"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/shellargs"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
)

// composeAvailableTimeout caps the `docker compose version` probe, which only
// bites on a slow CLI: a missing one fails fast. The two large binaries can
// take seconds to load on a cold Raspberry Pi, hence the headroom.
const composeAvailableTimeout = 10 * time.Second

// composeHousekeepingTimeout bounds the `docker ps` and `docker rm -f` calls. A
// hung engine would otherwise stall a run's start, or shutdown, which waits for
// Cleanup. A var so tests can shrink it.
var composeHousekeepingTimeout = 10 * time.Second

// composeExecShell runs an exec unit's script inside the target container. It
// is not the daemon's `shell` setting, which describes the host; /bin/sh is the
// one path a POSIX image must provide.
const composeExecShell = "/bin/sh"

// Ownership labels on every run-mode container, so the daemon can reclaim what
// an earlier life of it left behind. The fingerprint label keeps two daemons
// that share a project name from deleting each other's containers.
const (
	labelManaged    = "com.runwisp.managed"
	labelTask       = "com.runwisp.task"
	labelInstance   = "com.runwisp.instance"
	labelInstanceFP = "com.runwisp.instance-fp"
	labelRun        = "com.runwisp.run"
)

// composeCLIs are the CLIs to probe, in order. `podman compose` hands the call
// to docker-compose or podman-compose.
var composeCLIs = []string{"docker", "podman"}

// podmanComposeQuiet hides the banner `podman compose` prints on every call,
// which would open every run log. Docker ignores it.
const podmanComposeQuiet = "PODMAN_COMPOSE_WARNING_LOGS=false"

// ComposeBackend runs compose services through the `docker compose` (or `podman
// compose`) CLI: `run --rm`, `up` in stack mode, `exec` in exec mode.
type ComposeBackend struct {
	// dockerCmd is "docker" or "podman"; empty until the probe finds one that runs
	// compose. Tests set it to pin the CLI.
	dockerCmd string
	// podmanCompose means compose is the podman-compose provider, whose flags
	// differ (see appendPodmanComposeRunArgs).
	podmanCompose bool
	// fingerprint identifies this daemon on the containers it owns.
	fingerprint string

	// probeMu guards avail, dockerCmd and podmanCompose. It is held during the
	// probe, so concurrent first starts share one.
	probeMu sync.Mutex
	avail   bool

	// selfMu guards selfProject (see ownProject). selfRefs lists what names
	// RunWisp's own container; nil means the real /proc lookup.
	selfMu      sync.Mutex
	selfProject string
	selfRefs    func() []string

	// mu guards the maps below, which are created lazily.
	mu sync.Mutex
	// namesInUse holds the container names of runs not yet cleaned up, so an
	// overlapping run of the same slot picks another.
	namesInUse map[string]bool
	// slots is keyed by task and instance.
	slots map[string]*composeSlot
}

// composeSlot counts a slot's live runs. orphans are the runs whose container
// could not be removed, by run ID, with the name it may still hold.
type composeSlot struct {
	mu      sync.Mutex
	live    int
	orphans map[string]string
}

// NewComposeBackend doesn't probe for the CLI; the first Start does, so the
// daemon boots even when Docker is missing or slow.
func NewComposeBackend(fingerprint string) *ComposeBackend {
	return &ComposeBackend{fingerprint: fingerprint}
}

// available finds the first CLI that runs compose. Only success is cached: a
// transient failure (Docker still coming up) must not disable compose for the
// daemon's lifetime.
func (b *ComposeBackend) available(ctx context.Context) bool {
	b.probeMu.Lock()
	defer b.probeMu.Unlock()
	if !b.avail {
		probeCtx, cancel := context.WithTimeout(ctx, composeAvailableTimeout)
		defer cancel()
		clis := composeCLIs
		if b.dockerCmd != "" {
			clis = []string{b.dockerCmd}
		}
		for _, cli := range clis {
			out, err := exec.CommandContext(probeCtx, cli, "compose", "version").Output()
			if err == nil {
				b.dockerCmd, b.avail = cli, true
				b.podmanCompose = strings.Contains(string(out), "podman-compose")
				break
			}
		}
	}
	return b.avail
}

var errComposeCLIMissing = errors.New("docker compose unavailable: install Docker with the compose plugin, or Podman with docker-compose or podman-compose, " +
	"and check that `docker compose version` or `podman compose version` succeeds")

// Probe checks what a compose run needs: the CLI and a reachable engine.
// `docker compose version` succeeds without one; `docker version` doesn't.
func (b *ComposeBackend) Probe(ctx context.Context) error {
	if !b.available(ctx) {
		return errComposeCLIMissing
	}
	if exec.CommandContext(ctx, b.dockerCmd, "version").Run() != nil {
		return errors.New("docker compose unavailable: no Docker or Podman engine reachable (mount /var/run/docker.sock or set DOCKER_HOST)")
	}
	return nil
}

// withOwnProject fills in RunWisp's own compose project for a unit with no
// compose file.
func (b *ComposeBackend) withOwnProject(ctx context.Context, ce *model.ComposeExecution) (*model.ComposeExecution, error) {
	if ce.File != "" {
		return ce, nil
	}
	project, err := b.ownProject(ctx)
	if err != nil {
		return nil, err
	}
	own := *ce
	own.ProjectName = project
	return &own, nil
}

// claimRunSlot reclaims the slot's leftover containers and picks the name for
// the new one (run mode only).
func (b *ComposeBackend) claimRunSlot(ctx context.Context, ce *model.ComposeExecution, task *model.Task, instanceIndex int, runID string) (*composeSlot, string) {
	reclaimCtx, cancel := context.WithTimeout(ctx, composeHousekeepingTimeout)
	slot := b.reclaim(reclaimCtx, task.Name, instanceIndex)
	cancel()
	// A unit with no project of its own (compose_file on a task or service)
	// still needs a container name no other unit uses.
	prefix := cmp.Or(ce.ProjectName, model.SanitizeTaskName(task.Name))
	return slot, b.claimName(composeContainerName(prefix, ce.Service, instanceIndex), runID)
}

func (b *ComposeBackend) resolve(ctx context.Context, def model.ExecutionDef) (*model.ComposeExecution, error) {
	ce, ok := def.(*model.ComposeExecution)
	if !ok {
		return nil, fmt.Errorf("ComposeBackend received non-compose execution: %s", def.ExecType())
	}
	// An exec unit with no file targets the project RunWisp itself runs in.
	if ce.File == "" && ce.Mode != model.ComposeModeExec {
		return nil, fmt.Errorf("compose execution missing file path")
	}
	if !b.available(ctx) {
		return nil, errComposeCLIMissing
	}
	return b.withOwnProject(ctx, ce)
}

func (b *ComposeBackend) Start(ctx context.Context, task *model.Task, run *model.Run, def model.ExecutionDef) (*Process, error) {
	ce, err := b.resolve(ctx, def)
	if err != nil {
		return nil, err
	}
	if ce.Mode == model.ComposeModeExec {
		return b.startExec(ctx, task, run, ce)
	}

	instanceIndex, runID := runSlot(run)

	if c, ok := b.composeUpContainer(ctx, ce, task, instanceIndex); ok {
		return b.attach(ctx, task, c)
	}

	// Remove what a previous daemon life left in this slot first, so a restart
	// after kill -9 can't collide with our own orphan. In stack mode compose owns
	// the containers.
	containerName := ""
	var slot *composeSlot
	if ce.Mode == model.ComposeModeRun {
		slot, containerName = b.claimRunSlot(ctx, ce, task, instanceIndex, runID)
	}

	args, err := buildComposeArgs(ce, task, run, b.fingerprint, containerName, b.podmanCompose)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, b.dockerCmd, args...)
	if ce.WorkingDir != "" {
		cmd.Dir = ce.WorkingDir
	}
	if limits := composeLimitsFile(ce.Service, task, b.podmanCompose); limits != nil && ce.Mode == model.ComposeModeRun {
		cmd.Stdin = bytes.NewReader(limits)
	}

	// The CLI inherits the daemon's env (DOCKER_HOST etc.) minus its RUNWISP_*
	// secrets, which must not reach containers. The task's values are added for the
	// value-less `-e KEY` flags to read, which keeps secrets off argv and out of
	// `ps`. Stack mode doesn't use `-e`.
	cmd.Env = append(buildProcessEnv(os.Environ()), podmanComposeQuiet)
	if ce.Mode != model.ComposeModeStack {
		cmd.Env = append(cmd.Env, composeEnv(task, run)...)
	}

	proc, err := startCmd(cmd, task.GracefulStopValue(), signalFromName(task.StopSignal), hostProcess{}, "start docker compose")
	if err != nil {
		if slot != nil {
			b.finishRun(slot, runID, containerName, nil)
		}
		return nil, err
	}
	// This is only the compose CLI; the workload runs in the container.
	proc.Pid, proc.Rusage = 0, nil

	if ce.Mode == model.ComposeModeRun {
		b.cleanUpAfter(proc, task, slot, instanceIndex, runID, containerName)
	}

	return proc, nil
}

// cleanUpAfter has proc remove its run-mode container. `--rm` covers a clean exit.
// This covers a killed `docker compose run`, where it never fires, and a run with a
// memory limit, which goes without it.
func (b *ComposeBackend) cleanUpAfter(proc *Process, task *model.Task, slot *composeSlot, instanceIndex int, runID, containerName string) {
	outOfMemory := false
	proc.Cleanup = func() {
		// Without a run ID the filter would match overlapping runs of the slot too.
		if runID == "" {
			b.finishRun(slot, runID, containerName, nil)
			return
		}
		// Not the run's ctx, which is already cancelled by now.
		ctx, cancel := context.WithTimeout(context.Background(), composeHousekeepingTimeout)
		defer cancel()
		ids, err := b.listManagedContainers(ctx, task.Name, instanceIndex, runID)
		if len(ids) > 0 {
			outOfMemory = keepsContainer(task, runID) && b.ranOutOfMemory(ctx, ids)
			err = b.removeContainers(ctx, ids)
		}
		b.finishRun(slot, runID, containerName, err)
	}
	proc.EndReason = func() model.EndReason {
		if outOfMemory {
			return model.ReasonOutOfMemory
		}
		return ""
	}
}

// claimName returns the --name for a run: base, plus the run ID when an earlier
// run of the slot still holds base, so the two never share or remove one
// container.
func (b *ComposeBackend) claimName(base, runID string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.namesInUse == nil {
		b.namesInUse = make(map[string]bool)
	}
	name := base
	if b.namesInUse[base] && runID != "" {
		name = base + "_" + runID
	}
	b.namesInUse[name] = true
	return name
}

func (b *ComposeBackend) releaseName(name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.namesInUse, name)
}

func (b *ComposeBackend) slot(taskName string, instanceIndex int) *composeSlot {
	key := taskName + "\x00" + strconv.Itoa(instanceIndex)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.slots == nil {
		b.slots = make(map[string]*composeSlot)
	}
	slot := b.slots[key]
	if slot == nil {
		slot = &composeSlot{}
		b.slots[key] = slot
	}
	return slot
}

// reclaim removes the slot's stale containers and counts the coming start as
// live. With no run live in the slot, every container with its labels is stale.
// Otherwise they may be live overlapping runs, so only failed cleanups are
// retried. A Docker failure leaves the work for the next start.
func (b *ComposeBackend) reclaim(ctx context.Context, taskName string, instanceIndex int) *composeSlot {
	slot := b.slot(taskName, instanceIndex)
	// Held throughout, so a concurrent start of this slot cannot launch its
	// container while this one is still listing.
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.live == 0 && b.removeManagedRun(ctx, taskName, instanceIndex, "") == nil {
		for runID, name := range slot.orphans {
			delete(slot.orphans, runID)
			b.releaseName(name)
		}
	}
	for runID, name := range slot.orphans {
		if b.removeManagedRun(ctx, taskName, instanceIndex, runID) == nil {
			delete(slot.orphans, runID)
			b.releaseName(name)
		}
	}
	slot.live++
	return slot
}

// finishRun ends a run's hold on its slot. If its container could not be
// removed it may still hold the name, so the name stays claimed until a later
// reclaim.
func (b *ComposeBackend) finishRun(slot *composeSlot, runID, containerName string, removeErr error) {
	slot.mu.Lock()
	defer slot.mu.Unlock()
	slot.live--
	if removeErr == nil {
		b.releaseName(containerName)
		return
	}
	if slot.orphans == nil {
		slot.orphans = make(map[string]string)
	}
	slot.orphans[runID] = containerName
}

// removeManagedRun force-removes this daemon's containers of a slot, or with a
// runID only that run's. The label filter, including the fingerprint,
// guarantees it never removes anyone else's: a name clash with those fails at
// create.
func (b *ComposeBackend) removeManagedRun(ctx context.Context, taskName string, instanceIndex int, runID string) error {
	ids, err := b.listManagedContainers(ctx, taskName, instanceIndex, runID)
	if err != nil || len(ids) == 0 {
		return err
	}
	return b.removeContainers(ctx, ids)
}

func (b *ComposeBackend) listManagedContainers(ctx context.Context, taskName string, instanceIndex int, runID string) ([]string, error) {
	args := []string{"ps", "-aq",
		"--filter", "label=" + labelTask + "=" + taskName,
		"--filter", "label=" + labelInstance + "=" + strconv.Itoa(instanceIndex),
		"--filter", "label=" + labelInstanceFP + "=" + b.fingerprint,
	}
	if runID != "" {
		args = append(args, "--filter", "label="+labelRun+"="+runID)
	}
	out, err := exec.CommandContext(ctx, b.dockerCmd, args...).Output()
	if err != nil {
		slog.Warn("compose: could not list managed containers for reclaim",
			"task", taskName, "instance", instanceIndex, "err", err)
		return nil, err
	}
	return strings.Fields(string(out)), nil
}

func (b *ComposeBackend) removeContainers(ctx context.Context, ids []string) error {
	args := append([]string{"rm", "-f", "-v"}, ids...) // -v: anonymous volumes, as with --rm
	err := exec.CommandContext(ctx, b.dockerCmd, args...).Run()
	if err != nil {
		slog.Warn("compose: could not remove managed container(s)",
			"ids", strings.Join(ids, ","), "err", err)
	}
	return err
}

// buildComposeArgs assembles the argv after the docker binary. Variables go in
// as value-less `-e KEY` flags, so no value ever appears on argv.
func buildComposeArgs(ce *model.ComposeExecution, task *model.Task, run *model.Run, fingerprint, containerName string, podmanCompose bool) ([]string, error) {
	args := composeProjectArgs(ce)
	if ce.Mode == model.ComposeModeRun && composeLimitsFile(ce.Service, task, podmanCompose) != nil {
		args = append(args, "-f", "-")
	}
	switch {
	case ce.Mode == model.ComposeModeStack && podmanCompose:
		// podman-compose has no --no-log-prefix: lines keep their `[service] |`.
		args = append(args, "up", "--abort-on-container-exit")
	case ce.Mode == model.ComposeModeStack:
		args = append(args, "up", "--abort-on-container-exit", "--no-log-prefix")
	case ce.Mode == model.ComposeModeExec:
		return appendComposeExecArgs(args, ce, task, run)
	case podmanCompose:
		args = appendPodmanComposeRunArgs(args, ce, task, run, fingerprint, containerName)
	default:
		args = appendComposeRunArgs(args, ce, task, run, fingerprint, containerName)
	}
	return args, nil
}

func composeProjectArgs(ce *model.ComposeExecution) []string {
	args := []string{"compose"}
	if ce.File != "" {
		args = append(args, "-f", ce.File)
	}
	if ce.ProjectName != "" {
		args = append(args, "-p", ce.ProjectName)
	}
	for _, p := range ce.Profiles {
		args = append(args, "--profile", p)
	}
	for _, ef := range ce.EnvFile {
		args = append(args, "--env-file", ef)
	}
	return args
}

// appendComposeExecArgs appends the `compose exec` flags. -T is explicit
// because with a TTY stderr folds into stdout and every line gains a trailing
// \r. `sh -e` makes a script fail at its first failing line, as in the shell
// backend.
func appendComposeExecArgs(args []string, ce *model.ComposeExecution, task *model.Task, run *model.Run) ([]string, error) {
	args = append(args, "exec", "-T")

	for _, kv := range composeEnvFlags(task, run) {
		args = append(args, "-e", kv)
	}

	script, err := shellargs.Append(composeExecShell, ce.Command, model.ParamArgTokens(task.Parameters, runParams(run)))
	if err != nil {
		return nil, err
	}

	if _, runID := runSlot(run); runID != "" {
		args = append(args, "-e", runIDEnvKey+"="+runID)
	}
	return append(args, ce.Service, composeExecShell, "-e", "-c", script), nil
}

func appendComposeRunArgs(args []string, ce *model.ComposeExecution, task *model.Task, run *model.Run, fingerprint, containerName string) []string {
	instanceIndex, runID := runSlot(run)
	args = append(args, "run")
	if !keepsContainer(task, runID) {
		args = append(args, "--rm")
	}
	if ce.ServicePorts {
		args = append(args, "--service-ports", "--use-aliases")
	}
	if !ce.WithDeps {
		args = append(args, "--no-deps")
	}
	if ce.Pull != "" && ce.Pull != model.ComposePullMissing {
		args = append(args, "--pull", ce.Pull)
	}
	args = append(args, "--name", containerName)
	for _, l := range composeManagedLabels(task.Name, instanceIndex, fingerprint, runID) {
		args = append(args, "--label", l)
	}
	for _, k := range composeEnvFlags(task, run) {
		args = append(args, "-e", k)
	}
	args = append(args, ce.Service)
	// Unlike in the shell and exec backends, these tokens replace the service's
	// declared command: `compose run` takes the first word after the service as
	// COMMAND. This is documented on the tasks config page.
	return append(args, model.ParamArgTokens(task.Parameters, runParams(run))...)
}

// appendPodmanComposeRunArgs works around podman-compose, which ignores `run
// --label`, crashes on a value-less `-e KEY`, has no --pull or --use-aliases,
// and allocates a TTY without -T. --podman-run-args (a global option, so it
// precedes `run`) hands these to `podman run`, where `--env KEY` keeps values
// off argv.
func appendPodmanComposeRunArgs(args []string, ce *model.ComposeExecution, task *model.Task, run *model.Run, fingerprint, containerName string) []string {
	instanceIndex, runID := runSlot(run)
	// podman-compose splits this string with shlex, so each token is quoted.
	var podmanRun []string
	for _, l := range composeManagedLabels(task.Name, instanceIndex, fingerprint, runID) {
		podmanRun = append(podmanRun, "--label", textutil.ShellQuote(l))
	}
	for _, k := range composeEnvFlags(task, run) {
		podmanRun = append(podmanRun, "--env", textutil.ShellQuote(k))
	}
	if ce.Pull != "" && ce.Pull != model.ComposePullMissing {
		podmanRun = append(podmanRun, "--pull", textutil.ShellQuote(ce.Pull))
	}
	if memory := task.MaxMemoryValue(); memory > 0 {
		// podman-compose ignores memswap_limit.
		podmanRun = append(podmanRun, "--memory-swap", strconv.FormatInt(memory, 10))
	}
	args = append(args, "--podman-run-args", strings.Join(podmanRun, " "), "run", "-T")
	if !keepsContainer(task, runID) {
		args = append(args, "--rm")
	}
	if ce.ServicePorts {
		args = append(args, "--service-ports")
	}
	if !ce.WithDeps {
		args = append(args, "--no-deps")
	}
	args = append(args, "--name", containerName, ce.Service)
	return append(args, model.ParamArgTokens(task.Parameters, runParams(run))...)
}

func composeManagedLabels(taskName string, instanceIndex int, instanceFP, runID string) []string {
	labels := []string{
		labelManaged + "=true",
		labelTask + "=" + taskName,
		labelInstance + "=" + strconv.Itoa(instanceIndex),
		labelInstanceFP + "=" + instanceFP,
	}
	if runID != "" {
		labels = append(labels, labelRun+"="+runID)
	}
	return labels
}

// composeContainerName mirrors docker compose's own naming, so `docker compose
// ps` shows each instance as its own container.
func composeContainerName(project, service string, idx int) string {
	if service == "" {
		return fmt.Sprintf("%s_%d", project, idx)
	}
	return fmt.Sprintf("%s_%s_%d", project, service, idx)
}

// composeMergedEnv is what the target container gets: the instance index and
// the variables the user declared, never the daemon's environment.
func composeMergedEnv(task *model.Task, run *model.Run) map[string]string {
	merged := InstanceIndexEnv(run)
	maps.Copy(merged, task.EnvOverlay(runParams(run)))
	return merged
}

// composeEnvFlags returns the sorted variable names for `-e KEY` flags. Docker
// reads the values from the CLI's environment (see composeEnv).
func composeEnvFlags(task *model.Task, run *model.Run) []string {
	return slices.Sorted(maps.Keys(composeMergedEnv(task, run)))
}

// composeEnv returns the same variables as sorted KEY=VALUE pairs, for the
// CLI's environment.
func composeEnv(task *model.Task, run *model.Run) []string {
	merged := composeMergedEnv(task, run)
	keys := slices.Sorted(maps.Keys(merged))
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = k + "=" + merged[k]
	}
	return out
}
