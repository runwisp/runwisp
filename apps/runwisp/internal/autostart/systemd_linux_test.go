// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package autostart

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/autostart/autostarttest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newFakeInstaller wires a systemdInstaller against FakeFS + FakeRunner
// and a scripted prompter. The returned binary path points at a real
// temp file (because the installer hashes its content).
func newFakeInstaller(t *testing.T, wsl bool) (*systemdInstaller, *autostarttest.FakeFS, *FakeRunner, *autostarttest.ScriptedPrompter, string) {
	t.Helper()
	binaryPath := filepath.Join(t.TempDir(), "runwisp")
	require.NoError(t, os.WriteFile(binaryPath, []byte("fake-binary-content"), 0755))
	fs := autostarttest.NewFakeFS()
	cmd := NewFakeRunner()
	prompter := &autostarttest.ScriptedPrompter{Mismatch: ErrAborted}
	deps := Deps{
		FS:          fs,
		Cmd:         cmd,
		Prompter:    prompter,
		Stdout:      &bytes.Buffer{},
		Home:        "/home/alice",
		User:        "alice",
		WSL:         wsl,
		Fingerprint: "bright-falcon",
		StdinIsTTY:  false,
		Euid:        1000,                   // alice: non-root, so a systemWide call needs "sudo".
		Sleep:       func(time.Duration) {}, // no-op: tests never wait out the real poll interval.
	}
	return &systemdInstaller{deps: deps}, fs, cmd, prompter, binaryPath
}

func defaultInstallOpts(binary string) InstallOptions {
	return InstallOptions{
		Binary:  binary,
		Config:  "/home/alice/.config/runwisp/runwisp.toml",
		DataDir: "/home/alice/.local/share/runwisp",
		Host:    "127.0.0.1",
		Port:    9477,
	}
}

func TestSystemdComputePlan_FreshInstall(t *testing.T) {
	inst, _, cmd, _, binary := newFakeInstaller(t, false)
	cmd.Expect("loginctl", []string{"show-user", "--property=Linger", "alice"},
		[]byte("Linger=no\n"), nil, nil)

	plan, err := inst.ComputePlan(context.Background(), defaultInstallOpts(binary))
	require.NoError(t, err)
	assert.Equal(t, PlanInstall, plan.Kind)
	assert.Equal(t, "/home/alice/.config/systemd/user/runwisp-bright-falcon.service", plan.UnitPath)
	assert.False(t, plan.LingerOn)

	// Step sequence: write unit, daemon-reload, enable-linger, enable --now.
	require.Len(t, plan.Steps, 4)
	assert.Contains(t, plan.Steps[0].Description, "Write unit file")
	assert.Contains(t, plan.Steps[1].Description, "daemon-reload")
	assert.Contains(t, plan.Steps[2].Description, "enable-linger")
	assert.Contains(t, plan.Steps[3].Description, "enable --now")
}

func TestSystemdComputePlan_LingerAlreadyOnSkipsStep(t *testing.T) {
	inst, _, cmd, _, binary := newFakeInstaller(t, false)
	cmd.Expect("loginctl", []string{"show-user", "--property=Linger", "alice"},
		[]byte("Linger=yes\n"), nil, nil)

	plan, err := inst.ComputePlan(context.Background(), defaultInstallOpts(binary))
	require.NoError(t, err)
	assert.True(t, plan.LingerOn)
	assert.NotContains(t, stepDescriptions(plan.Steps), "enable-linger", "linger step must be skipped when Linger=yes")
}

func TestSystemdComputePlan_WSLAppendsPostscript(t *testing.T) {
	inst, _, cmd, _, binary := newFakeInstaller(t, true)
	cmd.Expect("loginctl", []string{"show-user", "--property=Linger", "alice"},
		[]byte("Linger=no\n"), nil, nil)

	plan, err := inst.ComputePlan(context.Background(), defaultInstallOpts(binary))
	require.NoError(t, err)
	assert.Contains(t, stepDescriptions(plan.Steps), "Windows Task Scheduler")
}

func TestSystemdComputePlan_NoopWhenInstalled(t *testing.T) {
	inst, fs, cmd, _, binary := newFakeInstaller(t, false)
	cmd.Expect("loginctl", []string{"show-user", "--property=Linger", "alice"},
		[]byte("Linger=yes\n"), nil, nil)

	// First-time install to produce the desired body, then write it
	// to FakeFS so the second ComputePlan call sees a match.
	body, err := inst.renderUnit(defaultInstallOpts(binary))
	require.NoError(t, err)
	require.NoError(t, fs.WriteFile("/home/alice/.config/systemd/user/runwisp-bright-falcon.service", body, 0644))

	plan, err := inst.ComputePlan(context.Background(), defaultInstallOpts(binary))
	require.NoError(t, err)
	assert.Equal(t, PlanNoop, plan.Kind)
	assert.Empty(t, plan.Steps)
}

func TestSystemdComputePlan_ConflictRequiresForce(t *testing.T) {
	inst, fs, cmd, _, binary := newFakeInstaller(t, false)
	cmd.Expect("loginctl", []string{"show-user", "--property=Linger", "alice"},
		[]byte("Linger=yes\n"), nil, nil)

	require.NoError(t, fs.WriteFile(
		"/home/alice/.config/systemd/user/runwisp-bright-falcon.service",
		[]byte("# hand-written by alice\n[Unit]\nDescription=mine\n"),
		0644,
	))

	plan, err := inst.ComputePlan(context.Background(), defaultInstallOpts(binary))
	require.NoError(t, err)
	assert.Equal(t, PlanConflict, plan.Kind)
}

func TestSystemdInstall_HappyPath(t *testing.T) {
	inst, fs, cmd, prompter, binary := newFakeInstaller(t, false)
	opts := defaultInstallOpts(binary)
	prompter.YesNo = []bool{true} // accept the Proceed? prompt

	// runRenderUnit calls renderUnit via ComputePlan which calls
	// checkLinger; the Install path then calls daemon-reload,
	// loginctl enable-linger, enable --now.
	cmd.Expect("loginctl", []string{"show-user", "--property=Linger", "alice"},
		[]byte("Linger=no\n"), nil, nil)
	expectSystemctl(cmd, "--user", "daemon-reload")
	cmd.Expect("sudo", []string{"loginctl", "enable-linger", "alice"}, nil, nil, nil)
	expectSystemctl(cmd, "--user", "enable", "--now", "runwisp-bright-falcon.service")
	cmd.Expect("systemctl", []string{"--user", "show", "-p", "ActiveState,SubState,NRestarts,MainPID", "runwisp-bright-falcon.service"},
		[]byte("ActiveState=active\nSubState=running\n"), nil, nil)

	// `preflight` checks config exists.
	require.NoError(t, fs.WriteFile(opts.Config, []byte("[scheduler]\n"), 0644))

	out := &bytes.Buffer{}
	err := inst.Install(context.Background(), opts, out)
	require.NoError(t, err)

	written, err := fs.ReadFile("/home/alice/.config/systemd/user/runwisp-bright-falcon.service")
	require.NoError(t, err)
	assert.Contains(t, string(written), ManagedMarker)
	assert.Contains(t, string(written), opts.Binary)
	assert.Equal(t, 0, cmd.Remaining(), "every scripted command must have been consumed")
	assert.Contains(t, out.String(), "Installed and started.")
}

