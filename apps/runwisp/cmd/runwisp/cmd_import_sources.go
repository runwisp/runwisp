// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/account"
	"github.com/runwisp/runwisp/apps/runwisp/internal/importer"
	"golang.org/x/term"
)

// supervisordConfigPaths lists Debian and Ubuntu first, then RHEL, Fedora and
// pip installs. A var for tests.
var supervisordConfigPaths = []string{"/etc/supervisor/supervisord.conf", "/etc/supervisord.conf"}

func firstExisting(paths []string) (string, bool) {
	for _, p := range paths {
		if fileExists(p) {
			return p, true
		}
	}
	return "", false
}

func readPiped(stdin *os.File) ([]byte, error) {
	data, err := io.ReadAll(stdin)
	if err != nil {
		return nil, &userFacingError{title: "can't read stdin", details: err.Error()}
	}
	return data, nil
}

// readStdinOrHint refuses an empty pipe with hint: that is a non-interactive SSH
// session or a `crontab -l` with no crontab, never a source someone meant.
func readStdinOrHint(stdin *os.File, hint string) (io.Reader, error) {
	data, err := readPiped(stdin)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, &userFacingError{title: "nothing came in on stdin", details: hint}
	}
	return bytes.NewReader(data), nil
}

// parsePipedOrDefaultSupervisord reads piped input, or with none the distro's
// own config.
func parsePipedOrDefaultSupervisord(stderr io.Writer, stdin *os.File, opts importer.SupervisordOptions) (*importer.Result, error) {
	if !term.IsTerminal(int(stdin.Fd())) {
		data, err := readPiped(stdin)
		if err != nil {
			return nil, err
		}
		if len(bytes.TrimSpace(data)) > 0 {
			return importer.ParseSupervisordReader(bytes.NewReader(data), opts)
		}
	}
	path, ok := firstExisting(supervisordConfigPaths)
	if !ok {
		return nil, &userFacingError{
			title: "no supervisord config given",
			details: "Looked in " + strings.Join(supervisordConfigPaths, " and ") + ". Pass a config file, " +
				"or pipe one in, e.g. `runwisp import supervisord /path/to/supervisord.conf`.",
		}
	}
	fmt.Fprintf(stderr, "Reading %s\n", path)
	return importer.ParseSupervisordFiles([]string{path}, opts)
}

// parsePipedOrSavedPM2 reads piped input, or with none what `pm2 save` wrote.
func parsePipedOrSavedPM2(stderr io.Writer, stdin *os.File, opts importer.PM2Options) (*importer.Result, error) {
	if !term.IsTerminal(int(stdin.Fd())) {
		data, err := readPiped(stdin)
		if err != nil {
			return nil, err
		}
		if len(bytes.TrimSpace(data)) > 0 {
			return importer.ParsePM2Reader(bytes.NewReader(data), opts)
		}
	}
	path := pm2DumpPath()
	if !fileExists(path) {
		return nil, &userFacingError{
			title: "no saved PM2 process list",
			details: "Looked for " + path + ". Run `pm2 save` first, as the user PM2 runs as, " +
				"or pass a file, or pipe the list in: `pm2 jlist | runwisp import pm2`.",
		}
	}
	fmt.Fprintf(stderr, "Reading %s, as of the last `pm2 save`\n", path)
	return importer.ParsePM2Files([]string{path}, opts)
}

// pm2DumpPath is where `pm2 save` writes.
func pm2DumpPath() string {
	home := os.Getenv("PM2_HOME")
	if home == "" {
		userHome, _ := os.UserHomeDir()
		home = filepath.Join(userHome, ".pm2")
	}
	return filepath.Join(home, "dump.pm2")
}

// systemdUnitDirs follows systemd's own precedence: local overrides, runtime
// units, then the units packages ship. A var for tests.
var systemdUnitDirs = []string{"/etc/systemd/system", "/run/systemd/system", "/usr/lib/systemd/system"}

