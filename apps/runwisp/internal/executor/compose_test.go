// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package executor

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestComposeBackend_BuildArgs_ServicesMode(t *testing.T) {
	ce := &model.ComposeExecution{
		File:        "./docker-compose.yml",
		ProjectName: "myapp",
		Service:     "web",
		Mode:        model.ComposeModeRun,
		Profiles:    []string{"prod"},
		EnvFile:     []string{"./.env"},
		Pull:        model.ComposePullAlways,

		ServicePorts: true,
	}
	task := &model.Task{
		Name: "boxes.web",
		Env:  map[string]string{"LOG_LEVEL": "info"},
	}
	run := &model.Run{InstanceIndex: 2}

	args := buildComposeArgs(ce, task, run, "fp-123", "myapp_web_2", false)
	joined := strings.Join(args, " ")

	assert.Contains(t, joined, "compose -f ./docker-compose.yml")
	assert.Contains(t, joined, "-p myapp")
	assert.Contains(t, joined, "--profile prod")
	assert.Contains(t, joined, "--env-file ./.env")
	assert.Contains(t, joined, "run --rm --service-ports --use-aliases")
	assert.Contains(t, joined, "--no-deps")
	assert.Contains(t, joined, "--pull always")
	assert.Contains(t, joined, "--name myapp_web_2")
	assert.Contains(t, joined, "--label com.runwisp.managed=true")
	assert.Contains(t, joined, "--label com.runwisp.task=boxes.web")
	assert.Contains(t, joined, "--label com.runwisp.instance=2")
	assert.Contains(t, joined, "--label com.runwisp.instance-fp=fp-123")
	// Values are injected into the docker CLI's own environment, not argv, so
	// only the value-less `-e KEY` flags appear here.
	assert.Contains(t, joined, "-e RUNWISP_INSTANCE_INDEX")
	assert.Contains(t, joined, "-e LOG_LEVEL")
	assert.NotContains(t, joined, "LOG_LEVEL=info", "env values must never appear on argv")
	// service name is the final positional argument
	assert.Equal(t, "web", args[len(args)-1])
}

func TestComposeBackend_BuildArgs_ExecMode(t *testing.T) {
	ce := &model.ComposeExecution{
		File:        "./compose.yaml",
		ProjectName: "myapp",
		Service:     "app",
		Mode:        model.ComposeModeExec,
		Command:     "php artisan schedule:run",
		Profiles:    []string{"prod"},
		EnvFile:     []string{"./.env"},
		// Create-time settings are meaningless for exec and must not leak into
		// the argv even when a [compose.*] block set them.
		Pull:     model.ComposePullAlways,
		WithDeps: true,
	}
	task := &model.Task{Name: "myapp.schedule", Env: map[string]string{"LOG_LEVEL": "info"}}

	args := buildComposeArgs(ce, task, &model.Run{InstanceIndex: 0}, "fp-123", "", false)
	joined := strings.Join(args, " ")

	assert.Contains(t, joined, "compose -f ./compose.yaml")
	assert.Contains(t, joined, "-p myapp")
	assert.Contains(t, joined, "--profile prod")
	assert.Contains(t, joined, "--env-file ./.env")
	assert.Contains(t, joined, "exec -T")
	// Values are injected into the docker CLI's own environment, not argv, so
	// only the value-less `-e KEY` flag appears here.
	assert.Contains(t, joined, "-e LOG_LEVEL")
	assert.NotContains(t, joined, "LOG_LEVEL=info", "env values must never appear on argv")

	// The script reaches the container's shell with fail-fast armed, byte-identical.
	require.GreaterOrEqual(t, len(args), 5)
	tail := args[len(args)-5:]
	assert.Equal(t, []string{"app", "/bin/sh", "-e", "-c", "php artisan schedule:run"}, tail)

	// None of the create-a-container flags belong here: the container already
	// exists and is not ours.
	for _, forbidden := range []string{"--rm", "--name", "--label", "--pull", "--no-deps", "--service-ports", "--use-aliases", "run"} {
		assert.NotContains(t, args, forbidden, "exec mode must not pass %q", forbidden)
	}
}

// A scheduled job beside a running stack must not publish the service's ports
// or take its network aliases: it would clash on host ports and answer to the
// service's name. Only a [compose.*] import, which stands in for `up`, does.
func TestComposeBackend_BuildArgs_RunModeServicePortsOnlyWhenImported(t *testing.T) {
	ce := &model.ComposeExecution{File: "./compose.yaml", Service: "backup", Mode: model.ComposeModeRun}
	args := buildComposeArgs(ce, &model.Task{Name: "backup"}, &model.Run{}, "fp", "backup_0", false)
	assert.Contains(t, args, "run")
	assert.NotContains(t, args, "--service-ports")
	assert.NotContains(t, args, "--use-aliases")

	ce.ServicePorts = true
	args = buildComposeArgs(ce, &model.Task{Name: "backup"}, &model.Run{}, "fp", "backup_0", false)
	assert.Contains(t, args, "--service-ports")
	assert.Contains(t, args, "--use-aliases")
}