// TestSystemdInstall_CrashLoopWarnsInsteadOfClaimingSuccess covers the
// Type=simple gap: `enable --now` returns as soon as the process forks, so a
// unit that's already crash-looping must not be reported as a plain success.
func TestSystemdInstall_CrashLoopWarnsInsteadOfClaimingSuccess(t *testing.T) {
	inst, fs, cmd, prompter, binary := newFakeInstaller(t, false)
	opts := defaultInstallOpts(binary)
	prompter.YesNo = []bool{true}

	cmd.Expect("loginctl", []string{"show-user", "--property=Linger", "alice"},
		[]byte("Linger=no\n"), nil, nil)
	expectSystemctl(cmd, "--user", "daemon-reload")
	cmd.Expect("sudo", []string{"loginctl", "enable-linger", "alice"}, nil, nil, nil)
	expectSystemctl(cmd, "--user", "enable", "--now", "runwisp-bright-falcon.service")
	cmd.Expect("systemctl", []string{"--user", "show", "-p", "ActiveState,SubState,NRestarts,MainPID", "runwisp-bright-falcon.service"},
		[]byte("ActiveState=activating\nSubState=auto-restart\n"), nil, nil)

	require.NoError(t, fs.WriteFile(opts.Config, []byte("[scheduler]\n"), 0644))

	out := &bytes.Buffer{}
	err := inst.Install(context.Background(), opts, out)
	// The install steps themselves all genuinely succeeded; this is a
	// warning, not a hard failure of the Install call.
	require.NoError(t, err)
	assert.Equal(t, 0, cmd.Remaining(), "every scripted call must have been consumed")

	assert.NotContains(t, out.String(), "Installed and started.")
	assert.Contains(t, out.String(), "not up yet")
	assert.Contains(t, out.String(), "journalctl --user -u runwisp-bright-falcon.service")
	assert.Contains(t, out.String(), "runwisp service status")
}

func TestSystemdInstall_ConfigMissingErrors(t *testing.T) {
	inst, _, cmd, _, binary := newFakeInstaller(t, false)
	cmd.Expect("loginctl", []string{"show-user", "--property=Linger", "alice"},
		[]byte("Linger=yes\n"), nil, nil)

	err := inst.Install(context.Background(), defaultInstallOpts(binary), &bytes.Buffer{})
	assert.ErrorIs(t, err, ErrConfigMissing)
}

// A station daemon needs no runwisp.toml, but it exits without its token, so the
// environment has to be on disk before the unit first starts.
func TestSystemdInstall_StationWithoutConfig(t *testing.T) {
	inst, fs, cmd, prompter, binary := newFakeInstaller(t, false)
	prompter.YesNo = []bool{true}
	cmd.Expect("loginctl", []string{"show-user", "--property=Linger", "alice"},
		[]byte("Linger=yes\n"), nil, nil)
	expectSystemctl(cmd, "--user", "daemon-reload")
	expectSystemctl(cmd, "--user", "enable", "--now", "runwisp-bright-falcon.service")
	cmd.Expect("systemctl", []string{"--user", "show", "-p", "ActiveState,SubState,NRestarts,MainPID", "runwisp-bright-falcon.service"},
		[]byte("ActiveState=active\nSubState=running\n"), nil, nil)
	opts := defaultInstallOpts(binary)
	opts.Station = true
	opts.Env = map[string]string{"RUNWISP_STATION_TOKEN": "rws_x"}

	out := &bytes.Buffer{}
	require.NoError(t, inst.Install(context.Background(), opts, out))
	assert.Contains(t, out.String(), "Installed and started.")
	assert.Less(t, strings.Index(out.String(), "Saved your RUNWISP_*"), strings.Index(out.String(), "Installed and started."))

	// The follow-up write finds nothing to change, so the daemon isn't restarted.
	path, change, err := inst.WriteEnvDropIn(context.Background(), opts, EnvDropInName, opts.Env)
	require.NoError(t, err)
	assert.Equal(t, DropInUnchanged, change)
	body, err := fs.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(body), "rws_x")
}

func TestSystemdUninstall_Symmetric(t *testing.T) {
	inst, fs, cmd, prompter, binary := newFakeInstaller(t, false)
	opts := defaultInstallOpts(binary)
	prompter.YesNo = []bool{true}
	body, err := inst.renderUnit(opts)
	require.NoError(t, err)
	unitPath := "/home/alice/.config/systemd/user/runwisp-bright-falcon.service"
	require.NoError(t, fs.WriteFile(unitPath, body, 0644))

	expectSystemctl(cmd, "--user", "stop", "runwisp-bright-falcon.service")
	expectSystemctl(cmd, "--user", "disable", "runwisp-bright-falcon.service")
	expectSystemctl(cmd, "--user", "daemon-reload")

	out := &bytes.Buffer{}
	err = inst.Uninstall(context.Background(), UninstallOptions{DataDir: opts.DataDir}, out)
	require.NoError(t, err)

	_, err = fs.ReadFile(unitPath)
	assert.Error(t, err, "unit file must be removed")
	assert.Contains(t, out.String(), "Uninstalled.")
}

func TestSystemdUninstall_PurgeRequiresLiteralWord(t *testing.T) {
	inst, fs, _, prompter, binary := newFakeInstaller(t, false)
	body, err := inst.renderUnit(defaultInstallOpts(binary))
	require.NoError(t, err)
	unitPath := "/home/alice/.config/systemd/user/runwisp-bright-falcon.service"
	require.NoError(t, fs.WriteFile(unitPath, body, 0644))

	// Operator confirmed "Proceed?", then typed something other than
	// "delete" — uninstall must abort before touching the data dir.
	prompter.YesNo = []bool{true}
	prompter.Literals = []string{"yes"}

	err = inst.Uninstall(context.Background(),
		UninstallOptions{Purge: true, DataDir: "/home/alice/runwisp"},
		&bytes.Buffer{},
	)
	assert.ErrorIs(t, err, ErrAborted)
}

