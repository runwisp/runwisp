// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package autostart wires the daemon into the host's init system: systemd on
// Linux and WSL, launchd on macOS. Build tags pick the installer; everything
// OS-neutral (plans, path resolution, prompts) is shared.
package autostart

import (
	"context"
	"errors"
	"io"
	"os"
	"time"
)

// ManagedMarker is the first line of every generated unit/plist. A file
// without it was hand-written, and the installer must not overwrite it.
const ManagedMarker = "# Managed by runwisp service install — DO NOT EDIT"

// PlanKind is what an install or uninstall would do given what is on disk.
type PlanKind int

const (
	// PlanNoop means the installed unit already matches.
	PlanNoop PlanKind = iota
	PlanInstall
	// PlanUpdate means a managed unit exists but its content differs.
	PlanUpdate
	// PlanConflict means a unit exists without the managed marker, so
	// overwriting it needs `--force`.
	PlanConflict
	PlanUninstall
)

func (k PlanKind) String() string {
	switch k {
	case PlanNoop:
		return "noop"
	case PlanInstall:
		return "install"
	case PlanUpdate:
		return "update"
	case PlanConflict:
		return "conflict"
	case PlanUninstall:
		return "uninstall"
	default:
		return "unknown"
	}
}

// Step is one entry in the confirmation banner. Description is rendered
// verbatim.
type Step struct {
	Description string
}

// Plan is everything the operator needs to see before approving an install
// or uninstall.
type Plan struct {
	Kind   PlanKind
	Reason string
	Steps  []Step

	Binary  string
	Config  string
	DataDir string
	Port    int
	Host    string

	UnitPath string

	// UnitContent is empty on PlanConflict.
	UnitContent string

	// Diff is the unified diff of existing → new content on PlanUpdate.
	Diff string

	// LingerOn is the current loginctl linger state (Linux only).
	LingerOn bool

	// CronUnit is the systemd cron unit this plan will mask, or has a marker
	// for having masked. Empty means no take-over is in play, including an
	// uninstall that found no marker proving RunWisp did the masking.
	CronUnit string

	// CronFailsafe is the rendered unit that hands the jobs back to CronUnit
	// when RunWisp keeps failing. Empty when there is no cron to hand back to.
	CronFailsafe string

	// cronPrior is the state to restore CronUnit to when the take-over is undone
	// (a cronPrior* value per unit; empty for a unit file that predates the marker).
	cronPrior string
}

type InstallOptions struct {
	Binary string
	// CopyBinaryFrom, when set, is copied to Binary before the unit is
	// written. A root service must not run a file a normal user can replace.
	CopyBinaryFrom string
	Config         string
	DataDir        string
	Port           int
	Host           string
	// System requests a system-wide unit (Linux only).
	System bool
	// StopTimeout is how long the service manager waits for the daemon to
	// exit before it SIGKILLs it: the daemon's whole shutdown budget.
	StopTimeout time.Duration
	// Station runs `runwisp station --no-tui` rather than `runwisp daemon`.
	// It needs a drop-in for the station token, so launchd refuses it.
	Station bool
	// Force overrides PlanConflict on install.
	Force bool
	// TakeOverCron also stops and masks the system cron unit once RunWisp is
	// confirmed running (Linux system-wide installs only). internal/cutover
	// decides whether the preconditions hold.
	TakeOverCron bool

	// Password, when set, is saved to a 0600 drop-in before the unit first
	// starts. An already saved password is kept, never rotated. launchd has
	// no drop-ins and ignores it.
	Password string

	// Env, when set, is saved to the env drop-in before a new unit first
	// starts: a station daemon exits without its token. Later changes go
	// through WriteEnvDropIn, whose caller restarts the daemon.
	Env map[string]string

	// PreConfirmed says the caller already showed the full plan and took the
	// operator's consent, so Install skips its own banner and prompt.
	PreConfirmed bool

	// Ready reports whether the daemon systemd runs as mainPID answers, so Install
	// can tell a working start from a process about to crash. Nil settles for an
	// active unit. launchd ignores it.
	Ready func(ctx context.Context, mainPID int) bool

	// maskedCronUnit is unexported so a marker only ever comes from
	// ComputePlan's discovery or an existing unit, never from a caller.
	maskedCronUnit string
	// cronPriorState is the state maskedCronUnit was in before RunWisp first
	// masked it.
	cronPriorState string
}

type UninstallOptions struct {
	// Purge also removes the data dir. Uninstall asks for the literal-word
	// confirmation itself.
	Purge bool
	// DataDir is what Purge removes.
	DataDir string
	// Force overrides PlanConflict on uninstall (hand-edited unit).
	Force bool
	// System must match the install: it picks the unit path and the systemctl
	// manager. A mismatch finds nothing and reports "Nothing to uninstall"
	// while the real unit keeps running.
	System bool
}