// -T is passed explicitly rather than relying on compose's TTY detection: an
// allocated TTY folds stderr into stdout and appends \r to every captured line.
func TestComposeBackend_BuildArgs_ExecModeAlwaysDisablesTTY(t *testing.T) {
	ce := &model.ComposeExecution{
		File:    "./compose.yaml",
		Service: "app",
		Mode:    model.ComposeModeExec,
		Command: "true",
	}
	args := buildComposeArgs(ce, &model.Task{}, nil, "", "", false)

	execIdx := -1
	for i, a := range args {
		if a == "exec" {
			execIdx = i
			break
		}
	}
	require.NotEqual(t, -1, execIdx, "expected an `exec` token in %v", args)
	assert.Equal(t, "-T", args[execIdx+1], "-T must immediately follow exec")
}

func TestComposeBackend_BuildArgs_ExecModeAppendsParamTokens(t *testing.T) {
	ce := &model.ComposeExecution{
		File:    "./compose.yaml",
		Service: "app",
		Mode:    model.ComposeModeExec,
		Command: "./backup.sh",
	}
	task := &model.Task{
		Name: "backup",
		Parameters: []model.TaskParam{
			{Kind: model.ParamArg, Key: "target"},
		},
	}
	run := &model.Run{Params: map[string]string{"target": "nightly; rm -rf /"}}

	args := buildComposeArgs(ce, task, run, "", "", false)
	// Shell-quoted into the script text, exactly as the host shell backend does,
	// so a hostile parameter value is an inert literal rather than a second
	// command running inside the user's container.
	assert.Equal(t, `./backup.sh 'nightly; rm -rf /'`, args[len(args)-1])
}

func TestComposeBackend_BuildArgs_StackMode(t *testing.T) {
	ce := &model.ComposeExecution{
		File:        "./docker-compose.yml",
		ProjectName: "myapp",
		Mode:        model.ComposeModeStack,
	}
	args := buildComposeArgs(ce, &model.Task{}, nil, "", "", false)
	joined := strings.Join(args, " ")

	assert.Contains(t, joined, "compose -f ./docker-compose.yml -p myapp up --abort-on-container-exit --no-log-prefix")
	assert.NotContains(t, joined, "--name", "stack mode lets compose name the containers")
	assert.NotContains(t, joined, "-e ", "stack mode forwards env via compose, not -e flags")
}

func TestComposeBackend_BuildArgs_OmitsNoDepsWhenWithDeps(t *testing.T) {
	ce := &model.ComposeExecution{
		File:     "./docker-compose.yml",
		Service:  "web",
		Mode:     model.ComposeModeRun,
		WithDeps: true,
	}
	args := buildComposeArgs(ce, &model.Task{}, nil, "", "", false)
	assert.NotContains(t, strings.Join(args, " "), "--no-deps")
}

func TestComposeBackend_BuildArgs_OmitsPullWhenMissing(t *testing.T) {
	ce := &model.ComposeExecution{
		File:    "./docker-compose.yml",
		Service: "web",
		Mode:    model.ComposeModeRun,
		Pull:    model.ComposePullMissing,
	}
	args := buildComposeArgs(ce, &model.Task{}, nil, "", "", false)
	assert.NotContains(t, strings.Join(args, " "), "--pull")
}

func TestComposeBackend_EnvFlags_DeterministicOrder(t *testing.T) {
	task := &model.Task{
		Env:     map[string]string{"FOO": "1", "BAR": "2"},
		Secrets: map[string]string{"ZED": "secret"},
	}
	flags := composeEnvFlags(task, nil, 0)
	// composeEnvFlags returns NAMES only (values go into the CLI env, not argv);
	// alphabetical ordering keeps test assertions stable.
	assert.Equal(t, []string{
		"BAR",
		"FOO",
		"RUNWISP_INSTANCE_INDEX",
		"ZED",
	}, flags)
}

func TestComposeBackend_EnvFlags_SecretOverridesEnv(t *testing.T) {
	task := &model.Task{
		Env:     map[string]string{"PASSWORD": "plain"},
		Secrets: map[string]string{"PASSWORD": "from-secret"},
	}
	// composeEnv carries the resolved KEY=VALUE pairs (injected into the CLI
	// env); it's where the secret-over-env precedence is observable.
	env := composeEnv(task, nil, 0)
	assert.Contains(t, env, "PASSWORD=from-secret")
	assert.NotContains(t, env, "PASSWORD=plain")
	// The value-less flags carry only the name.
	assert.Equal(t, []string{"PASSWORD", "RUNWISP_INSTANCE_INDEX"}, composeEnvFlags(task, nil, 0))
}

func TestComposeContainerName(t *testing.T) {
	tests := []struct {
		project, service string
		idx              int
		want             string
	}{
		{"myapp", "web", 0, "myapp_web_0"},
		{"myapp", "web", 3, "myapp_web_3"},
		{"", "web", 1, "web_1"},
		{"myapp", "", 1, "myapp_1"},
		{"", "", 0, ""},
	}
	for _, tc := range tests {
		assert.Equal(t, tc.want, composeContainerName(tc.project, tc.service, tc.idx),
			"project=%q service=%q idx=%d", tc.project, tc.service, tc.idx)
	}
}