func TestSystemdRender_Print(t *testing.T) {
	inst, _, _, _, binary := newFakeInstaller(t, false)
	body, err := inst.Render(defaultInstallOpts(binary))
	require.NoError(t, err)
	s := string(body)
	assert.True(t, strings.HasPrefix(s, ManagedMarker),
		"render output must start with the managed marker so --print writes a ready-to-cp file")
	assert.Contains(t, s, "ExecStart=")
	assert.Contains(t, s, "Type=simple")
	assert.Contains(t, s, "WantedBy=default.target")
}

// Station mode swaps the subcommand and nothing else: the unit never carries the
// token (it rides the 0600 env drop-in), so --print is safe to paste anywhere.
func TestSystemdRender_Station(t *testing.T) {
	inst, _, _, _, binary := newFakeInstaller(t, false)
	opts := defaultInstallOpts(binary)
	opts.Station = true
	body, err := inst.Render(opts)
	require.NoError(t, err)
	s := string(body)
	assert.Contains(t, s, " station --no-tui --config ")
	assert.NotContains(t, s, " daemon --config ")
	assert.NotContains(t, strings.ToUpper(s), "TOKEN")
}

func TestSystemdStatus_NotInstalled(t *testing.T) {
	inst, _, cmd, _, binary := newFakeInstaller(t, false)

	// systemctl is-enabled / is-active / show / loginctl all return
	// errors when nothing is installed; FakeRunner needs explicit
	// entries even for negative cases.
	cmd.Expect("systemctl", []string{"--user", "is-enabled", "runwisp-bright-falcon.service"}, nil, nil, assertErrFake("no unit"))
	cmd.Expect("systemctl", []string{"--user", "is-active", "runwisp-bright-falcon.service"}, nil, nil, assertErrFake("no unit"))
	cmd.Expect("systemctl", []string{"--user", "show", "-p", "ActiveEnterTimestamp", "--value", "runwisp-bright-falcon.service"}, []byte("n/a\n"), nil, nil)
	cmd.Expect("loginctl", []string{"show-user", "--property=Linger", "alice"}, []byte("Linger=no\n"), nil, nil)

	st, err := inst.Status(context.Background(), defaultInstallOpts(binary))
	require.NoError(t, err)
	assert.False(t, st.UnitExists)
	assert.False(t, st.Installed)
}

func TestSystemdNew_HappyPath(t *testing.T) {
	inst, err := New(Deps{
		Home:        "/home/alice",
		User:        "alice",
		Fingerprint: "bright-falcon",
	})
	require.NoError(t, err)
	require.NotNil(t, inst)
}

