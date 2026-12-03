// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"os/exec"
	"syscall"
	"testing"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEndReason_ExitCodeClassification(t *testing.T) {
	tests := []struct {
		name    string
		result  ExecuteResult
		wantEnd model.EndReason
	}{
		{"zero is success", ExecuteResult{ExitCode: 0}, model.ReasonSuccess},
		{"non-zero is failed", ExecuteResult{ExitCode: 1}, model.ReasonFailed},
		{"other non-zero is failed", ExecuteResult{ExitCode: 2}, model.ReasonFailed},
		{"timeout overrides exit code", ExecuteResult{ExitCode: 2, TimedOut: true}, model.ReasonTimeout},
		{"stopped overrides exit code", ExecuteResult{ExitCode: 2, Stopped: true}, model.ReasonStopped},
		{"policy kill overrides exit code", ExecuteResult{ExitCode: 0, KillReason: model.ReasonLogOverflow}, model.ReasonLogOverflow},
		{"health kill records unhealthy", ExecuteResult{ExitCode: -1, KillReason: model.ReasonUnhealthy}, model.ReasonUnhealthy},
		{"timeout wins over a policy kill", ExecuteResult{ExitCode: -1, TimedOut: true, KillReason: model.ReasonLogOverflow}, model.ReasonTimeout},
		{"output match fails exit zero", ExecuteResult{ExitCode: 0, OutputMatched: true}, model.ReasonFailed},
		{"timeout overrides output match", ExecuteResult{ExitCode: 0, OutputMatched: true, TimedOut: true}, model.ReasonTimeout},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.wantEnd, tt.result.EndReason())
		})
	}
}

// A process a signal killed has no exit code of its own: the result carries
// the signal number, and an exit that wasn't a signal carries none.
func TestClassifyExecuteResult_SignalAndExit(t *testing.T) {
	killed := exec.Command("sh", "-c", "kill -KILL $$").Run()
	require.Error(t, killed)
	res := classifyExecuteResult(t.Context(), "", -1, killed)
	assert.Equal(t, -1, res.ExitCode)
	assert.Equal(t, int(syscall.SIGKILL), res.Signal)

	exited := exec.Command("sh", "-c", "exit 3").Run()
	res = classifyExecuteResult(t.Context(), "", 3, exited)
	assert.Equal(t, 3, res.ExitCode)
	assert.Zero(t, res.Signal)
}