// TestComposeBackend_Start_RecordsArgs uses a PATH-shim fake `docker` to
// observe the args actually passed by Start() and verify the exit code
// surfaces. The shim writes its argv to a file the test then reads back.
func TestComposeBackend_Start_RecordsArgs(t *testing.T) {
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args.txt")
	installDockerShim(t, dir, argsFile, 0)

	b := &ComposeBackend{dockerCmd: "docker"}
	ce := &model.ComposeExecution{
		File:        "/tmp/dc.yml",
		ProjectName: "demo",
		Service:     "web",
		Mode:        model.ComposeModeRun,
	}
	task := &model.Task{Env: map[string]string{"FOO": "bar"}}
	run := &model.Run{InstanceIndex: 1}

	proc, err := b.Start(context.Background(), task, run, ce)
	require.NoError(t, err)
	go drain(proc.Stdout)
	go drain(proc.Stderr)
	exit, _ := proc.Wait()
	assert.Equal(t, 0, exit)

	recorded, err := os.ReadFile(argsFile)
	require.NoError(t, err)
	rec := string(recorded)
	assert.Contains(t, rec, "compose")
	assert.Contains(t, rec, "-f /tmp/dc.yml")
	assert.Contains(t, rec, "-p demo")
	assert.Contains(t, rec, "--name demo_web_1")
	// Only the value-less `-e KEY` flags reach argv; the values are injected
	// into the docker CLI's environment instead (see the env-injection test).
	assert.Contains(t, rec, "-e RUNWISP_INSTANCE_INDEX")
	assert.Contains(t, rec, "-e FOO")
	assert.NotContains(t, rec, "FOO=bar", "env values must never appear on argv")
	assert.NotContains(t, rec, "RUNWISP_INSTANCE_INDEX=1", "env values must never appear on argv")
}

// TestComposeBackend_Start_InjectsEnvIntoChildProcess pins the hardening: the
// actual env/secret values are delivered to docker through the CLI child's
// environment (so `-e KEY` can resolve them), never through argv. The shim
// dumps its own environment and the test asserts the secret value is present
// there.
func TestComposeBackend_Start_InjectsEnvIntoChildProcess(t *testing.T) {
	dir := t.TempDir()
	envFile := filepath.Join(dir, "env.txt")
	body := "#!/bin/sh\n" +
		"if [ \"$1\" = \"compose\" ] && [ \"$2\" = \"version\" ]; then\n" +
		"  echo 'Docker Compose v2.test'\n" +
		"  exit 0\n" +
		"fi\n" +
		"env > '" + envFile + "'\n" +
		"exit 0\n"
	installDockerShimScript(t, dir, body)

	b := &ComposeBackend{dockerCmd: "docker"}
	ce := &model.ComposeExecution{File: "/tmp/dc.yml", ProjectName: "demo", Service: "web", Mode: model.ComposeModeRun}
	task := &model.Task{Secrets: map[string]string{"API_TOKEN": "s3cr3t"}}

	proc, err := b.Start(context.Background(), task, &model.Run{InstanceIndex: 0}, ce)
	require.NoError(t, err)
	go drain(proc.Stdout)
	go drain(proc.Stderr)
	proc.Wait()

	recorded, err := os.ReadFile(envFile)
	require.NoError(t, err)
	env := string(recorded)
	assert.Contains(t, env, "API_TOKEN=s3cr3t",
		"secret value must reach the docker CLI via its environment, not argv")
	assert.Contains(t, env, "RUNWISP_INSTANCE_INDEX=0")
}

// TestComposeBackend_Start_ReclaimsStaleInstance verifies that, before
// launching, Start force-removes a container our prior daemon life left behind
// for this slot — the kill -9 / restart orphan that otherwise collides with
// the deterministic --name.
func TestComposeBackend_Start_ReclaimsStaleInstance(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "calls.log")
	installRecordingDockerShim(t, dir, logFile, "stale123\n")

	b := &ComposeBackend{dockerCmd: "docker", fingerprint: "fp-test"}
	ce := &model.ComposeExecution{File: "/tmp/dc.yml", ProjectName: "demo", Service: "web", Mode: model.ComposeModeRun}
	task := &model.Task{Name: "boxes.web"}

	proc, err := b.Start(context.Background(), task, &model.Run{InstanceIndex: 0}, ce)
	require.NoError(t, err)
	go drain(proc.Stdout)
	go drain(proc.Stderr)
	proc.Wait()

	calls := readDockerCalls(t, logFile)
	assert.Contains(t, calls, "ps -aq --filter label=com.runwisp.task=boxes.web --filter label=com.runwisp.instance=0 --filter label=com.runwisp.instance-fp=fp-test",
		"reclaim must query our own labelled containers for this slot")
	assert.Contains(t, calls, "rm -f stale123", "the discovered orphan must be force-removed before launch")
}

// TestComposeBackend_Start_CleanupRemovesInstance verifies Process.Cleanup
// force-removes the instance container, covering the SIGKILL / graceful-stop
// overrun where `--rm` never fires.
func TestComposeBackend_Start_CleanupRemovesInstance(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "calls.log")
	installRecordingDockerShim(t, dir, logFile, "live456\n")

	b := &ComposeBackend{dockerCmd: "docker", fingerprint: "fp-test"}
	ce := &model.ComposeExecution{File: "/tmp/dc.yml", ProjectName: "demo", Service: "web", Mode: model.ComposeModeRun}
	task := &model.Task{Name: "boxes.web"}

	proc, err := b.Start(context.Background(), task, &model.Run{ID: "RUN1", InstanceIndex: 2}, ce)
	require.NoError(t, err)
	go drain(proc.Stdout)
	go drain(proc.Stderr)
	proc.Wait()

	require.NotNil(t, proc.Cleanup, "services-mode Process must carry a Cleanup")
	require.NoError(t, os.WriteFile(logFile, nil, 0644)) // isolate cleanup's calls
	proc.Cleanup()

	calls := readDockerCalls(t, logFile)
	assert.Contains(t, calls, "ps -aq --filter label=com.runwisp.task=boxes.web --filter label=com.runwisp.instance=2 --filter label=com.runwisp.instance-fp=fp-test --filter label=com.runwisp.run=RUN1")
	assert.Contains(t, calls, "rm -f live456")
}

