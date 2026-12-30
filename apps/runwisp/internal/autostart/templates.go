// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package autostart

import (
	"bytes"
	"embed"
	"encoding/xml"
	"fmt"
	"strconv"
	"strings"
	"text/template"
	"time"
)

//go:embed templates/*.tmpl
var templatesFS embed.FS

type SystemdParams struct {
	Binary     string
	Config     string
	DataDir    string
	Host       string
	Port       int
	Home       string
	Path       string
	ConfigHash string
	BinarySHA  string
	// System selects the system-wide unit: WantedBy=multi-user.target, and
	// After= on remote-fs, nss-user-lookup and time-sync, so network mounts,
	// account lookups and the boot-time clock step are ready first.
	System      bool
	StopTimeout time.Duration
	// MaskedCronUnit is recorded as a "# runwisp-masked-cron:" marker, so
	// uninstall knows it may unmask that unit.
	MaskedCronUnit string
	// CronPriorState is recorded as a "# runwisp-cron-prior-state:" marker:
	// what MaskedCronUnit looked like before the first take-over.
	CronPriorState string
	// CronFailsafeUnit, when set, caps restarts and names the OnFailure= unit
	// that hands the jobs back to cron.
	CronFailsafeUnit string
	// Station runs `runwisp station --no-tui`. The token and URL must stay out
	// of the world-readable unit; they are in the env drop-in.
	Station bool
}

type CronFailsafeParams struct {
	Service  string
	CronUnit string
	// StartUnits is the part of CronUnit to start again (see failsafeStartUnits).
	StartUnits string
}

type LaunchdParams struct {
	Binary      string
	Config      string
	DataDir     string
	Host        string
	Port        int
	Home        string
	Path        string
	LogPath     string
	ConfigHash  string
	BinarySHA   string
	Label       string
	StopTimeout time.Duration
}

// RenderSystemdUnit renders runwisp.service. The unit runs as root, so a value
// with a newline could inject its own ExecStart: control characters are
// rejected and every value is systemd-quoted in the template.
func RenderSystemdUnit(p SystemdParams) ([]byte, error) {
	if err := rejectControlChars(map[string]string{
		"Binary": p.Binary, "Config": p.Config, "DataDir": p.DataDir,
		"Host": p.Host, "Home": p.Home, "Path": p.Path,
		"ConfigHash": p.ConfigHash, "BinarySHA": p.BinarySHA,
		"MaskedCronUnit": p.MaskedCronUnit, "CronPriorState": p.CronPriorState,
		"CronFailsafeUnit": p.CronFailsafeUnit,
	}); err != nil {
		return nil, err
	}
	return renderTemplate("templates/runwisp.service.tmpl", p)
}

// RenderCronFailsafeUnit renders the failsafe unit. Both names come from this
// package, never from an operator, so they are interpolated as-is.
func RenderCronFailsafeUnit(p CronFailsafeParams) ([]byte, error) {
	if err := rejectControlChars(map[string]string{"Service": p.Service, "CronUnit": p.CronUnit, "StartUnits": p.StartUnits}); err != nil {
		return nil, err
	}
	return renderTemplate("templates/runwisp-cron-failsafe.service.tmpl", p)
}

// RenderLaunchdPlist renders the plist. Control characters are rejected and
// every value is XML-escaped, so none can inject plist structure.
func RenderLaunchdPlist(p LaunchdParams) ([]byte, error) {
	if err := rejectControlChars(map[string]string{
		"Binary": p.Binary, "Config": p.Config, "DataDir": p.DataDir,
		"Host": p.Host, "Home": p.Home, "Path": p.Path, "LogPath": p.LogPath,
		"ConfigHash": p.ConfigHash, "BinarySHA": p.BinarySHA, "Label": p.Label,
	}); err != nil {
		return nil, err
	}
	return renderTemplate("templates/com.runwisp.daemon.plist.tmpl", p)
}

// templateFuncs escape interpolated values for their target format:
//   - sysq:   systemd double-quoted argument (ExecStart tokens)
//   - sysexe: systemd double-quoted ExecStart executable path
//   - sysesc: systemd escape without wrapping (inside Environment="KEY=…")
//   - xml:    XML text/attribute escaping (launchd <string> bodies)
var templateFuncs = template.FuncMap{
	"sysesc": systemdEscape,
	"sysq":   systemdExecArg,
	"sysexe": systemdExecPath,
	"xml":    xmlEscape,
	"secs":   stopSeconds,
}

