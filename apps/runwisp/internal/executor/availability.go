// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

type BackendStatus struct {
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	// Policy means the operator's choice (no dispatch opt-in), not a missing
	// backend.
	Policy bool `json:"-"`
}

// Availability is which execution types Station may dispatch. What policy allows
// is fixed at startup, except Config: a reload can add or remove every TOML task.
type Availability struct {
	Shell     BackendStatus `json:"shell"`
	Container BackendStatus `json:"container"`
	HTTP      BackendStatus `json:"http"`
	Config    BackendStatus `json:"config"`
	Compose   BackendStatus `json:"compose"`
}

func (a Availability) ForType(execType string) BackendStatus {
	switch execType {
	case "shell":
		return a.Shell
	case "container":
		return a.Container
	case "http":
		return a.HTTP
	case "config":
		return a.Config
	case "compose":
		return a.Compose
	default:
		return BackendStatus{Available: false, Reason: "unknown execution type"}
	}
}

// ConfigStatus is the status of triggering a TOML task, which needs at least one.
func ConfigStatus(hasLocalTasks bool) BackendStatus {
	if hasLocalTasks {
		return BackendStatus{Available: true}
	}
	return BackendStatus{Available: false, Reason: "no local tasks configured"}
}