// TestComposeBackend_CleanupBoundedWhenDockerHangs pins the fix for the
// shutdown-hang bug: Process.Cleanup used to run `docker ps`/`docker rm -f` on
// context.Background(), so a hung (not merely unreachable — that fails fast)
// Docker/Podman engine could block the daemon shutdown coordinator's
// ForceKill goroutine forever. Cleanup must bound those calls with
// composeHousekeepingTimeout — shrunk here so the test doesn't wait out the real
// production duration — so a shim that never returns from `rm -f` still lets
// Cleanup return promptly instead of blocking for the full hang.
func TestComposeBackend_CleanupBoundedWhenDockerHangs(t *testing.T) {
	original := composeHousekeepingTimeout
	composeHousekeepingTimeout = 200 * time.Millisecond
	t.Cleanup(func() { composeHousekeepingTimeout = original })

	dir := t.TempDir()
	counter := filepath.Join(dir, "ps.count")
	body := "#!/bin/sh\n" +
		"if [ \"$1\" = \"ps\" ]; then\n" +
		"  n=$(cat '" + counter + "' 2>/dev/null || echo 0)\n" +
		"  n=$((n+1))\n" +
		"  echo $n > '" + counter + "'\n" +
		"  if [ \"$n\" = \"1\" ]; then\n" +
		"    exit 0\n" + // reclaim-on-start: nothing to reclaim yet
		"  fi\n" +
		"  printf '%s' 'abc123'\n" + // cleanup's ps discovers the leftover container
		"  exit 0\n" +
		"fi\n" +
		"if [ \"$1\" = \"rm\" ]; then\n" +
		"  sleep 30\n" + // simulate a hung engine
		"  exit 0\n" +
		"fi\n" +
		"exit 0\n"
	installDockerShimScript(t, dir, body)

	b := &ComposeBackend{dockerCmd: "docker", fingerprint: "fp-test"}
	ce := &model.ComposeExecution{File: "/tmp/dc.yml", ProjectName: "demo", Service: "web", Mode: model.ComposeModeRun}
	task := &model.Task{Name: "boxes.web"}

	proc, err := b.Start(context.Background(), task, &model.Run{ID: "RUN1"}, ce)
	require.NoError(t, err)
	go drain(proc.Stdout)
	go drain(proc.Stderr)
	proc.Wait()

	require.NotNil(t, proc.Cleanup, "services-mode Process must carry a Cleanup")

	done := make(chan struct{})
	go func() {
		proc.Cleanup()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Cleanup blocked on a hung `docker rm -f` — the bounded context did not fire")
	}
}

// TestComposeBackend_StartReclaimBoundedWhenDockerHangs is the start-side twin
// of the cleanup test above: reclaim-on-start ran `docker ps` on the run's own
// context, so a hung engine stalled the run before it ever launched.
func TestComposeBackend_StartReclaimBoundedWhenDockerHangs(t *testing.T) {
	original := composeHousekeepingTimeout
	composeHousekeepingTimeout = 200 * time.Millisecond
	t.Cleanup(func() { composeHousekeepingTimeout = original })

	dir := t.TempDir()
	installDockerShimScript(t, dir, "#!/bin/sh\n[ \"$1\" = ps ] && exec sleep 30\nexit 0\n")

	b := &ComposeBackend{dockerCmd: "docker", fingerprint: "fp-test"}
	ce := &model.ComposeExecution{File: "/tmp/dc.yml", Service: "web", Mode: model.ComposeModeRun}

	done := make(chan struct{})
	go func() {
		defer close(done)
		proc, err := b.Start(context.Background(), &model.Task{Name: "boxes.web"}, &model.Run{}, ce)
		if assert.NoError(t, err) {
			go drain(proc.Stdout)
			go drain(proc.Stderr)
			proc.Wait()
		}
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Start blocked on a hung `docker ps` reclaim")
	}
}

// TestComposeBackend_OverlappingRunsKeepTheirOwnContainer: a second run of the
// same slot while the first is live must neither reuse its --name nor reclaim
// (force-remove) its container, and each run's cleanup removes only its own.
func TestComposeBackend_OverlappingRunsKeepTheirOwnContainer(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "calls.log")
	installRecordingDockerShim(t, dir, logFile, "")

	b := &ComposeBackend{dockerCmd: "docker", fingerprint: "fp-test"}
	ce := &model.ComposeExecution{File: "/tmp/dc.yml", ProjectName: "demo", Service: "web", Mode: model.ComposeModeRun}
	task := &model.Task{Name: "boxes.web"}

	start := func(runID string) *Process {
		proc, err := b.Start(context.Background(), task, &model.Run{ID: runID}, ce)
		require.NoError(t, err)
		go drain(proc.Stdout)
		go drain(proc.Stderr)
		proc.Wait()
		return proc
	}
	first := start("RUN1")
	require.NoError(t, os.WriteFile(logFile, nil, 0644)) // only the second start's calls from here
	second := start("RUN2")

	calls := readDockerCalls(t, logFile)
	assert.Contains(t, calls, "--name demo_web_0_RUN2", "an overlapping run needs its own container name")
	assert.Contains(t, calls, "--label com.runwisp.run=RUN2")
	assert.NotContains(t, calls, "ps -aq", "a live run in the slot means its containers are not stale")

	require.NoError(t, os.WriteFile(logFile, nil, 0644))
	first.Cleanup()
	assert.Contains(t, readDockerCalls(t, logFile), "--filter label=com.runwisp.run=RUN1", "cleanup must target only its own run")
	second.Cleanup()

	// With both released the plain name is free again.
	require.NoError(t, os.WriteFile(logFile, nil, 0644))
	start("RUN3").Cleanup()
	assert.Contains(t, readDockerCalls(t, logFile), "--name demo_web_0 ")
}

