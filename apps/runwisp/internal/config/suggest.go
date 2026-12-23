// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"reflect"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// misplacedKeyHints maps "<table>.<key>" to guidance for keys that are valid
// somewhere else in the schema, which same-level did-you-mean can't catch.
var misplacedKeyHints = map[string]string{
	"defaults.on_overlap":           "on_overlap is a per-task setting — move it under [tasks.<name>] or [services.<name>]",
	"defaults.timezone":             "set the daemon-wide timezone in [daemon] timezone, or a per-task timezone under [tasks.<name>]",
	"daemon.host":                   "host is set with the --host flag (or RUNWISP_HOST), not in [daemon]",
	"daemon.port":                   "port is set with the --port flag (or RUNWISP_PORT), not in [daemon]",
	"daemon.allow_station_dispatch": "allow_station_dispatch was replaced by RUNWISP_ALLOW=station-dispatch in the daemon's environment",
	"daemon.allow_station_upgrade":  "allow_station_upgrade was replaced by RUNWISP_ALLOW=station-upgrade in the daemon's environment",
	"notify.keep_occurrences":       "keep_occurrences was renamed to coalesce_limit",
	"notify.coalesce_every":         "coalesce_every was renamed to coalesce_limit",
}

// removedTableHints maps a removed top-level table to where its keys live now.
// go-toml reports an unknown table as one single-segment key, so it needs its
// own lookup.
var removedTableHints = map[string]string{
	"scheduler": "[scheduler] was folded into [daemon] — set timezone under [daemon] instead",
}

// crossKindKeyHints is keyed on the bare leaf: in [tasks.mytask] the segment
// before the leaf is the operator's task name, not "tasks".
var crossKindKeyHints = map[string]string{
	// Set on a task by mistake.
	"restart":          "restart is only valid on [services.*] — to re-run a failed task use retry_attempts/retry_delay/retry_backoff",
	"restart_attempts": "restart_attempts is only valid on [services.*] — bound task re-runs with retry_attempts",
	"restart_delay":    "restart_delay is only valid on [services.*]",
	"restart_backoff":  "restart_backoff is only valid on [services.*]",
	"healthy_after":    "healthy_after is only valid on [services.*]",
	"priority":         "priority is only valid on [services.*]",
	"instances":        "instances is only valid on [services.*]",
	"depends_on":       "depends_on is only valid on [services.*]",
	"health_check":     "health_check is only valid on [services.*]",

	// Set on a service by mistake.
	"cron":           "cron is only valid on [tasks.*] — services are not cron-driven",
	"jitter":         "jitter is only valid on [tasks.*]",
	"catch_up":       "catch_up is only valid on [tasks.*]",
	"run_on_start":   "run_on_start is only valid on [tasks.*]",
	"max_concurrent": "max_concurrent is only valid on [tasks.*]",
	"max_queued":     "max_queued is only valid on [tasks.*]",
	"retry_attempts": "retry_attempts is only valid on [tasks.*]",
	"retry_delay":    "retry_delay is only valid on [tasks.*]",
	"retry_backoff":  "retry_backoff is only valid on [tasks.*]",
	"on_overlap":     "on_overlap is only valid on [tasks.*] — a service never runs a second overlapping instance, instances controls parallelism",
	"params":         "params is only valid on [tasks.*] (services are not manually triggered)",
}

// sectionHint returns guidance for a misplaced key, or "". A single segment is
// an unknown top-level table, and a direct child of a task or service gets the
// cross-kind hint. Deeper keys (health_check) are not unit keys and get none.
func sectionHint(key toml.Key) string {
	if len(key) == 1 {
		return removedTableHints[key[0]]
	}
	if len(key) < 2 {
		return ""
	}
	leaf := key[len(key)-1]
	if len(key) == 3 && (key[0] == "tasks" || key[0] == "services") {
		if hint := crossKindKeyHints[leaf]; hint != "" {
			return hint
		}
	}
	table := key[len(key)-2]
	return misplacedKeyHints[table+"."+leaf]
}

// unknownKeyInfo finds the segment of a key path that failed to match and the
// valid keys at that level, read from the `toml:` tags. ok is false in free-form
// tables (env, [compose.*]) and when the path matches fully.
func unknownKeyInfo(key toml.Key) (segment string, candidates []string, ok bool) {
	current := reflect.TypeFor[tomlConfig]()
	for _, seg := range key {
		current = unwrap(current)
		switch current.Kind() {
		case reflect.Struct:
			field, found := fieldByTag(current, seg)
			if !found {
				return seg, tomlTags(current), true
			}
			current = field
		case reflect.Map:
			// Map keys are the operator's own names, so any segment matches.
			current = current.Elem()
		default:
			// A free-form block or a scalar: nothing to suggest.
			return "", nil, false
		}
	}
	return "", nil, false
}

// typeAt is the config type a key path leads to, without pointers, or nil when
// the path leaves the schema.
func typeAt(key toml.Key) reflect.Type {
	current := reflect.TypeFor[tomlConfig]()
	for _, seg := range key {
		switch parent := unwrap(current); parent.Kind() {
		case reflect.Struct:
			field, found := fieldByTag(parent, seg)
			if !found {
				return nil
			}
			current = field
		case reflect.Map:
			current = parent.Elem()
		default:
			return nil
		}
	}
	for current.Kind() == reflect.Pointer {
		current = current.Elem()
	}
	return current
}

// unwrap strips pointers and slices; [[route]] paths carry no index segment.
func unwrap(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice {
		t = t.Elem()
	}
	return t
}

// tomlTags includes the keys promoted from embedded structs.
func tomlTags(t reflect.Type) []string {
	var tags []string
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Anonymous {
			tags = append(tags, tomlTags(unwrap(f.Type))...)
			continue
		}
		if name := tomlTagName(f); name != "" {
			tags = append(tags, name)
		}
	}
	return tags
}

func fieldByTag(t reflect.Type, name string) (reflect.Type, bool) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Anonymous {
			if ft, ok := fieldByTag(unwrap(f.Type), name); ok {
				return ft, true
			}
			continue
		}
		if tomlTagName(f) == name {
			return f.Type, true
		}
	}
	return nil, false
}

func tomlTagName(f reflect.StructField) string {
	tag := f.Tag.Get("toml")
	name, _, _ := strings.Cut(tag, ",")
	if name == "-" {
		return ""
	}
	return name
}