// Status answers `service status`.
type Status struct {
	OS string // "linux", "darwin", …

	UnitPath    string
	UnitExists  bool
	UnitManaged bool

	Installed bool // unit present and managed
	Autostart bool // enabled (will start on boot)
	Running   bool // service is currently active

	ExpectedConfigHash string
	UnitConfigHash     string
	ExpectedBinarySHA  string
	BinaryOnDiskSHA    string

	Binary       string
	BinaryExists bool

	DataDir          string
	DataDirWritable  bool
	DataDirLastWrite time.Time

	System bool // a system-wide unit, which has no session to linger
	Linger bool // loginctl linger; false on macOS (N/A)

	LastStart time.Time
	LogsHint  string // e.g. "journalctl --user -u runwisp.service"

	// CronUnit is set when this instance's unit records a cron take-over.
	CronUnit string
	// CronMasked and CronActive are probed live when CronUnit is set.
	// CronActive true means cron came back and jobs may be firing twice.
	CronMasked bool
	CronActive bool
}

type Installer interface {
	Render(opts InstallOptions) ([]byte, error)

	ComputePlan(ctx context.Context, opts InstallOptions) (Plan, error)
	Install(ctx context.Context, opts InstallOptions, out io.Writer) error
	Uninstall(ctx context.Context, opts UninstallOptions, out io.Writer) error
	Status(ctx context.Context, opts InstallOptions) (Status, error)

	// Stop and Restart go through the init system rather than signalling the
	// PID, so the manager's view stays in sync. Stop leaves the unit installed
	// and enabled.
	Stop(ctx context.Context, opts InstallOptions) error
	Restart(ctx context.Context, opts InstallOptions) error

	SupportsPasswordDropIn() bool

	// WriteEnvDropIn makes the 0600 drop-in hold exactly vars; empty vars
	// removes the file. The DropInChange tells a removal from a write because
	// dropping a captured RUNWISP_AUTH=off turns auth back on. A no-op on
	// launchd.
	WriteEnvDropIn(ctx context.Context, opts InstallOptions, name string, vars map[string]string) (path string, change DropInChange, err error)

	// CronStatus reports the host's system cron unit and whether it is running.
	// An empty unit means there is nothing to take over, which is not an error.
	CronStatus(ctx context.Context) (unit string, active bool, err error)
}

// ServiceManagedEnv is set to "1" in the generated unit so a daemon knows the
// init system started it. SIGTERM would only get such a daemon respawned, so
// UIs point at `runwisp stop` instead. A hand-written unit must set it itself.
const ServiceManagedEnv = "RUNWISP_SERVICE_MANAGED"

// DropInChange reports what WriteEnvDropIn did. A removal can silently revert
// a captured setting to its default, so callers must be louder about it.
type DropInChange int

const (
	// DropInUnchanged means nothing was written, so no reload or restart is
	// needed.
	DropInUnchanged DropInChange = iota
	DropInWritten
	DropInRemoved
)

// PasswordDropInName holds the generated RUNWISP_PASSWORD. It is separate from
// the unit so the secret gets 0600 and survives a rewrite of the unit.
const PasswordDropInName = "password.conf"

// EnvDropInName holds the operator's captured RUNWISP_* environment. It must
// sort after PasswordDropInName: systemd's last drop-in wins, so a
// RUNWISP_PASSWORD captured here overrides the generated one.
const EnvDropInName = "runwisp-env.conf"

// RunningUnderServiceManager reports whether an init system launched this
// process. Do not sniff systemd's INVOCATION_ID instead: every descendant of a
// unit inherits it, including a desktop terminal's shell.
func RunningUnderServiceManager() bool {
	return os.Getenv(ServiceManagedEnv) == "1"
}

var ErrConflict = errors.New("autostart: unit file is not managed by runwisp — use --force to overwrite")

// ErrConfigMissing means runwisp.toml does not exist; `service install` never
// creates one.
var ErrConfigMissing = errors.New("autostart: runwisp.toml is missing — run `runwisp` interactively to create one first")

// ErrServiceDidNotStart means a take-over masked cron, saw RunWisp crash on
// start, and put cron back.
var ErrServiceDidNotStart = errors.New("autostart: RunWisp crashed on start, so cron was put back")

// ErrCronTakeoverUnsupported means TakeOverCron was set on an OS without a
// systemd cron unit. macOS's cron is SIP-protected, so it can't be masked.
// internal/cutover blocks this earlier; getting here means a caller bypassed
// the plan.
var ErrCronTakeoverUnsupported = errors.New("autostart: retiring cron is only supported on Linux with systemd — run `runwisp import cron` then remove the crontab yourself (`crontab -r`)")

// ErrStationUnsupported means Station was set on a service manager with no way
// to keep the token out of the world-readable unit (launchd).
var ErrStationUnsupported = errors.New("autostart: station mode needs an environment drop-in to keep the station token out of the unit, which launchd lacks — run `runwisp station` under your own supervisor instead")
