// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"context"

	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
)

// command carries out one station command. An async one gets its own goroutine
// so it never holds up the frames behind it. The others run in arrival order on
// the read loop, which keeps state changes ordered.
type command struct {
	async bool
	run   func(ctx context.Context, s *session, env protocol.Envelope) (any, error)
}

// handle builds a command whose data decodes into T; malformed data is refused
// as invalid before fn runs.
func handle[T any](async bool, fn func(s *session, ctx context.Context, id string, req T) (any, error)) command {
	return command{async: async, run: func(ctx context.Context, s *session, env protocol.Envelope) (any, error) {
		req, err := decodeData[T](env)
		if err != nil {
			return nil, err
		}
		return fn(s, ctx, env.ID, req)
	}}
}

var commands = map[string]command{
	typeExecDispatch: handle(false, func(s *session, ctx context.Context, _ string, d protocol.ExecutionDispatch) (any, error) {
		return nil, s.client.handler.HandleExecutionDispatch(ctx, d)
	}),
	typeExecStop: handle(false, func(s *session, ctx context.Context, _ string, stop protocol.ExecutionStop) (any, error) {
		return nil, s.client.handler.HandleExecutionStop(ctx, stop)
	}),
	typeServiceApply: handle(false, func(s *session, _ context.Context, _ string, svc protocol.ServiceApply) (any, error) {
		defer s.rescanServices()
		return nil, s.client.handler.HandleServiceApply(svc)
	}),
	typeServiceControl: handle(false, func(s *session, _ context.Context, _ string, ctl protocol.ServiceControl) (any, error) {
		return nil, s.client.handler.HandleServiceControl(ctl)
	}),
	typeServiceRemove: handle(false, func(s *session, _ context.Context, _ string, rm protocol.ServiceRemove) (any, error) {
		defer s.rescanServices()
		return nil, s.client.handler.HandleServiceRemove(rm)
	}),
	typeLogSubscribe:   handle(true, (*session).streamLog),
	typeLogSearch:      handle(true, (*session).searchLogs),
	typeUsageSubscribe: handle(true, (*session).streamUsage),
	typeUsageRefresh: {async: true, run: func(ctx context.Context, s *session, _ protocol.Envelope) (any, error) {
		return nil, s.refreshUsage(ctx)
	}},
	typeAgentRestart: {run: func(_ context.Context, s *session, _ protocol.Envelope) (any, error) {
		return s.client.restart()
	}},
	typeAgentUpgrade: handle(true, func(s *session, ctx context.Context, _ string, u protocol.AgentUpgrade) (any, error) {
		return s.client.upgrade(ctx, u.Version)
	}),
}