// systemdEscape escapes backslash, double quote and "%". An unescaped "%h" in a
// password would expand to the home directory. Control characters are rejected
// before render.
func systemdEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`).Replace(s)
}

// systemdExecArg quotes one ExecStart argument. ExecStart expands $VAR, which
// Environment= values don't, so only here is a literal "$" written "$$".
func systemdExecArg(s string) string {
	return `"` + strings.ReplaceAll(systemdEscape(s), "$", "$$") + `"`
}

// systemdExecPath quotes the ExecStart executable. systemd expands variables
// only in the arguments, so a "$" in the path stays as written.
func systemdExecPath(s string) string {
	return `"` + systemdEscape(s) + `"`
}

func xmlEscape(s string) string {
	var buf bytes.Buffer
	if err := xml.EscapeText(&buf, []byte(s)); err != nil {
		return ""
	}
	return buf.String()
}

// rejectControlChars fails on any ASCII control character: these let a value
// escape its line or element and inject new directives.
func rejectControlChars(fields map[string]string) error {
	for name, val := range fields {
		for i := 0; i < len(val); i++ {
			if c := val[i]; c < 0x20 || c == 0x7f {
				return fmt.Errorf("service unit field %s contains a control character (0x%02x); refusing to write unit", name, c)
			}
		}
	}
	return nil
}

func renderTemplate(name string, data any) ([]byte, error) {
	raw, err := templatesFS.ReadFile(name)
	if err != nil {
		return nil, fmt.Errorf("read template %s: %w", name, err)
	}
	tpl, err := template.New(name).Funcs(templateFuncs).Parse(string(raw))
	if err != nil {
		return nil, fmt.Errorf("parse template %s: %w", name, err)
	}
	var buf bytes.Buffer
	if err := tpl.Execute(&buf, data); err != nil {
		return nil, fmt.Errorf("execute template %s: %w", name, err)
	}
	return buf.Bytes(), nil
}

// ParseExecStart reads back the binary and flags of a unit RenderSystemdUnit
// wrote. ok is false for an ExecStart of any other shape.
func ParseExecStart(unit []byte) (opts InstallOptions, ok bool) {
	for _, line := range strings.Split(string(unit), "\n") {
		rest, found := strings.CutPrefix(strings.TrimSpace(line), "ExecStart=")
		if !found {
			continue
		}
		words := systemdWords(rest)
		for i := 1; i < len(words); i++ {
			words[i] = strings.ReplaceAll(words[i], "$$", "$")
		}
		return parseArgs(words)
	}
	return InstallOptions{}, false
}

// parseArgs reads the command line a unit runs.
func parseArgs(words []string) (opts InstallOptions, ok bool) {
	if len(words) == 0 {
		return InstallOptions{}, false
	}
	opts.Binary = words[0]
	opts.Station = len(words) > 1 && words[1] == "station"
	for i := 1; i+1 < len(words); i++ {
		value := words[i+1]
		switch words[i] {
		case "--config":
			opts.Config = value
		case "--data":
			opts.DataDir = value
		case "--host":
			opts.Host = value
		case "--port":
			opts.Port, _ = strconv.Atoi(value)
		}
	}
	return opts, opts.Config != "" && opts.DataDir != ""
}

// DropInValue reads key's value from a drop-in envDropInContent wrote.
func DropInValue(dropIn []byte, key string) (value string, ok bool) {
	for _, line := range strings.Split(string(dropIn), "\n") {
		rest, found := strings.CutPrefix(strings.TrimSpace(line), "Environment=")
		if !found {
			continue
		}
		for _, word := range systemdWords(rest) {
			if v, match := strings.CutPrefix(word, key+"="); match {
				value, ok = v, true
			}
		}
	}
	return value, ok
}

// systemdWords splits a unit value into words, undoing systemdEscape's quoting.
func systemdWords(s string) []string {
	var words []string
	var cur strings.Builder
	inQuote, inWord := false, false
	flush := func() {
		if inWord {
			words = append(words, strings.ReplaceAll(cur.String(), "%%", "%"))
		}
		cur.Reset()
		inWord = false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inQuote && c == '\\' && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
		case c == '"':
			inQuote, inWord = !inQuote, true
		case !inQuote && (c == ' ' || c == '\t'):
			flush()
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	flush()
	return words
}