func TestSystemdNew_Validation(t *testing.T) {
	cases := []struct {
		name string
		deps Deps
		want string
	}{
		{"missing-home", Deps{User: "alice", Fingerprint: "fp"}, "HOME is not set"},
		{"missing-user", Deps{Home: "/h", Fingerprint: "fp"}, "user is not set"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(tc.deps)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// The system unit is named runwisp.service outright, so a host that cannot
// produce a fingerprint can still install, inspect, and remove it. Only the
// user scope, whose unit name embeds the fingerprint, needs one — and it
// says so where the name would be derived rather than at construction.
func TestSystemdNew_FingerprintOnlyRequiredForUserScope(t *testing.T) {
	inst, err := New(Deps{Home: "/h", User: "alice", FS: autostarttest.NewFakeFS()})
	require.NoError(t, err)

	// The system plan may still fail for unrelated reasons (no cron probe
	// wired up here) — what matters is that it never fails for want of a
	// fingerprint.
	if _, err = inst.ComputePlan(t.Context(), InstallOptions{System: true}); err != nil {
		assert.NotContains(t, err.Error(), "fingerprint is required")
	}

	_, err = inst.ComputePlan(t.Context(), InstallOptions{System: false})
	require.ErrorContains(t, err, "fingerprint is required")
}

// ScopeCandidates reports the user path only when it can actually be
// named — DetectScope treats an empty path as "that scope does not exist
// here" rather than statting a truncated `runwisp-.service`.
func TestScopeCandidates_UserPathNeedsFingerprint(t *testing.T) {
	systemPath, userPath := ScopeCandidates(Deps{Home: "/home/alice", User: "alice"})
	assert.Equal(t, "/etc/systemd/system/runwisp.service", systemPath)
	assert.Empty(t, userPath)

	systemPath, userPath = ScopeCandidates(Deps{Home: "/home/alice", User: "alice", Fingerprint: "bright-falcon"})
	assert.Equal(t, "/etc/systemd/system/runwisp.service", systemPath)
	assert.Equal(t, "/home/alice/.config/systemd/user/runwisp-bright-falcon.service", userPath)
}

func TestWSLTaskSchedulerPostscript_KnownDistro(t *testing.T) {
	t.Setenv("WSL_DISTRO_NAME", "Ubuntu-24.04")
	got := wslTaskSchedulerPostscript()
	assert.Contains(t, got, "Ubuntu-24.04")
	assert.Contains(t, got, "RunWispBoot")
	assert.Contains(t, got, "PowerShell")
}

func TestWSLTaskSchedulerPostscript_FallbackPlaceholder(t *testing.T) {
	t.Setenv("WSL_DISTRO_NAME", "")
	got := wslTaskSchedulerPostscript()
	assert.Contains(t, got, "<distro>")
}

func TestParseSystemdTimestamp(t *testing.T) {
	cases := []struct {
		name     string
		in       string
		wantZero bool
	}{
		{"empty", "", true},
		{"na", "n/a", true},
		{"zero-prefix", "0", true},
		{"weekday-layout", "Mon 2024-09-30 12:34:56 UTC", false},
		{"plain-layout", "2024-09-30 12:34:56 UTC", false},
		{"unparseable", "yesterday", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseSystemdTimestamp(tc.in)
			if tc.wantZero {
				assert.True(t, got.IsZero(), "want zero time, got %v", got)
			} else {
				assert.False(t, got.IsZero(), "want non-zero time")
				assert.Equal(t, 2024, got.Year())
				assert.Equal(t, time.September, got.Month())
				assert.Equal(t, 30, got.Day())
			}
		})
	}
}

func TestSystemdRunDaemonReload_SystemWideSuccess(t *testing.T) {
	inst, _, cmd, _, _ := newFakeInstaller(t, false)
	cmd.Expect("sudo", []string{"systemctl", "daemon-reload"}, nil, nil, nil)
	require.NoError(t, inst.runDaemonReload(context.Background(), true))
}

func TestSystemdRunDaemonReload_SystemWideAsRoot_SkipsSudo(t *testing.T) {
	inst, _, cmd, _, _ := newFakeInstaller(t, false)
	inst.deps.Euid = 0
	expectSystemctl(cmd, "daemon-reload")
	require.NoError(t, inst.runDaemonReload(context.Background(), true))
}

func TestSystemdRunDaemonReload_SystemWideError(t *testing.T) {
	inst, _, cmd, _, _ := newFakeInstaller(t, false)
	cmd.Expect("sudo", []string{"systemctl", "daemon-reload"}, nil, []byte("permission denied"),
		assertErrFake("sudo failed"))
	err := inst.runDaemonReload(context.Background(), true)
	require.ErrorContains(t, err, "daemon-reload")
	assert.Contains(t, err.Error(), "permission denied")
}

func TestSystemdRunDaemonReload_UserModeError(t *testing.T) {
	inst, _, cmd, _, _ := newFakeInstaller(t, false)
	cmd.Expect("systemctl", []string{"--user", "daemon-reload"}, nil, []byte("nope"),
		assertErrFake("user failed"))
	err := inst.runDaemonReload(context.Background(), false)
	require.ErrorContains(t, err, "--user daemon-reload")
}

func TestSystemdRunEnableNow_SystemWideSuccess(t *testing.T) {
	inst, _, cmd, _, _ := newFakeInstaller(t, false)
	cmd.Expect("sudo", []string{"systemctl", "enable", "--now", "runwisp.service"}, nil, nil, nil)
	require.NoError(t, inst.runEnableNow(context.Background(), true))
}

func TestSystemdRunEnableNow_SystemWideError(t *testing.T) {
	inst, _, cmd, _, _ := newFakeInstaller(t, false)
	cmd.Expect("sudo", []string{"systemctl", "enable", "--now", "runwisp.service"},
		nil, []byte("bad unit"), assertErrFake("sudo failed"))
	err := inst.runEnableNow(context.Background(), true)
	require.ErrorContains(t, err, "enable --now")
}

func TestSystemdRunEnableNow_UserModeError(t *testing.T) {
	inst, _, cmd, _, _ := newFakeInstaller(t, false)
	cmd.Expect("systemctl", []string{"--user", "enable", "--now", "runwisp-bright-falcon.service"},
		nil, []byte("denied"), assertErrFake("user failed"))
	err := inst.runEnableNow(context.Background(), false)
	require.ErrorContains(t, err, "--user enable --now")
}

func TestSystemdApplyUninstall_StopAndDisableErrorsAreWarnings(t *testing.T) {
	inst, fs, cmd, _, binary := newFakeInstaller(t, false)
	opts := defaultInstallOpts(binary)
	body, err := inst.renderUnit(opts)
	require.NoError(t, err)
	unitPath := "/home/alice/.config/systemd/user/runwisp-bright-falcon.service"
	require.NoError(t, fs.WriteFile(unitPath, body, 0o644))

	// Both stop and disable fail; the function should continue, still
	// remove the unit, and warn on daemon-reload errors too.
	cmd.Expect("systemctl", []string{"--user", "stop", "runwisp-bright-falcon.service"},
		nil, []byte("inactive"), assertErrFake("stop failed"))
	cmd.Expect("systemctl", []string{"--user", "disable", "runwisp-bright-falcon.service"},
		nil, []byte("disabled"), assertErrFake("disable failed"))
	cmd.Expect("systemctl", []string{"--user", "daemon-reload"},
		nil, []byte("reload err"), assertErrFake("reload failed"))

	out := &bytes.Buffer{}
	plan, err := inst.computeUninstallPlan(context.Background(), UninstallOptions{})
	require.NoError(t, err)
	err = inst.applyUninstall(context.Background(), plan, UninstallOptions{DataDir: opts.DataDir}, out)
	require.NoError(t, err)

	s := out.String()
	assert.Contains(t, s, "Warning: systemctl --user stop")
	assert.Contains(t, s, "Warning: systemctl --user disable")
	assert.Contains(t, s, "Warning: systemctl --user daemon-reload")
	assert.Contains(t, s, "Removed "+unitPath)
}

func TestSystemdApplyUninstall_PurgeRemovesDataDir(t *testing.T) {
	inst, fs, cmd, _, binary := newFakeInstaller(t, false)
	opts := defaultInstallOpts(binary)
	body, err := inst.renderUnit(opts)
	require.NoError(t, err)
	unitPath := "/home/alice/.config/systemd/user/runwisp-bright-falcon.service"
	require.NoError(t, fs.WriteFile(unitPath, body, 0o644))

	// Real temp data dir so os.RemoveAll has something to act on.
	dataDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dataDir, "marker"), []byte("x"), 0o600))

	expectSystemctl(cmd, "--user", "stop", "runwisp-bright-falcon.service")
	expectSystemctl(cmd, "--user", "disable", "runwisp-bright-falcon.service")
	expectSystemctl(cmd, "--user", "daemon-reload")

	plan, err := inst.computeUninstallPlan(context.Background(), UninstallOptions{})
	require.NoError(t, err)

	out := &bytes.Buffer{}
	err = inst.applyUninstall(context.Background(), plan, UninstallOptions{Purge: true, DataDir: dataDir}, out)
	require.NoError(t, err)

	_, err = os.Stat(dataDir)
	assert.True(t, os.IsNotExist(err), "data dir must be removed")
	assert.Contains(t, out.String(), "Purged data dir "+dataDir)
}

func TestSystemdStatus_Installed_FullPath(t *testing.T) {
	inst, fs, cmd, _, binary := newFakeInstaller(t, false)
	opts := defaultInstallOpts(binary)

	// Write a managed unit (using a real render so markers match).
	body, err := inst.renderUnit(opts)
	require.NoError(t, err)
	unitPath := "/home/alice/.config/systemd/user/runwisp-bright-falcon.service"
	require.NoError(t, fs.WriteFile(unitPath, body, 0o644))

	// Data dir on real disk so isDirWritable works, plus registered in
	// FakeFS so Status's Stat returns IsDir==true.
	dataDir := t.TempDir()
	opts.DataDir = dataDir
	require.NoError(t, fs.MkdirAll(dataDir, 0o755))

	cmd.Expect("systemctl", []string{"--user", "is-enabled", "runwisp-bright-falcon.service"},
		[]byte("enabled\n"), nil, nil)
	cmd.Expect("systemctl", []string{"--user", "is-active", "runwisp-bright-falcon.service"},
		[]byte("active\n"), nil, nil)
	cmd.Expect("systemctl", []string{"--user", "show", "-p", "ActiveEnterTimestamp", "--value", "runwisp-bright-falcon.service"},
		[]byte("Mon 2024-09-30 12:34:56 UTC\n"), nil, nil)
	cmd.Expect("loginctl", []string{"show-user", "--property=Linger", "alice"},
		[]byte("Linger=yes\n"), nil, nil)

	st, err := inst.Status(context.Background(), opts)
	require.NoError(t, err)
	assert.True(t, st.UnitExists)
	assert.True(t, st.UnitManaged)
	assert.True(t, st.Installed)
	assert.True(t, st.BinaryExists)
	assert.True(t, st.Autostart)
	assert.True(t, st.Running)
	assert.True(t, st.Linger)
	assert.True(t, st.DataDirWritable)
	assert.False(t, st.LastStart.IsZero())
	assert.NotEmpty(t, st.ExpectedConfigHash)
	assert.NotEmpty(t, st.BinaryOnDiskSHA)
	assert.Contains(t, st.LogsHint, "journalctl")
}