// systemdSearchDirs is systemdUnitDirs plus the operator's own user-unit dir.
func systemdSearchDirs() []string {
	dirs := slices.Clone(systemdUnitDirs)
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".config", "systemd", "user"))
	}
	return dirs
}

// systemdUnitPaths resolves each unit argument to its file. A drop-in dir is
// skipped: a glob like backup.* matches backup.service.d, whose drop-ins are
// read with the unit anyway.
func systemdUnitPaths(stderr io.Writer, sources []string) ([]string, error) {
	var paths []string
	for _, src := range sources {
		if isDropInDir(src) {
			continue
		}
		path, err := resolveSystemdUnit(stderr, src)
		if err != nil {
			return nil, err
		}
		paths = append(paths, path)
	}
	return paths, nil
}

func isDropInDir(arg string) bool {
	fi, err := os.Stat(arg)
	return err == nil && fi.IsDir() && strings.HasSuffix(filepath.Clean(arg), ".d")
}

// resolveSystemdUnit turns a bare unit name into the file systemd loads it from.
// A path, or a name that exists relative to the working directory, is used as
// given. The result is said on stderr, since several dirs can hold that name.
func resolveSystemdUnit(stderr io.Writer, arg string) (string, error) {
	if strings.Contains(arg, "/") || fileExists(arg) {
		return arg, nil
	}
	dirs := systemdSearchDirs()
	candidates := make([]string, len(dirs))
	for i, d := range dirs {
		candidates[i] = filepath.Join(d, arg)
	}
	path, ok := firstExisting(candidates)
	if !ok {
		return "", &userFacingError{
			title:   fmt.Sprintf("no unit named %s", arg),
			details: "Looked in " + strings.Join(dirs, ", ") + ". Pass the unit file's path instead.",
		}
	}
	fmt.Fprintf(stderr, "Reading %s\n", path)
	return path, nil
}

func resolveImportSource(args []string, stdin *os.File, what string) (string, error) {
	if len(args) == 1 {
		return args[0], nil
	}
	if !term.IsTerminal(int(stdin.Fd())) {
		return "-", nil
	}
	return "", &userFacingError{
		title:   "no " + what + " given",
		details: "Pass a file path, or pipe one in — e.g. `crontab -l | runwisp import cron`.",
	}
}

// resolveCronOptions decides whether to parse as a system crontab. A file is one
// of this machine's crontabs, so its user column is checked against the account
// database, as include_cron does. A piped crontab may come from another host, so
// unknown accounts are fine there.
func resolveCronOptions(source string, systemFlag, systemSet bool) importer.CronOptions {
	opts := importer.CronOptionsForPath(source, hostCronFlavor, os.Stat)
	if source != "" && source != "-" {
		opts.UserExists = account.Exists
	}
	if importer.CronOwnsPath(source) {
		opts.Seed, _ = os.Hostname() // the times include_cron picks for this host
	}
	if !opts.QualifyNames {
		opts.NameSuffix = "" // a one-off import has no other source to clash with
	}
	opts.OwnerUnknown = source == "-"
	opts.LookPath, opts.DaemonPATH = importer.LookPathIn, os.Getenv("PATH")
	if systemSet {
		opts.System = systemFlag
	} else {
		opts.Detect = !opts.System
	}
	return opts
}

// A package var so tests can describe a host.
var hostCronFlavor = importer.HostCronFlavor

// openImportSource treats "-" and "" as stdin. The returned close func is always
// safe to call.
func openImportSource(source string, stdin *os.File) (io.Reader, func(), error) {
	if source == "-" || source == "" {
		r, err := readStdinOrHint(stdin,
			"Pipe a crontab in, e.g. `crontab -l | runwisp import cron`, or pass a file: `runwisp import cron /etc/crontab`.")
		return r, func() {}, err
	}
	file, err := os.Open(source)
	if err != nil {
		return nil, func() {}, &userFacingError{
			title:   fmt.Sprintf("can't open %s", source),
			details: err.Error(),
		}
	}
	return file, func() { _ = file.Close() }, nil
}