// TestComposeBackend_FailedRemovalIsRetried: when docker fails during a
// start's reclaim and the run's cleanup, later starts must not reuse the name
// the leftover container may hold, and must retry the removal without touching
// a live overlapping run.
func TestComposeBackend_FailedRemovalIsRetried(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "calls.log")
	failFlag := filepath.Join(dir, "fail")
	installDockerShimScript(t, dir, "#!/bin/sh\n"+
		"echo \"$@\" >> '"+logFile+"'\n"+
		"if [ \"$1\" = ps ] || [ \"$1\" = rm ]; then\n"+
		"  [ -e '"+failFlag+"' ] && exit 1\n"+
		"  [ \"$1\" = ps ] && printf 'abc123'\n"+
		"fi\n"+
		"exit 0\n")

	b := &ComposeBackend{dockerCmd: "docker", fingerprint: "fp-test"}
	ce := &model.ComposeExecution{File: "/tmp/dc.yml", ProjectName: "demo", Service: "web", Mode: model.ComposeModeRun}
	task := &model.Task{Name: "boxes.web"}
	start := func(runID string) *Process {
		proc, err := b.Start(context.Background(), task, &model.Run{ID: runID}, ce)
		require.NoError(t, err)
		go drain(proc.Stdout)
		go drain(proc.Stderr)
		proc.Wait()
		return proc
	}
	const slotWide = "label=com.runwisp.instance-fp=fp-test\n"

	require.NoError(t, os.WriteFile(failFlag, nil, 0644))
	start("RUN1").Cleanup()
	live := start("RUN2") // the docker hiccup is still on
	require.NoError(t, os.Remove(failFlag))
	assert.Contains(t, readDockerCalls(t, logFile), "--name demo_web_0_RUN2", "RUN1's leftover may still hold the plain name")

	require.NoError(t, os.WriteFile(logFile, nil, 0644))
	start("RUN3").Cleanup()
	calls := readDockerCalls(t, logFile)
	assert.NotContains(t, calls, slotWide, "RUN2 is live, so the slot must not be swept")
	assert.Contains(t, calls, "label=com.runwisp.run=RUN1", "the failed cleanup is retried")
	assert.Contains(t, calls, "--name demo_web_0 ", "RUN1's leftover is gone, so its name is free")

	live.Cleanup()
	require.NoError(t, os.WriteFile(logFile, nil, 0644))
	start("RUN4")
	assert.Contains(t, readDockerCalls(t, logFile), slotWide, "with nothing live the slot is swept again")
}

// TestComposeBackend_Start_StackModeNoReclaimOrCleanup confirms stack mode
// neither reclaims nor sets a Cleanup — compose owns those container lifecycles.
func TestComposeBackend_Start_StackModeNoReclaimOrCleanup(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "calls.log")
	installRecordingDockerShim(t, dir, logFile, "")

	b := &ComposeBackend{dockerCmd: "docker", fingerprint: "fp-test"}
	ce := &model.ComposeExecution{File: "/tmp/dc.yml", ProjectName: "demo", Mode: model.ComposeModeStack}

	proc, err := b.Start(context.Background(), &model.Task{Name: "boxes.stack"}, &model.Run{}, ce)
	require.NoError(t, err)
	go drain(proc.Stdout)
	go drain(proc.Stderr)
	proc.Wait()

	assert.Nil(t, proc.Cleanup, "stack mode lets compose own container cleanup")
	assert.NotContains(t, readDockerCalls(t, logFile), "ps -aq", "stack mode must not reclaim")
}

