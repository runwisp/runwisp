// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package configedit

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
)

// ErrCronIncludeAlreadySet means the operator maintains include_cron. RunWisp
// never rewrites such a list, so the caller must write nothing and say what to
// add. An explicit `include_cron = []` counts: it means "read no crontabs".
var ErrCronIncludeAlreadySet = errors.New("daemon.include_cron is already set")

// EnsureCronInclude wires patterns into [daemon].include_cron as a text edit
// that leaves the operator's other bytes alone. It inserts the key, or appends a
// [daemon] table. An array RunWisp scaffolded itself gains the missing patterns;
// any other one is ErrCronIncludeAlreadySet.
//
// added is what the edit adds, for the caller's plan. Whether a config already
// reads crontabs is not checked here: ask config.CronFiles(), since a second
// glob matcher could disagree with the loader.
func EnsureCronInclude(rootTOML []byte, patterns []string) (out []byte, added []string, err error) {
	if len(patterns) == 0 {
		return nil, nil, errors.New("no include_cron patterns to wire")
	}

	rootTOML = config.TrimBOM(rootTOML)
	var probe struct {
		Daemon struct {
			IncludeCron []string `toml:"include_cron"`
		} `toml:"daemon"`
	}
	if err := toml.Unmarshal(rootTOML, &probe); err != nil {
		return nil, nil, fmt.Errorf("parse root config: %w", err)
	}
	declared := probe.Daemon.IncludeCron
	// nil means the key is absent.
	if declared == nil {
		return insertDaemonKey(rootTOML, config.CronIncludeArray(patterns)), patterns, nil
	}
	return extendScaffoldedInclude(rootTOML, declared, patterns)
}

// extendScaffoldedInclude only edits an include_cron RunWisp provably wrote: not
// empty, nothing outside patterns, and text exactly as config.CronIncludeArray
// renders it.
func extendScaffoldedInclude(rootTOML []byte, declared, patterns []string) ([]byte, []string, error) {
	text := string(rootTOML)
	scaffolded := config.CronIncludeArray(declared)
	if len(declared) == 0 || strings.Count(text, scaffolded) != 1 ||
		slices.ContainsFunc(declared, func(p string) bool { return !slices.Contains(patterns, p) }) {
		return nil, nil, ErrCronIncludeAlreadySet
	}
	var added []string
	for _, p := range patterns {
		if !slices.Contains(declared, p) {
			added = append(added, p)
		}
	}
	if len(added) == 0 {
		return rootTOML, nil, nil
	}
	return []byte(strings.Replace(text, scaffolded, config.CronIncludeArray(patterns), 1)), added, nil
}

// WireCronInclude applies EnsureCronInclude to the file at path and rolls back
// byte for byte if the result doesn't load. The caller's next step is to mask
// cron, so a failed wiring must not leave a broken config.
func WireCronInclude(path string, patterns []string) error {
	orig, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	wired, _, err := EnsureCronInclude(orig, patterns)
	if err != nil {
		return err
	}

	txn := New()
	txn.Write(path, wired, DefaultPerm)
	return txn.Apply(loadGate(path))
}
