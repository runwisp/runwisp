// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package demo holds the embedded "Acme Notes" demo config and a seeder that
// fills a throwaway data directory with believable past runs, for `runwisp demo`.
package demo

import (
	"bytes"
	_ "embed" // enables the //go:embed directives below
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

// ConfigTOML is the embedded demo runwisp.toml.
//
//go:embed runwisp.toml
var ConfigTOML []byte

// agentScript stands in for the claude CLI in the demo's agent task.
//
//go:embed claude.sh
var agentScript []byte

// agentDir is where the embedded config looks for the claude CLI. WriteConfig
// replaces it with the real directory.
const agentDir = "/demo-agent"

var externalURLLine = regexp.MustCompile(`(?m)^external_url\s*=.*\n`)

// WriteConfig writes the demo config to path, and the stand-in agent into a
// demo-agent directory next to it. Not "bin": in a home directory that is on
// PATH and may hold a real claude.
//
// The config pins external_url to a fictional domain, which the screenshot
// tooling wants. The interactive demo passes keepExternalURL = false, so "Open
// Web UI" reaches the real throwaway daemon.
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
