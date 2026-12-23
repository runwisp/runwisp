// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- mapDomainError ---

func TestMapDomainError_NilReturnsNil(t *testing.T) {
	result := mapDomainError(context.Background(), nil, "fallback")
	assert.Nil(t, result)
}

func TestMapDomainError_ErrTaskNotFound_Returns404(t *testing.T) {
	result := mapDomainError(context.Background(), ErrTaskNotFound, "fallback")
	require.NotNil(t, result)
	assert.Equal(t, http.StatusNotFound, result.GetStatus())
}

func TestMapDomainError_ErrRunNotFound_Returns404(t *testing.T) {
	result := mapDomainError(context.Background(), ErrRunNotFound, "fallback")
	require.NotNil(t, result)
	assert.Equal(t, http.StatusNotFound, result.GetStatus())
}

func TestMapDomainError_StorageErrNotFound_Returns404(t *testing.T) {
	result := mapDomainError(context.Background(), storage.ErrNotFound, "fallback")
	require.NotNil(t, result)
	assert.Equal(t, http.StatusNotFound, result.GetStatus())
}

func TestMapDomainError_WrappedErrTaskNotFound_Returns404(t *testing.T) {
	wrapped := fmt.Errorf("context: %w", ErrTaskNotFound)
	result := mapDomainError(context.Background(), wrapped, "fallback")
	require.NotNil(t, result)
	assert.Equal(t, http.StatusNotFound, result.GetStatus())
}

func TestMapDomainError_ErrManualTriggerDisabled_Returns403(t *testing.T) {
	result := mapDomainError(context.Background(), ErrManualTriggerDisabled, "fallback")
	require.NotNil(t, result)
	assert.Equal(t, http.StatusForbidden, result.GetStatus())
}

func TestMapDomainError_ErrServiceNotRunnable_Returns409(t *testing.T) {
	result := mapDomainError(context.Background(), ErrServiceNotRunnable, "fallback")
	require.NotNil(t, result)
	assert.Equal(t, http.StatusConflict, result.GetStatus())
}

func TestMapDomainError_ErrCannotDeleteActiveRun_Returns409(t *testing.T) {
	result := mapDomainError(context.Background(), ErrCannotDeleteActiveRun, "fallback")
	require.NotNil(t, result)
	assert.Equal(t, http.StatusConflict, result.GetStatus())
}

func TestMapDomainError_ErrRestartDidNotDrain_Returns409(t *testing.T) {
	result := mapDomainError(context.Background(), ErrRestartDidNotDrain, "fallback")
	require.NotNil(t, result)
	assert.Equal(t, http.StatusConflict, result.GetStatus())
}

// "Run now" on a running on_overlap = "skip" task, or one whose queue is full,
// is the caller racing a busy task, not a server fault: 409 with the reason.
func TestMapDomainError_OverlapRejections_Return409(t *testing.T) {
	for _, err := range []error{
		fmt.Errorf("wrapped: %w", runtime.ErrOverlapSkipped),
		fmt.Errorf("wrapped: %w", runtime.ErrQueueFull),
	} {
		result := mapDomainError(context.Background(), err, "fallback")
		require.NotNil(t, result)
		assert.Equal(t, http.StatusConflict, result.GetStatus(), err.Error())
		assert.Equal(t, err.Error(), result.Error())
	}
}

// A request racing a reload, a stop or the daemon's own shutdown is not a
// server fault either.
func TestMapDomainError_RuntimeRejections(t *testing.T) {
	for err, want := range map[error]int{
		runtime.ErrTaskNotFound:   http.StatusNotFound,
		runtime.ErrServiceStopped: http.StatusConflict,
		runtime.ErrShuttingDown:   http.StatusServiceUnavailable,
	} {
		result := mapDomainError(context.Background(), fmt.Errorf("wrapped: %w", err), "fallback")
		require.NotNil(t, result)
		assert.Equal(t, want, result.GetStatus(), err.Error())
	}
}

func TestMapDomainError_ErrNotRunning_Returns400(t *testing.T) {
	result := mapDomainError(context.Background(), ErrNotRunning, "fallback")
	require.NotNil(t, result)
	assert.Equal(t, http.StatusBadRequest, result.GetStatus())
}

func TestMapDomainError_UnknownError_Returns500WithFallbackMessage(t *testing.T) {
	result := mapDomainError(context.Background(), errors.New("some unexpected failure"), "Failed to trigger run")
	require.NotNil(t, result)
	assert.Equal(t, http.StatusInternalServerError, result.GetStatus())
	assert.Equal(t, "Failed to trigger run", result.Error())
}

func TestMapDomainError_EmptyFallback_Returns500WithDefaultMessage(t *testing.T) {
	result := mapDomainError(context.Background(), errors.New("boom"), "")
	require.NotNil(t, result)
	assert.Equal(t, http.StatusInternalServerError, result.GetStatus())
	assert.Equal(t, "Internal server error", result.Error())
}

// A client that disconnects mid-query interrupts the in-flight SQLite read,
// surfacing as a driver error the switch would otherwise collapse into a 500.
// Because the request context is already cancelled, that's a client
// cancellation — map it to 408, not a manufactured server fault.
func TestMapDomainError_CancelledContext_Returns408(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// "interrupted (9)" is the modernc SQLite interrupt error string — an
	// opaque driver error that is not errors.Is(context.Canceled); the ctx
	// check is what catches it.
	result := mapDomainError(ctx, errors.New("interrupted (9)"), "Failed to get runs")
	require.NotNil(t, result)
	assert.Equal(t, http.StatusRequestTimeout, result.GetStatus())
}
