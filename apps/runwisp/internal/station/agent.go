// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"context"
	"errors"
	"log/slog"
	"os"
	goruntime "runtime"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/update"
	"golang.org/x/mod/semver"
)

// Feature names this daemon advertises in hello. Everything else in the
// protocol is baseline.
const (
	featureAgentRestart = "agent.restart"
	featureAgentUpgrade = "agent.upgrade"
	featureExecSecrets  = "exec.secrets"
	featureUsageSeries  = "usage.series"
	featureUsageReport  = "usage.report"
)

var execTypes = map[string]string{
	"shell":     "exec.shell",
	"container": "exec.container",
	"compose":   "exec.compose",
	"http":      "exec.http",
	"config":    "exec.config",
}

func featureForExecType(execType string) (name string, known bool) {
	name, known = execTypes[execType]
	return name, known
}

func (client *Client) features() map[string]*protocol.FeatureStatus {
	out := make(map[string]*protocol.FeatureStatus, len(execTypes)+5)
	avail := client.handler.liveAvailability()
	for execType, name := range execTypes {
		out[name] = backendFeature(avail.ForType(execType))
	}
	out[featureAgentRestart] = featureStatus(client.restartBlocker())
	out[featureAgentUpgrade] = featureStatus(client.upgradeBlocker())
	out[featureExecSecrets] = featureStatus(nil)
	if client.deps.UsageChunks != nil {
		out[featureUsageSeries] = featureStatus(nil)
	}
	if client.deps.UsageHistory != nil {
		out[featureUsageReport] = featureStatus(nil)
	}
	return out
}

// DisabledError is a feature the operator turned off in the daemon's
// config, as opposed to one this host can't provide.
type DisabledError struct{ Reason string }

func (e DisabledError) Error() string { return e.Reason }

func featureStatus(blocker error) *protocol.FeatureStatus {
	switch {
	case blocker == nil:
		return &protocol.FeatureStatus{State: protocol.FeatureStateAvailable}
	case errors.As(blocker, new(DisabledError)):
		return &protocol.FeatureStatus{State: protocol.FeatureStateDisabled, Reason: blocker.Error()}
	default:
		return &protocol.FeatureStatus{State: protocol.FeatureStateUnavailable, Reason: blocker.Error()}
	}
}

func backendFeature(s executor.BackendStatus) *protocol.FeatureStatus {
	switch {
	case s.Available:
		return &protocol.FeatureStatus{State: protocol.FeatureStateAvailable}
	case s.Policy:
		return &protocol.FeatureStatus{State: protocol.FeatureStateDisabled, Reason: s.Reason}
	default:
		return &protocol.FeatureStatus{State: protocol.FeatureStateUnavailable, Reason: s.Reason}
	}
}

// missingFeatures refuses a command that needs features this daemon lacks:
// forbidden when the operator disabled every one of them, else unsupported.
func (client *Client) missingFeatures(requires []string) error {
	have := client.features()
	var missing []string
	code := protocol.ErrorCodeForbidden
	for _, name := range requires {
		switch status, ok := have[name]; {
		case !ok:
			missing = append(missing, name+" (not supported by this daemon)")
			code = protocol.ErrorCodeUnsupported
		case status.State != protocol.FeatureStateAvailable:
			missing = append(missing, name+" ("+status.Reason+")")
			if status.State != protocol.FeatureStateDisabled {
				code = protocol.ErrorCodeUnsupported
			}
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return newError(code, "missing required features: %s", strings.Join(missing, ", "))
}

func blockedError(blocker error) error {
	if errors.As(blocker, new(DisabledError)) {
		return newError(protocol.ErrorCodeForbidden, "%s", blocker.Error())
	}
	return newError(protocol.ErrorCodeUnsupported, "%s", blocker.Error())
}

func (client *Client) agentInfo() *protocol.AgentInfo {
	host, _ := os.Hostname()
	info := &protocol.AgentInfo{
		Version: client.config.AgentVersion,
		Os:      goruntime.GOOS,
		Arch:    goruntime.GOARCH,
		Host:    host,
	}
	if client.deps.InstanceName != nil {
		info.Name = client.deps.InstanceName()
	}
	return info
}

var (
	errRestartUnsupported = errors.New("this daemon can't restart itself")
	errUpgradeUnsupported = errors.New("this daemon can't upgrade itself")
)

func (client *Client) restartBlocker() error {
	if client.deps.RequestRestart == nil {
		return errRestartUnsupported
	}
	if client.deps.CanRestart != nil {
		return client.deps.CanRestart()
	}
	return nil
}

func (client *Client) upgradeBlocker() error {
	if client.deps.Upgrade == nil || client.deps.CanUpgrade == nil {
		return errUpgradeUnsupported
	}
	return client.deps.CanUpgrade()
}

// restart answers agent:restart: the result goes out first, then the daemon
// restarts. Refused unless a service manager will bring the daemon back.
func (client *Client) restart() (any, error) {
	if err := client.restartBlocker(); err != nil {
		return nil, blockedError(err)
	}
	slog.Info("restarting on station request")
	return followUp{then: func() {
		if err := client.deps.RequestRestart(); err != nil {
			slog.Error("station-requested restart failed", "err", err)
		}
	}}, nil
}

// upgrade answers agent:upgrade. It installs only from the daemon's own release
// source, answers, then restarts onto the new version. One runs at a time.
func (client *Client) upgrade(ctx context.Context, version string) (any, error) {
	tag := "v" + strings.TrimPrefix(strings.TrimSpace(version), "v")
	// IsRelease only checks the core version; the whole tag must be semver
	// because it is spliced into the download URL path.
	if !update.IsRelease(version) || !semver.IsValid(tag) {
		return nil, newError(protocol.ErrorCodeInvalid, "version %q is not a release tag", version)
	}
	if err := client.upgradeBlocker(); err != nil {
		return nil, blockedError(err)
	}
	if !client.upgradeMu.TryLock() {
		return nil, newError(protocol.ErrorCodeBusy, "an upgrade is already running")
	}
	defer client.upgradeMu.Unlock()
	slog.Info("upgrading on station request", "version", tag)
	restart, err := client.deps.Upgrade(ctx, tag)
	if err != nil {
		return nil, &StationError{Code: protocol.ErrorCodeInternal, Message: "upgrade failed", Retryable: true, Err: err}
	}
	return followUp{then: restart}, nil
}
