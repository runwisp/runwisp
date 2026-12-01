// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"errors"
	"fmt"

	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime"
)

// StationError is a command failure the station gets back as the result's
// error: Code and Retryable go on the wire as they are.
type StationError struct {
	Code      protocol.ErrorCode
	Message   string
	Retryable bool
	Err       error
}

func (e *StationError) Error() string {
	if e.Err == nil {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	return fmt.Sprintf("%s: %s: %v", e.Code, e.Message, e.Err)
}

func (e *StationError) Unwrap() error {
	return e.Err
}

// newError builds a StationError. The transient codes (internal, busy,
// unavailable) are retryable by default; a caller that knows better sets
// Retryable itself.
func newError(code protocol.ErrorCode, format string, args ...any) *StationError {
	retryable := code == protocol.ErrorCodeInternal || code == protocol.ErrorCodeBusy || code == protocol.ErrorCodeUnavailable
	return &StationError{Code: code, Message: fmt.Sprintf(format, args...), Retryable: retryable}
}

// managerError maps a task manager refusal onto the code the protocol
// documents for it: shutting down is transient (unavailable), a task a reload
// dropped since the command was checked is not_found, a non-service conflict,
// bad params invalid. Anything else is internal.
func managerError(err error) *StationError {
	code := protocol.ErrorCodeInternal
	switch {
	case errors.Is(err, runtime.ErrShuttingDown):
		code = protocol.ErrorCodeUnavailable
	case errors.Is(err, runtime.ErrTaskNotFound):
		code = protocol.ErrorCodeNotFound
	case errors.Is(err, runtime.ErrTaskNotService):
		code = protocol.ErrorCodeConflict
	case errors.Is(err, runtime.ErrInvalidParams):
		code = protocol.ErrorCodeInvalid
	}
	return newError(code, "%s", err.Error())
}

// errorInfo turns a handler error into the result's error. An error that
// isn't a StationError is an internal, retryable failure.
func errorInfo(err error) *protocol.ErrorInfo {
	if se, ok := errors.AsType[*StationError](err); ok {
		msg := se.Message
		if se.Err != nil {
			msg = fmt.Sprintf("%s: %v", se.Message, se.Err)
		}
		return &protocol.ErrorInfo{Code: se.Code, Message: msg, Retryable: se.Retryable}
	}
	return &protocol.ErrorInfo{Code: protocol.ErrorCodeInternal, Message: err.Error(), Retryable: true}
}