func TestSystemdEnvPath_FallsBackToDefaultWhenUnset(t *testing.T) {
	t.Setenv("PATH", "")
	assert.Equal(t, defaultPATH, envPath())
}

func TestSystemdEnvPath_UsesEnvWhenSet(t *testing.T) {
	t.Setenv("PATH", "/custom/bin")
	assert.Equal(t, "/custom/bin", envPath())
}

// stepDescriptions flattens a plan's steps into one string so a test can ask
// whether a step is present without pinning its exact wording.
func stepDescriptions(steps []Step) string {
	out := make([]string, len(steps))
	for i, s := range steps {
		out[i] = s.Description
	}
	return strings.Join(out, "\n")
}

// assertErrFake returns a sentinel error tagged with a message so the
// stub-vs-error path is clear in test failures.
func assertErrFake(msg string) error {
	return fakeErr(msg)
}

type fakeErr string

func (f fakeErr) Error() string { return string(f) }

func TestSystemdStopRestart_RunSystemctlUserVerbs(t *testing.T) {
	inst, _, cmd, _, binary := newFakeInstaller(t, false)
	opts := defaultInstallOpts(binary)

	expectSystemctl(cmd, "--user", "stop", "runwisp-bright-falcon.service")
	require.NoError(t, inst.Stop(context.Background(), opts))

	expectSystemctl(cmd, "--user", "reset-failed", "runwisp-bright-falcon.service")
	expectSystemctl(cmd, "--user", "restart", "runwisp-bright-falcon.service")
	require.NoError(t, inst.Restart(context.Background(), opts))

	assert.Zero(t, cmd.Remaining())
}

func TestSystemdStopRestart_SystemWideUsesSudo(t *testing.T) {
	inst, _, cmd, _, binary := newFakeInstaller(t, false)
	opts := defaultInstallOpts(binary)
	opts.System = true

	// System-wide drops the per-instance fingerprint suffix: one host has
	// exactly one system daemon, so the name can't depend on which cwd
	// `service install --system` happened to run from.
	cmd.Expect("sudo", []string{"systemctl", "stop", "runwisp.service"}, nil, nil, nil)
	require.NoError(t, inst.Stop(context.Background(), opts))

	cmd.Expect("sudo", []string{"systemctl", "reset-failed", "runwisp.service"}, nil, nil, nil)
	cmd.Expect("sudo", []string{"systemctl", "restart", "runwisp.service"}, nil, nil, nil)
	require.NoError(t, inst.Restart(context.Background(), opts))

	assert.Zero(t, cmd.Remaining())
}

// systemd counts manual restarts toward StartLimitBurst, so five `runwisp
// restart`s in five minutes used to hit start-limit-hit and fire the cron
// failsafe. Restart clears the failed state first, and a reset-failed error
// (an old systemd, a unit that never failed) never blocks the restart.
func TestSystemdRestart_ResetsStartLimitFirst(t *testing.T) {
	inst, _, cmd, _, binary := newFakeInstaller(t, false)
	inst.deps.Euid = 0
	opts := defaultInstallOpts(binary)
	opts.System = true

	cmd.Expect("systemctl", []string{"reset-failed", "runwisp.service"}, nil, []byte("Unit not loaded"), errors.New("exit status 1"))
	expectSystemctl(cmd, "restart", "runwisp.service")
	require.NoError(t, inst.Restart(context.Background(), opts))

	assert.Zero(t, cmd.Remaining())
}

func TestSystemdStopRestart_SystemWideAsRoot_SkipsSudo(t *testing.T) {
	inst, _, cmd, _, binary := newFakeInstaller(t, false)
	inst.deps.Euid = 0 // a minimal root container image may have no `sudo` binary at all.
	opts := defaultInstallOpts(binary)
	opts.System = true

	expectSystemctl(cmd, "stop", "runwisp.service")
	require.NoError(t, inst.Stop(context.Background(), opts))

	assert.Zero(t, cmd.Remaining())
}

func TestSystemdStop_SurfacesStderr(t *testing.T) {
	inst, _, cmd, _, binary := newFakeInstaller(t, false)
	cmd.Expect("systemctl", []string{"--user", "stop", "runwisp-bright-falcon.service"},
		nil, []byte("Failed to stop unit"), errors.New("exit status 1"))

	err := inst.Stop(context.Background(), defaultInstallOpts(binary))
	require.ErrorContains(t, err, "Failed to stop unit")
}

func TestSystemdServiceName_SystemDropsFingerprintSuffix(t *testing.T) {
	inst, _, _, _, _ := newFakeInstaller(t, false)
	assert.Equal(t, "runwisp-bright-falcon.service", inst.serviceName(false))
	assert.Equal(t, "runwisp.service", inst.serviceName(true))
}

func TestSystemdUnitPath_SystemUsesSystemDir(t *testing.T) {
	inst, _, _, _, _ := newFakeInstaller(t, false)
	assert.Equal(t, "/home/alice/.config/systemd/user/runwisp-bright-falcon.service", inst.unitPath(false))
	assert.Equal(t, "/etc/systemd/system/runwisp.service", inst.unitPath(true))
}

func TestSystemdComputeUninstallPlan_SystemWide(t *testing.T) {
	inst, fs, _, _, binary := newFakeInstaller(t, false)
	opts := defaultInstallOpts(binary)
	opts.System = true
	body, err := inst.renderUnit(opts)
	require.NoError(t, err)
	unitPath := "/etc/systemd/system/runwisp.service"
	require.NoError(t, fs.WriteFile(unitPath, body, 0644))

	plan, err := inst.computeUninstallPlan(context.Background(), UninstallOptions{System: true})
	require.NoError(t, err)
	assert.Equal(t, unitPath, plan.UnitPath)
	assert.Equal(t, PlanUninstall, plan.Kind)

	descriptions := make([]string, len(plan.Steps))
	for i, step := range plan.Steps {
		descriptions[i] = step.Description
	}
	assert.Contains(t, descriptions[0], "sudo systemctl stop runwisp.service")
	assert.Contains(t, descriptions[1], "sudo systemctl disable runwisp.service")
	assert.Contains(t, descriptions[3], "sudo systemctl daemon-reload")
}

