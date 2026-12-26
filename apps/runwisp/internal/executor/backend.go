// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"context"
	"errors"
	"io"
	"syscall"

	"github.com/runwisp/runwisp/apps/runwisp/internal/limits"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// Backend runs one execution type. Start returns a Process whose streams the
// executor drains and whose Wait reports the exit code.
type Backend interface {
	Start(ctx context.Context, task *model.Task, run *model.Run, def model.ExecutionDef) (*Process, error)
}

// ErrNoApp from Start means no app was there to run an sdk unit. A task's run then
// ends as skipped: nothing of it ran, so it didn't fail.
var ErrNoApp = errors.New("no app is connected")

type Process struct {
	Stdout io.ReadCloser // main output stream
	Stderr io.ReadCloser // error stream (nil when not applicable)
	// Output, when set, replaces Stdout and Stderr: called once, it copies both
	// streams into the writers in the order the process wrote them. Two readers
	// over one container attach stream would let their lines race.
	Output  func(stdout, stderr io.Writer) error
	Wait    func() (exitCode int, err error)
	Cleanup func() // optional: clean up temp resources after Wait
	// ExitHint, when set, is called after a non-zero exit RunWisp didn't cause and
	// may return a system log line explaining it.
	ExitHint func() string
	// Notice, when set, is a system log line written once the process started,
	// saying the backend did something unusual (compose attached to a container).
	Notice string
	// Notices, when set, carries system log lines mid-run. The backend must close
	// it before Stdout and Stderr reach EOF.
	Notices <-chan string
	// EndReason, when set, is called after Wait and may return why the backend
	// itself ended the run. "" leaves it to the exit code. A timeout, stop or
	// policy kill outranks it.
	EndReason func() model.EndReason
	// SkipReason, when set, may say why the app skipped the run.
	SkipReason func() string
	// ForceKill, when set, SIGKILLs the process (and its group) at once, without
	// graceful_stop. The shutdown coordinator uses it to bound shutdown time.
	ForceKill func()
	// Pid is the leader of the process group procstat samples; Rusage is the
	// kernel's accounting once Wait returned. Only set when the workload is that
	// process tree (shell).
	Pid int
	// Limits are the run's max_memory and max_cpus, nil without any.
	Limits *limits.Run
	Rusage func() *syscall.Rusage
}
