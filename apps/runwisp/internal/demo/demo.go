// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package demo provides the embedded "Acme Notes" demo configuration and a
// seeder that populates a throwaway data directory with believable historical
// runs. It backs the `runwisp demo` command: boot a fully populated daemon
// (TUI + Web UI) without the operator writing any runwisp.toml.
package demo

import (
	"bytes"
	_ "embed" // enables the //go:embed directives below
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

// ConfigTOML is the embedded demo runwisp.toml ("Acme Notes" persona), the
// single source of truth for the demo task set.
//
//go:embed runwisp.toml
var ConfigTOML []byte

// agentScript stands in for the claude CLI in the demo's agent task.
//
//go:embed claude.sh
var agentScript []byte

// agentDir is where the embedded config looks for the claude CLI. WriteConfig
// puts the directory with the stand-in here.
const agentDir = "/demo-agent"

// externalURLLine matches the demo config's [daemon] external_url setting, so
// WriteConfig can drop it for the interactive demo (see below).
var externalURLLine = regexp.MustCompile(`(?m)^external_url\s*=.*\n`)

// WriteConfig writes the embedded demo configuration to path with operator-only
// permissions, as a hand-authored runwisp.toml would sit on disk, and the
// stand-in agent into a demo-agent directory next to it. Not "bin": next to a
// config in the home directory that is on PATH, and may hold a real claude.
//
// The embedded config pins external_url to a fictional domain so the
// screenshot/video tooling (which calls WriteConfig via `demo --seed-only`)
// shows a believable operator setup. The interactive `runwisp demo` command
// wants the opposite: "Open Web UI" should reach the real throwaway daemon, so
// keepExternalURL is false there and this strips the line, letting WebURL()
// fall back to the daemon's actual bind host:port.
func WriteConfig(path string, keepExternalURL bool) error {
	toml := ConfigTOML
	if !keepExternalURL {
		toml = externalURLLine.ReplaceAll(toml, nil)
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	bin := filepath.Join(filepath.Dir(path), "demo-agent")
	toml = bytes.ReplaceAll(toml, []byte(agentDir), []byte(bin))
	if err := os.WriteFile(path, toml, 0600); err != nil {
		return fmt.Errorf("write demo config: %w", err)
	}
	if err := os.MkdirAll(bin, 0700); err != nil {
		return fmt.Errorf("write demo agent: %w", err)
	}
	if err := os.WriteFile(filepath.Join(bin, "claude"), agentScript, 0700); err != nil {
		return fmt.Errorf("write demo agent: %w", err)
	}
	return nil
}