func TestSystemdComputeUninstallPlan_UserScopedUnaffectedByOtherInstance(t *testing.T) {
	// A user-scoped uninstall plan must never look at the system unit path —
	// this is the regression the missing UninstallOptions.System field caused:
	// `sudo runwisp service uninstall` against a --system install used to
	// silently classify against the user path and report Noop.
	inst, fs, _, _, binary := newFakeInstaller(t, false)
	opts := defaultInstallOpts(binary)
	opts.System = true
	body, err := inst.renderUnit(opts)
	require.NoError(t, err)
	require.NoError(t, fs.WriteFile("/etc/systemd/system/runwisp.service", body, 0644))

	plan, err := inst.computeUninstallPlan(context.Background(), UninstallOptions{System: false})
	require.NoError(t, err)
	assert.Equal(t, PlanNoop, plan.Kind, "a user-scoped uninstall must not see the system unit")
}

func TestSystemdApplyUninstall_SystemWide(t *testing.T) {
	inst, fs, cmd, _, binary := newFakeInstaller(t, false)
	opts := defaultInstallOpts(binary)
	opts.System = true
	body, err := inst.renderUnit(opts)
	require.NoError(t, err)
	unitPath := "/etc/systemd/system/runwisp.service"
	require.NoError(t, fs.WriteFile(unitPath, body, 0644))

	cmd.Expect("sudo", []string{"systemctl", "stop", "runwisp.service"}, nil, nil, nil)
	cmd.Expect("sudo", []string{"systemctl", "disable", "runwisp.service"}, nil, nil, nil)
	cmd.Expect("sudo", []string{"systemctl", "daemon-reload"}, nil, nil, nil)

	plan, err := inst.computeUninstallPlan(context.Background(), UninstallOptions{System: true})
	require.NoError(t, err)

	out := &bytes.Buffer{}
	err = inst.applyUninstall(context.Background(), plan, UninstallOptions{System: true}, out)
	require.NoError(t, err)

	_, err = fs.ReadFile(unitPath)
	assert.Error(t, err, "system unit file must be removed")
	assert.Zero(t, cmd.Remaining())
}

// uninstallWithDropIns installs a system unit plus the named drop-ins, uninstalls
// it, and returns the fake disk and what the uninstall printed.
func uninstallWithDropIns(t *testing.T, dropIns map[string]string) (*autostarttest.FakeFS, string) {
	t.Helper()
	inst, disk, cmd, _, binary := newFakeInstaller(t, false)
	opts := defaultInstallOpts(binary)
	opts.System = true
	body, err := inst.renderUnit(opts)
	require.NoError(t, err)
	require.NoError(t, disk.WriteFile("/etc/systemd/system/runwisp.service", body, 0644))
	for name, content := range dropIns {
		require.NoError(t, disk.WriteFile("/etc/systemd/system/runwisp.service.d/"+name, []byte(content), 0600))
	}
	cmd.Expect("sudo", []string{"systemctl", "stop", "runwisp.service"}, nil, nil, nil)
	cmd.Expect("sudo", []string{"systemctl", "disable", "runwisp.service"}, nil, nil, nil)
	cmd.Expect("sudo", []string{"systemctl", "daemon-reload"}, nil, nil, nil)

	plan, err := inst.computeUninstallPlan(context.Background(), UninstallOptions{System: true})
	require.NoError(t, err)
	out := &bytes.Buffer{}
	require.NoError(t, inst.applyUninstall(context.Background(), plan, UninstallOptions{System: true}, out))
	return disk, out.String()
}

// Uninstall takes away the drop-ins RunWisp wrote (the generated password, the
// captured environment) and the directory they leave empty.
func TestSystemdApplyUninstall_RemovesItsDropInsAndTheEmptyDirectory(t *testing.T) {
	disk, out := uninstallWithDropIns(t, map[string]string{
		"password.conf":    "[Service]\nEnvironment=RUNWISP_PASSWORD=x\n",
		"runwisp-env.conf": "[Service]\n",
	})

	for _, p := range []string{
		"/etc/systemd/system/runwisp.service.d/password.conf",
		"/etc/systemd/system/runwisp.service.d/runwisp-env.conf",
		"/etc/systemd/system/runwisp.service.d",
	} {
		_, err := disk.Stat(p)
		assert.ErrorIs(t, err, fs.ErrNotExist, p)
		assert.Contains(t, out, "Removed "+p)
	}
}

// A file an operator added beside ours is not ours to delete, and keeps the
// directory alive.
func TestSystemdApplyUninstall_KeepsForeignDropIns(t *testing.T) {
	disk, out := uninstallWithDropIns(t, map[string]string{
		"password.conf": "[Service]\n",
		"limits.conf":   "[Service]\nLimitNOFILE=4096\n",
	})

	_, err := disk.Stat("/etc/systemd/system/runwisp.service.d/password.conf")
	assert.ErrorIs(t, err, fs.ErrNotExist)
	_, err = disk.Stat("/etc/systemd/system/runwisp.service.d/limits.conf")
	assert.NoError(t, err)
	assert.Contains(t, out, "Left /etc/systemd/system/runwisp.service.d in place")
}

// The probes run as the calling user, without sudo: `takeover` run without
// root used to ask for a password just to look at the units.
func TestSystemdStatus_SystemWide_NoLingerRowAndSudoJournalHint(t *testing.T) {
	inst, _, cmd, _, binary := newFakeInstaller(t, false)
	opts := defaultInstallOpts(binary)
	opts.System = true

	cmd.Expect("systemctl", []string{"is-enabled", "runwisp.service"}, nil, nil, assertErrFake("no unit"))
	cmd.Expect("systemctl", []string{"is-active", "runwisp.service"}, nil, nil, assertErrFake("no unit"))
	cmd.Expect("systemctl", []string{"show", "-p", "ActiveEnterTimestamp", "--value", "runwisp.service"}, []byte("n/a\n"), nil, nil)

	st, err := inst.Status(context.Background(), opts)
	require.NoError(t, err)
	assert.Equal(t, "/etc/systemd/system/runwisp.service", st.UnitPath)
	assert.Equal(t, "sudo journalctl -u runwisp.service", st.LogsHint)
	assert.False(t, st.Linger, "system-wide has no per-user session to linger")
	assert.Zero(t, cmd.Remaining(), "checkLinger must not be called for a system-wide unit")
}