func TestComposeBackend_Start_RejectsWrongExecutionType(t *testing.T) {
	b := &ComposeBackend{dockerCmd: "docker"}
	_, err := b.Start(context.Background(), &model.Task{}, nil, &model.ShellExecution{Script: "noop"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "non-compose")
}

func TestComposeBackend_Start_RejectsEmptyFile(t *testing.T) {
	b := &ComposeBackend{dockerCmd: "docker"}
	_, err := b.Start(context.Background(), &model.Task{}, nil, &model.ComposeExecution{Service: "x"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "file")
}

func TestComposeBackend_Start_PropagatesExitCode(t *testing.T) {
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args.txt")
	installDockerShim(t, dir, argsFile, 7)

	b := &ComposeBackend{dockerCmd: "docker"}
	ce := &model.ComposeExecution{File: "/tmp/dc.yml", Service: "web", Mode: model.ComposeModeRun}
	proc, err := b.Start(context.Background(), &model.Task{}, &model.Run{}, ce)
	require.NoError(t, err)
	go drain(proc.Stdout)
	go drain(proc.Stderr)
	exit, _ := proc.Wait()
	assert.Equal(t, 7, exit)
}

func TestComposeBackend_Available_TrueWhenShimPresent(t *testing.T) {
	dir := t.TempDir()
	installDockerShim(t, dir, filepath.Join(dir, "args.txt"), 0)

	b := &ComposeBackend{dockerCmd: "docker"}
	assert.True(t, b.available(context.Background()))
}

func TestComposeBackend_Available_FalseWhenAbsent(t *testing.T) {
	// Empty PATH ensures `docker` is unfindable. Some shells still resolve
	// builtins, but `docker` isn't one, so the exec.LookPath inside
	// CommandContext will fail to start the process.
	t.Setenv("PATH", "")
	b := &ComposeBackend{dockerCmd: "docker-does-not-exist"}
	assert.False(t, b.available(context.Background()))
}

func TestComposeBackend_ProbeNeedsAnEngine(t *testing.T) {
	dir := t.TempDir()
	// The CLI answers `compose version`; `docker version` fails until the
	// engine file exists, like a CLI with no daemon behind it.
	installDockerShimScript(t, dir, "#!/bin/sh\n[ \"$1\" = compose ] && exit 0\n[ -e "+dir+"/engine ]\n")
	b := &ComposeBackend{dockerCmd: "docker"}

	err := b.Probe(t.Context())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no Docker or Podman engine reachable")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "engine"), nil, 0o600))
	assert.NoError(t, b.Probe(t.Context()))
}

// TestComposeBackend_ProcessGroupSIGTERMReapsChildren mirrors the ShellBackend
// process-group test: the shim spawns a long-lived child and waits on it.
// Cancelling the context must SIGTERM the whole group so both the docker shim
// and its child die within the graceful window — proving setpgid + the
// SIGTERM ladder in compose.go reach grandchildren the CLI may spawn.
func TestComposeBackend_ProcessGroupSIGTERMReapsChildren(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	body := "#!/bin/sh\n" +
		"[ \"$1\" = compose ] && [ \"$2\" = version ] && exit 0\n" + // availability probe
		"[ \"$1\" = ps ] && exit 0\n" + // reclaim probe in Start must not block
		"sleep 30 &\n" +
		"echo $! > '" + pidFile + "'\n" +
		"wait\n"
	installDockerShimScript(t, dir, body)

	task := &model.Task{GracefulStop: durPtr(200 * time.Millisecond)}
	ce := &model.ComposeExecution{File: "/tmp/dc.yml", Service: "web", Mode: model.ComposeModeRun}

	ctx, cancel := context.WithCancel(context.Background())
	b := &ComposeBackend{dockerCmd: "docker"}
	proc, err := b.Start(ctx, task, &model.Run{}, ce)
	require.NoError(t, err)
	go drain(proc.Stdout)
	go drain(proc.Stderr)

	var childPid int
	require.Eventually(t, func() bool {
		pid, ok := readPidFromFile(pidFile)
		if !ok {
			return false
		}
		childPid = pid
		return true
	}, time.Second, 20*time.Millisecond, "shim must record the child PID")

	cancel()
	proc.Wait()

	require.Eventually(t, func() bool {
		err := syscall.Kill(childPid, 0) // signal 0 = existence probe
		return errors.Is(err, syscall.ESRCH) || os.IsPermission(err)
	}, time.Second, 20*time.Millisecond, "child must be reaped after the group is signalled")
}

// TestComposeBackend_ImmediateKillWhenGracefulStopZero verifies graceful_stop=0
// sends SIGKILL to the group with no SIGTERM grace window (compose.go:85-87).
// The shim traps SIGTERM so only SIGKILL can end it.
func TestComposeBackend_ImmediateKillWhenGracefulStopZero(t *testing.T) {
	dir := t.TempDir()
	installDockerShimScript(t, dir, "#!/bin/sh\n[ \"$1\" = compose ] && [ \"$2\" = version ] && exit 0\n[ \"$1\" = ps ] && exit 0\ntrap '' TERM\nsleep 30\n")

	task := &model.Task{GracefulStop: durPtr(0)}
	ce := &model.ComposeExecution{File: "/tmp/dc.yml", Service: "web", Mode: model.ComposeModeRun}

	ctx, cancel := context.WithCancel(context.Background())
	b := &ComposeBackend{dockerCmd: "docker"}
	proc, err := b.Start(ctx, task, &model.Run{}, ce)
	require.NoError(t, err)
	go drain(proc.Stdout)
	go drain(proc.Stderr)

	time.Sleep(50 * time.Millisecond) // let the trap install
	cancel()

	done := make(chan struct{})
	go func() { proc.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("graceful_stop=0 must SIGKILL immediately, not wait out the sleep")
	}
}

// TestComposeBackend_WorkingDirPropagates confirms ce.WorkingDir becomes the
// child's cwd (compose.go:65-67) by having the shim record its own $PWD.
func TestComposeBackend_WorkingDirPropagates(t *testing.T) {
	shimDir := t.TempDir()
	workDir := t.TempDir()
	pwdFile := filepath.Join(shimDir, "pwd.txt")
	installDockerShimScript(t, shimDir, "#!/bin/sh\npwd > '"+pwdFile+"'\nexit 0\n")

	ce := &model.ComposeExecution{
		File:       "/tmp/dc.yml",
		Service:    "web",
		Mode:       model.ComposeModeRun,
		WorkingDir: workDir,
	}
	b := &ComposeBackend{dockerCmd: "docker"}
	proc, err := b.Start(context.Background(), &model.Task{}, &model.Run{}, ce)
	require.NoError(t, err)
	go drain(proc.Stdout)
	go drain(proc.Stderr)
	proc.Wait()

	recorded, err := os.ReadFile(pwdFile)
	require.NoError(t, err)
	// macOS resolves TempDir through /private symlinks; compare the resolved
	// paths so the assertion holds on both Linux and macOS.
	wantResolved, err := filepath.EvalSymlinks(workDir)
	require.NoError(t, err)
	gotResolved, err := filepath.EvalSymlinks(strings.TrimSpace(string(recorded)))
	require.NoError(t, err)
	assert.Equal(t, wantResolved, gotResolved)
}

// TestComposeBackend_Start_ContextCancelledBeforeStart confirms a context that
// is already cancelled prevents the spawn rather than leaking a process.
func TestComposeBackend_Start_ContextCancelledBeforeStart(t *testing.T) {
	dir := t.TempDir()
	installDockerShim(t, dir, filepath.Join(dir, "args.txt"), 0)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	b := &ComposeBackend{dockerCmd: "docker", avail: true} // the cancelled ctx would fail the probe first
	ce := &model.ComposeExecution{File: "/tmp/dc.yml", Service: "web", Mode: model.ComposeModeRun}
	_, err := b.Start(ctx, &model.Task{}, &model.Run{}, ce)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "start docker compose")
}

// TestComposeBackend_ReprobesAfterTransientFailure: a transient first-probe
// failure (docker still coming up) must not disable compose for the daemon's
// whole lifetime. The shim fails `compose version` once, then succeeds, so the
// second available() must report true.
func TestComposeBackend_ReprobesAfterTransientFailure(t *testing.T) {
	dir := t.TempDir()
	counter := filepath.Join(dir, "probe.count")
	body := "#!/bin/sh\n" +
		"if [ \"$1\" = \"compose\" ] && [ \"$2\" = \"version\" ]; then\n" +
		"  n=$(cat '" + counter + "' 2>/dev/null || echo 0)\n" +
		"  n=$((n+1))\n" +
		"  echo $n > '" + counter + "'\n" +
		"  if [ \"$n\" = \"1\" ]; then\n" +
		"    exit 1\n" + // first probe: docker not up yet
		"  fi\n" +
		"  echo 'Docker Compose v2.test'\n" +
		"  exit 0\n" +
		"fi\n" +
		"exit 0\n"
	installDockerShimScript(t, dir, body)

	// Pinned to docker: the podman fallback would find a real podman on PATH.
	b := &ComposeBackend{dockerCmd: "docker", fingerprint: "fp-test"}

	assert.False(t, b.available(context.Background()), "the transient first-probe failure must report unavailable")
	assert.True(t, b.available(context.Background()), "compose must be re-probed and become available once docker is up")

	data, err := os.ReadFile(counter)
	require.NoError(t, err)
	assert.Equal(t, "2", strings.TrimSpace(string(data)),
		"available must actually re-run the probe after a failure, not latch the failed result")
}

func TestComposeBackend_StartReturnsErrorWhenUnavailable(t *testing.T) {
	t.Setenv("PATH", "")
	b := NewComposeBackend("fp-test")
	_, err := b.Start(context.Background(), &model.Task{}, &model.Run{},
		&model.ComposeExecution{File: "/tmp/dc.yml", Service: "web", Mode: model.ComposeModeRun})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "docker compose unavailable")
}

