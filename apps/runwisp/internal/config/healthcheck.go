// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"cmp"
	"fmt"
	"iter"
	"strings"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// Built-ins where a task's own would be wrong for a probe: without a schedule it
// never runs, without a timeout it can hang unnoticed, and without retries one
// blip restarts the service.
const (
	DefaultHealthCheckCron          = "@every 10s"
	DefaultHealthCheckTimeout       = 5 * time.Second
	DefaultHealthCheckRetryAttempts = 2
)

// healthCheckSuffix names a service's probe task in errors ("api.health_check").
const healthCheckSuffix = ".health_check"

// units yields every task, service and health_check probe, paired with the name
// of the entry that declared it, whose file anchors its relative paths. Load
// steps that touch per-unit files must iterate this rather than cfg.Tasks, or
// they miss the probes.
func (c *Config) units() iter.Seq2[string, *model.Task] {
	return func(yield func(string, *model.Task) bool) {
		for i := range c.Tasks {
			task := &c.Tasks[i]
			if !yield(task.Name, task) {
				return
			}
			if task.HealthCheck != nil && !yield(task.Name, task.HealthCheck) {
				return
			}
		}
	}
}

// applyHealthCheckDefaults resolves a probe after its service: the normal task
// defaults, the service's env beneath its own (host probes only), the probe
// built-ins, and no graceful stop, so a probe past its timeout is killed
// outright.
func applyHealthCheckDefaults(svc *model.Task, d Defaults) {
	probe := svc.HealthCheck
	if probe == nil {
		return
	}
	// The service's env already carries [defaults], so merge it first or the
	// [defaults] merge below would override it.
	if probe.Compose == nil {
		probe.Env = mergeEnv(svc.Env, probe.Env)
		probe.Secrets = mergeEnv(svc.Secrets, probe.Secrets)
	}
	applyTaskDefaults(probe)
	applyInheritedDefaults(probe, d)
	// The probe's timezone stays unset: the health watcher reads the daemon zone
	// live, so changing it on reload doesn't recycle the service.
	probe.Cron = cmp.Or(probe.Cron, DefaultHealthCheckCron)
	if probe.Timeout == nil {
		probe.Timeout = new(DefaultHealthCheckTimeout)
	}
	probe.GracefulStop = new(time.Duration(0))
}

// validateHealthCheck runs the checks every unit gets, plus the probe's own.
func validateHealthCheck(svc *model.Task) error {
	probe := svc.HealthCheck
	if probe == nil {
		return nil
	}
	if strings.TrimSpace(probe.Run) == "" {
		return fmt.Errorf("health_check for service %s: run is required", svc.Name)
	}
	if probe.TimeoutValue() <= 0 {
		return fmt.Errorf("invalid timeout for health_check of service %s: must be a positive duration; a probe with no timeout could hang forever unnoticed", svc.Name)
	}
	// healthy_after is the deadline for the first pass; at zero every instance
	// would be killed before its first probe.
	if model.OrDefault(svc.HealthyAfter, DefaultHealthyAfter) <= 0 {
		return fmt.Errorf("invalid healthy_after for service %s: with a health_check it is the deadline for the first passing check and must be a positive duration", svc.Name)
	}
	return validateUnit(probe)
}