// enableWatcher runs check right before `enable --now` reaches the fake runner.
type enableWatcher struct {
	*FakeRunner
	check func()
}

func (w enableWatcher) Run(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	if slices.Contains(args, "enable") {
		w.check()
	}
	return w.FakeRunner.Run(ctx, name, args...)
}

// The password drop-in used to be written after `enable --now`, followed by a
// restart: the service started twice within a second, and the first start
// fired run_on_start tasks only to kill them. It is now written before the
// unit's first start, with nothing restarted afterwards.
func TestSystemdInstall_SavesPasswordBeforeFirstStart(t *testing.T) {
	inst, fs, cmd, _, binary := newFakeInstaller(t, false)
	inst.deps.Euid = 0
	opts := systemInstallOpts(binary)
	opts.PreConfirmed = true
	opts.Password = "%h%%pw"
	require.NoError(t, fs.WriteFile(opts.Config, []byte("[scheduler]\n"), 0644))
	path := "/etc/systemd/system/runwisp.service.d/password.conf"
	savedAtEnable := false
	inst.deps.Cmd = enableWatcher{FakeRunner: cmd, check: func() {
		_, err := fs.Stat(path)
		savedAtEnable = err == nil
	}}

	expectSystemctl(cmd, "daemon-reload")
	expectSystemctl(cmd, "enable", "--now", "runwisp.service")
	expectServiceRun(cmd, "ActiveState=active\n")
	out := &bytes.Buffer{}
	require.NoError(t, inst.Install(context.Background(), opts, out))
	assert.True(t, savedAtEnable, "the password is on disk before the unit first starts")
	assert.Zero(t, cmd.Remaining(), "no restart: every scripted call consumed, nothing else made")
	for _, c := range cmd.Log() {
		assert.NotContains(t, c.Args, "restart")
	}

	info, err := fs.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "secret must be 0600, not world-readable")
	body, err := fs.ReadFile(path)
	require.NoError(t, err)
	lines := strings.Split(string(body), "\n")
	assert.Equal(t, ManagedMarker, lines[0], "ownership detection reads the first line")
	assert.Equal(t, "# To rotate, change RUNWISP_PASSWORD below and run: sudo systemctl restart runwisp", lines[1])
	assert.Contains(t, string(body), `Environment="RUNWISP_PASSWORD=%%h%%%%pw"`,
		"systemd '%' specifiers must be doubled like systemdEscape does for every other value")
	pw, ok := DropInValue(body, "RUNWISP_PASSWORD")
	assert.True(t, ok)
	assert.Equal(t, opts.Password, pw, "DropInValue reads back what was written")
	assert.Contains(t, out.String(), "sudo "+binary+" password")

	// A re-install never rotates a saved password.
	require.NoError(t, inst.savePassword(InstallOptions{System: true, Password: "different"}, &bytes.Buffer{}))
	body2, err := fs.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, body, body2, "existing password must be left untouched")
}

// A system unit copied from ~/.local/bin left two binaries: `runwisp` ran the
// user's copy and `upgrade` upgraded it, while the service kept the old one.
func TestLinkUserCopy_ReplacesTheHomeCopyWithALink(t *testing.T) {
	home := t.TempDir()
	src := filepath.Join(home, ".local", "bin", "runwisp")
	require.NoError(t, os.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, os.WriteFile(src, []byte("bin"), 0o755))
	dst := filepath.Join(t.TempDir(), "runwisp")
	require.NoError(t, os.WriteFile(dst, []byte("bin"), 0o755))
	owner := sudoOwner{Home: home, UID: os.Getuid(), GID: os.Getgid()}

	linked, err := linkUserCopy(src, dst, owner)
	require.NoError(t, err)
	assert.True(t, linked)
	target, err := os.Readlink(src)
	require.NoError(t, err)
	assert.Equal(t, dst, target)

	linked, err = linkUserCopy(src, dst, owner)
	require.NoError(t, err)
	assert.False(t, linked, "already a link")

	other := filepath.Join(t.TempDir(), "runwisp")
	require.NoError(t, os.WriteFile(other, []byte("bin"), 0o755))
	linked, err = linkUserCopy(other, dst, owner)
	require.NoError(t, err)
	assert.False(t, linked, "a binary outside the sudo user's home is left alone")
}

// People link /usr/local/bin/runwisp to their own copy so that sudo finds it.
// Trusting that link left two links pointing at each other and no binary.
func TestInstallBinary_ReplacesALinkToTheHomeCopy(t *testing.T) {
	src := filepath.Join(t.TempDir(), "runwisp")
	require.NoError(t, os.WriteFile(src, []byte("bin"), 0o755))
	dst := filepath.Join(t.TempDir(), "runwisp")
	require.NoError(t, os.Symlink(src, dst))
	opts := InstallOptions{CopyBinaryFrom: src, Binary: dst}

	require.NoError(t, installBinary(opts, &bytes.Buffer{}))
	info, err := os.Lstat(dst)
	require.NoError(t, err)
	assert.True(t, info.Mode().IsRegular())
	_, err = linkUserCopy(src, dst, sudoOwner{Home: filepath.Dir(src), UID: os.Getuid(), GID: os.Getgid()})
	require.NoError(t, err)
	for _, path := range []string{src, dst} {
		body, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, "bin", string(body))
	}
}

// `sudo mv runwisp /usr/local/bin/` leaves the file the user's own, so the copy
// is from the path to itself, and makes it root's.
func TestBinaryCopyNeeded_WhenOthersCanChangeTheTarget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runwisp")
	require.NoError(t, os.WriteFile(path, []byte("bin"), 0o755))
	opts := InstallOptions{CopyBinaryFrom: path, Binary: path}
	assert.False(t, binaryCopyNeeded(opts))

	require.NoError(t, os.Chmod(path, 0o775))
	assert.True(t, binaryCopyNeeded(opts))
	require.NoError(t, installBinary(opts, &bytes.Buffer{}))
	assert.False(t, binaryCopyNeeded(opts))
}