// installDockerShim drops a minimal shell script named `docker` into shimDir,
// makes it executable, prepends shimDir to PATH, and arranges for it to
// record its full argv into argsFile and exit with exitCode. Tests use it to
// observe the exact arguments ComposeBackend passes to docker compose.
func installDockerShim(t *testing.T, shimDir, argsFile string, exitCode int) {
	t.Helper()
	body := "#!/bin/sh\n" +
		"echo \"$@\" > '" + argsFile + "'\n" +
		"if [ \"$1\" = \"compose\" ] && [ \"$2\" = \"version\" ]; then\n" +
		"  echo 'Docker Compose v2.test'\n" +
		"  exit 0\n" +
		"fi\n" +
		"exit " + strconv.Itoa(exitCode) + "\n"
	installDockerShimScript(t, shimDir, body)
}

// installDockerShimScript installs a custom-bodied `docker` shim so kill-ladder
// and working-dir tests can supply their own trap/sleep behavior. The body must
// still answer `docker compose version` for the availability probe. PATH is prepended with shimDir for the test's
// lifetime.
//
// The shim is executed once before returning: macOS scans a freshly written
// executable on its first exec, which under parallel test load can take longer
// than the availability probe allows and fail it. The warm-up call hits a guard line
// prepended after the shebang, so it never runs the test's body.
func installDockerShimScript(t *testing.T, shimDir, body string) {
	t.Helper()
	rest, ok := strings.CutPrefix(body, "#!/bin/sh\n")
	require.True(t, ok, "docker shim body must start with #!/bin/sh")
	body = "#!/bin/sh\n[ \"$1\" = __warm ] && exit 0\n" + rest
	shim := filepath.Join(shimDir, "docker")
	require.NoError(t, os.WriteFile(shim, []byte(body), 0755))
	require.NoError(t, exec.Command(shim, "__warm").Run(), "warm up the docker shim")
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	// Sanity-check the shim is actually resolvable on PATH.
	_, err := exec.LookPath("docker")
	require.NoError(t, err, "docker shim should resolve via PATH")
}

