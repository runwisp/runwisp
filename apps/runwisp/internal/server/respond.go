// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"context"
	"errors"

	"log/slog"

	"github.com/danielgtaylor/huma/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
)

// mapDomainError is the one place an error becomes an HTTP status. An unknown one
// is a 500 with fallback500 as its message.
//
// When the client goes away mid-query, SQLite is interrupted and returns a driver
// error. ctx tells us that wasn't our fault: it is a 408 and isn't logged.
func mapDomainError(ctx context.Context, err error, fallback500 string) huma.StatusError {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return huma.Error408RequestTimeout("Request cancelled")
	}
	switch {
	case errors.Is(err, ErrTaskNotFound),
		errors.Is(err, ErrRunNotFound),
		errors.Is(err, runtime.ErrTaskNotFound),
		errors.Is(err, runtime.ErrNoChat),
		errors.Is(err, storage.ErrNotFound):
		return huma.Error404NotFound(err.Error())
	case errors.Is(err, ErrManualTriggerDisabled):
		return huma.Error403Forbidden(err.Error())
	case errors.Is(err, ErrServiceNotRunnable),
		errors.Is(err, ErrCannotDeleteActiveRun),
		errors.Is(err, ErrRestartDidNotDrain),
		errors.Is(err, ErrStopDidNotDrain),
		errors.Is(err, ErrSchedulingInactive),
		errors.Is(err, runtime.ErrServiceStopped),
		errors.Is(err, runtime.ErrNotPausable),
		errors.Is(err, runtime.ErrChatBusy),
		errors.Is(err, runtime.ErrOverlapSkipped),
		errors.Is(err, runtime.ErrQueueFull):
		return huma.Error409Conflict(err.Error())
	case errors.Is(err, ErrNotRunning),
		errors.Is(err, ErrInvalidSelector),
		errors.Is(err, ErrInvalidParams),
		errors.Is(err, ErrWaitUnsupported):
		return huma.Error400BadRequest(err.Error())
	case errors.Is(err, runtime.ErrShuttingDown):
		return huma.Error503ServiceUnavailable(err.Error())
	default:
		if fallback500 == "" {
			fallback500 = "Internal server error"
		}
		// The message is generic, so the real error only survives in the log.
		slog.Error(fallback500, "err", err)
		return huma.Error500InternalServerError(fallback500)
	}
}