// TestSystemdWriteEnvDropIn_WritesRefreshesAndRemoves is the #251 regression at
// the installer layer: unlike the password drop-in, the env drop-in must
// refresh on every install so a changed or removed RUNWISP_* value actually
// takes effect, and it must go away entirely once nothing is captured.
func TestSystemdWriteEnvDropIn_WritesRefreshesAndRemoves(t *testing.T) {
	inst, fakeFS, cmd, _, binary := newFakeInstaller(t, false)
	opts := defaultInstallOpts(binary)
	opts.System = true
	path := "/etc/systemd/system/runwisp.service.d/" + EnvDropInName

	// First write: sorted Environment lines, 0600 (this drop-in can carry a
	// secret like RUNWISP_PASSWORD), daemon-reload fired.
	cmd.Expect("sudo", []string{"systemctl", "daemon-reload"}, nil, nil, nil)
	got, change, err := inst.WriteEnvDropIn(context.Background(), opts, EnvDropInName,
		map[string]string{"RUNWISP_LOG_LEVEL": "debug", "RUNWISP_AUTH": "off"})
	require.NoError(t, err)
	assert.Equal(t, DropInWritten, change)
	assert.Equal(t, path, got)

	info, err := fakeFS.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "env drop-in must be 0600 — it can carry a secret")
	body, err := fakeFS.ReadFile(path)
	require.NoError(t, err)
	assert.Regexp(t, `(?s)Environment="RUNWISP_AUTH=off".*Environment="RUNWISP_LOG_LEVEL=debug"`,
		string(body), "sorted by key for deterministic output")
	assert.Contains(t, string(body), ManagedMarker)
	assert.Zero(t, cmd.Remaining())

	// Re-running with identical vars is a no-op: no write, no daemon-reload —
	// so a caller knows no restart is needed either.
	_, change, err = inst.WriteEnvDropIn(context.Background(), opts, EnvDropInName,
		map[string]string{"RUNWISP_LOG_LEVEL": "debug", "RUNWISP_AUTH": "off"})
	require.NoError(t, err)
	assert.Equal(t, DropInUnchanged, change, "identical content must not rewrite or reload")
	assert.Zero(t, cmd.Remaining())

	// A changed value refreshes the file (unlike the password drop-in, which
	// never rotates) and reloads again.
	cmd.Expect("sudo", []string{"systemctl", "daemon-reload"}, nil, nil, nil)
	_, change, err = inst.WriteEnvDropIn(context.Background(), opts, EnvDropInName,
		map[string]string{"RUNWISP_AUTH": "on"})
	require.NoError(t, err)
	assert.Equal(t, DropInWritten, change)
	body2, err := fakeFS.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(body2), `Environment="RUNWISP_AUTH=on"`)
	assert.NotContains(t, string(body2), "RUNWISP_LOG_LEVEL", "a var dropped from vars must not linger from the previous write")
	assert.Zero(t, cmd.Remaining())

	// Empty vars removes the file and reloads.
	cmd.Expect("sudo", []string{"systemctl", "daemon-reload"}, nil, nil, nil)
	_, change, err = inst.WriteEnvDropIn(context.Background(), opts, EnvDropInName, nil)
	require.NoError(t, err)
	assert.Equal(t, DropInRemoved, change)
	_, err = fakeFS.Stat(path)
	assert.ErrorIs(t, err, fs.ErrNotExist)
	assert.Zero(t, cmd.Remaining())

	// Empty vars with nothing on disk is a true no-op — no remove attempt, no reload.
	_, change, err = inst.WriteEnvDropIn(context.Background(), opts, EnvDropInName, nil)
	require.NoError(t, err)
	assert.Equal(t, DropInUnchanged, change)
	assert.Zero(t, cmd.Remaining())
}

// A control character in a captured value could otherwise break out of its
// Environment="..." line and inject a new [Service] directive into a
// root-owned drop-in — the same injection this package already guards
// against in the unit template itself.
func TestSystemdWriteEnvDropIn_RejectsControlCharacterInValue(t *testing.T) {
	inst, _, _, _, binary := newFakeInstaller(t, false)
	opts := defaultInstallOpts(binary)
	opts.System = true

	_, _, err := inst.WriteEnvDropIn(context.Background(), opts, EnvDropInName,
		map[string]string{"RUNWISP_AUTH": "off\n[Service]\nExecStart=evil"})
	require.Error(t, err)
}

// A system unit pointed at a user-owned binary hands that user root. With
// CopyBinaryFrom the plan says so first, and the copy lands before the unit is
// written, so ExecStart never names a file that isn't there yet.
func TestSystemdInstall_CopiesTheBinaryBeforeWritingTheUnit(t *testing.T) {
	inst, fs, cmd, _, src := newFakeInstaller(t, false)
	inst.deps.Euid = 0
	opts := systemInstallOpts(filepath.Join(t.TempDir(), "bin", "runwisp"))
	opts.CopyBinaryFrom = src
	opts.PreConfirmed = true
	require.NoError(t, fs.WriteFile(opts.Config, []byte("[scheduler]\n"), 0644))

	plan, err := inst.ComputePlan(context.Background(), opts)
	require.NoError(t, err)
	require.NotEmpty(t, plan.Steps)
	assert.Contains(t, plan.Steps[0].Description, src+" → "+opts.Binary)

	expectSystemctl(cmd, "daemon-reload")
	expectSystemctl(cmd, "enable", "--now", "runwisp.service")
	cmd.Expect("systemctl", []string{"is-active", "runwisp.service"}, []byte("active\n"), nil, nil)
	out := &bytes.Buffer{}
	require.NoError(t, inst.Install(context.Background(), opts, out))

	copied, err := os.ReadFile(opts.Binary)
	require.NoError(t, err)
	assert.Equal(t, "fake-binary-content", string(copied))
	info, err := os.Stat(opts.Binary)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), info.Mode().Perm())
	assert.Contains(t, out.String(), "Copied "+src)

	assert.False(t, binaryCopyNeeded(opts), "the same bytes are in place: a re-run copies nothing")
	require.NoError(t, os.WriteFile(src, []byte("a newer build"), 0o755))
	assert.True(t, binaryCopyNeeded(opts))
}

// The unit's settings are the same, but a reinstall from another build has to
// put that build in place.
func TestSystemdComputePlan_AnotherBinaryIsAnUpdate(t *testing.T) {
	inst, fs, _, _, src := newFakeInstaller(t, false)
	opts := systemInstallOpts(filepath.Join(t.TempDir(), "runwisp"))
	opts.CopyBinaryFrom = src
	body, err := inst.renderUnit(opts)
	require.NoError(t, err)
	require.NoError(t, fs.WriteFile(inst.unitPath(true), body, 0o644))
	require.NoError(t, copyBinary(src, opts.Binary))

	plan, err := inst.ComputePlan(t.Context(), opts)
	require.NoError(t, err)
	require.Equal(t, PlanNoop, plan.Kind)

	require.NoError(t, os.WriteFile(src, []byte("a newer build"), 0o755))
	plan, err = inst.ComputePlan(t.Context(), opts)
	require.NoError(t, err)
	assert.Equal(t, PlanUpdate, plan.Kind)
	assert.Contains(t, stepDescriptions(plan.Steps), "Copy the binary")
}