// installRecordingDockerShim drops a `docker` shim that appends every
// invocation's argv (one line each) to logFile, answers the availability probe,
// and prints psOutput on `docker ps ...` so reclaim/cleanup can discover IDs.
// Unlike installDockerShim (which overwrites a single args file) this preserves
// the full call sequence so tests can assert reclaim/cleanup ran.
func installRecordingDockerShim(t *testing.T, shimDir, logFile, psOutput string) {
	t.Helper()
	body := "#!/bin/sh\n" +
		"echo \"$@\" >> '" + logFile + "'\n" +
		"if [ \"$1\" = \"compose\" ] && [ \"$2\" = \"version\" ]; then\n" +
		"  echo 'Docker Compose v2.test'\n" +
		"  exit 0\n" +
		"fi\n" +
		"if [ \"$1\" = \"ps\" ]; then\n" +
		"  printf '%s' '" + psOutput + "'\n" +
		"  exit 0\n" +
		"fi\n" +
		"exit 0\n"
	installDockerShimScript(t, shimDir, body)
}

// readDockerCalls returns the recorded shim invocations as a newline-joined
// string for substring assertions. A missing log file means no calls.
func readDockerCalls(t *testing.T, logFile string) string {
	t.Helper()
	data, err := os.ReadFile(logFile)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	require.NoError(t, err)
	return string(data)
}

func drain(r io.ReadCloser) {
	if r == nil {
		return
	}
	_, _ = io.Copy(io.Discard, r)
}

// A unit that leaves the project to compose (compose_file on a task) passes no
// -p, and names its container after the task, flattened to what Docker accepts.
func TestComposeBackend_Start_NoProjectNamesContainerAfterTask(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "calls.log")
	installRecordingDockerShim(t, dir, logFile, "")

	b := &ComposeBackend{dockerCmd: "docker", fingerprint: "fp-test"}
	ce := &model.ComposeExecution{File: "/tmp/dc.yml", Service: "backup", Mode: model.ComposeModeRun}

	proc, err := b.Start(context.Background(), &model.Task{Name: "db:nightly"}, &model.Run{InstanceIndex: 0}, ce)
	require.NoError(t, err)
	go drain(proc.Stdout)
	go drain(proc.Stderr)
	proc.Wait()

	calls := readDockerCalls(t, logFile)
	assert.Contains(t, calls, "compose -f /tmp/dc.yml run ", "no -p: compose resolves the project")
	assert.Contains(t, calls, "--name db_nightly_backup_0")
}

// execHintShim answers `compose ... ps` with psOutput and psExit; every other
// call (the exec itself) fails the way compose does when no container runs.
func execHintShim(t *testing.T, psOutput string, psExit int) {
	t.Helper()
	installDockerShimScript(t, t.TempDir(), "#!/bin/sh\n"+
		"if [ \"$1\" = \"compose\" ] && [ \"$2\" = \"version\" ]; then exit 0; fi\n"+
		"for a in \"$@\"; do if [ \"$a\" = ps ]; then printf '%s' '"+psOutput+"'; exit "+strconv.Itoa(psExit)+"; fi; done\n"+
		"echo 'service \"app\" is not running' >&2\n"+
		"exit 1\n")
}

func TestComposeBackend_ExecNotRunningHint(t *testing.T) {
	file := filepath.Join(t.TempDir(), "compose.yaml")
	require.NoError(t, os.WriteFile(file, []byte("name: shop\nservices:\n  app:\n    image: alpine\n"), 0o644))
	ce := &model.ComposeExecution{File: file, Service: "app", Mode: model.ComposeModeExec, Command: "true"}

	t.Run("names the project compose searched", func(t *testing.T) {
		execHintShim(t, "", 0)
		hint := (&ComposeBackend{dockerCmd: "docker"}).execNotRunningHint(ce)
		assert.Contains(t, hint, `No running "app" container in compose project "shop"`)
		assert.Contains(t, hint, file)
	})
	t.Run("a running container means the command failed", func(t *testing.T) {
		execHintShim(t, "abc123\n", 0)
		assert.Empty(t, (&ComposeBackend{dockerCmd: "docker"}).execNotRunningHint(ce))
	})
	t.Run("no guess when docker can't tell", func(t *testing.T) {
		execHintShim(t, "", 1)
		assert.Empty(t, (&ComposeBackend{dockerCmd: "docker"}).execNotRunningHint(ce))
	})
	t.Run("wired as the exec run's ExitHint", func(t *testing.T) {
		execHintShim(t, "", 0)
		proc, err := (&ComposeBackend{dockerCmd: "docker"}).Start(context.Background(), &model.Task{Name: "schedule"}, &model.Run{}, ce)
		require.NoError(t, err)
		go drain(proc.Stdout)
		go drain(proc.Stderr)
		code, _ := proc.Wait()
		assert.Equal(t, 1, code)
		require.NotNil(t, proc.ExitHint)
		assert.Contains(t, proc.ExitHint(), `compose project "shop"`)
	})
}
