// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"context"
	"net/http"
	"os"

	"github.com/danielgtaylor/huma/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/version"
)

type InstanceOutput struct {
	Body model.InstanceInfo
}

// humaGetInstance tells a second `runwisp` which daemon holds its port. The route
// is public, since that launcher has no password, so the handler itself refuses
// callers from elsewhere with a 403: the paths must never reach the network.
func (srv *Server) humaGetInstance(ctx context.Context, _ *struct{}) (*InstanceOutput, error) {
	if !isLocalCtx(ctx) {
		return nil, huma.Error403Forbidden("instance endpoint is only available locally (Unix socket or loopback)")
	}
	source := "file"
	if srv.opts.AppConfig {
		source = "app"
	}
	return &InstanceOutput{Body: model.InstanceInfo{
		App:          AppName,
		Version:      version.Version,
		Fingerprint:  srv.stats.GetDaemonInfo().Fingerprint,
		Pid:          os.Getpid(),
		DataDir:      srv.opts.DataDir,
		ConfigPath:   srv.opts.ConfigPath,
		ConfigSource: source,
		SocketPath:   srv.opts.SocketPath,
	}}, nil
}

// registerInstanceRoute stays outside the protected group on purpose (see
// humaGetInstance).
func (srv *Server) registerInstanceRoute() {
	huma.Register(srv.api, huma.Operation{
		OperationID: "getDaemonIdentity",
		Method:      http.MethodGet,
		Path:        "/api/daemon/identity",
		Summary:     "Get local daemon identity (loopback/socket only)",
		Description: "Returns the path of the config file (runwisp.toml) and the running daemon's datadir, socket path, pid, version and fingerprint. " +
			"Used by a second `runwisp` that hit a port conflict to discover and offer to connect to or stop this daemon. " +
			"Always 403 over non-loopback TCP — the paths are local-only.",
		Tags: []string{"System"},
	}, srv.humaGetInstance)
}
