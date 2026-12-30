// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/account"
	"github.com/runwisp/runwisp/apps/runwisp/internal/importer"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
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

// stdinHintAfter is how long an import reads stdin before it says so. A var for
// tests.
var stdinHintAfter = 3 * time.Second

// readPiped says what it waits for when nothing arrives, as over an ssh session
// that keeps stdin open.
func readPiped(stderr io.Writer, stdin *os.File) (data []byte, err error) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		data, err = io.ReadAll(stdin)
	}()
	select {
	case <-done:
	case <-time.After(stdinHintAfter):
		fmt.Fprintln(stderr, "Still waiting for input on stdin. If you aren't piping anything in, press Ctrl-C and pass a file.")
		<-done
	}
	if err != nil {
		return nil, &userFacingError{title: "can't read stdin", details: err.Error()}
	}
	return data, nil
}

// readStdinOrHint refuses an empty pipe with hint: that is a non-interactive SSH
// session or a `crontab -l` with no crontab, never a source someone meant.
func readStdinOrHint(stderr io.Writer, stdin *os.File, hint string) (io.Reader, error) {
	data, err := readPiped(stderr, stdin)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, &userFacingError{title: "nothing came in on stdin", details: hint}
	}
	return bytes.NewReader(data), nil
}

// readOptionalPipe returns nil when nothing was piped in, so the caller reads its
// default file. An empty pipe is an error instead: the command in front of it
// failed, and the default would be another source than the one asked for.
func readOptionalPipe(stderr io.Writer, stdin *os.File, instead string) (io.Reader, error) {
	if term.IsTerminal(int(stdin.Fd())) {
		return nil, nil
	}
	data, err := readPiped(stderr, stdin)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(data)) > 0 {
		return bytes.NewReader(data), nil
	}
	if fi, err := stdin.Stat(); err == nil && fi.Mode()&(os.ModeNamedPipe|os.ModeSocket) != 0 {
		return nil, &userFacingError{
			title:   "nothing came in on stdin",
			details: "The command in front of the pipe printed nothing, so look for its error above. " + instead,
		}
	}
	return nil, nil
}

// parsePipedOrDefaultSupervisord reads piped input, or with none the distro's
// own config.
func parsePipedOrDefaultSupervisord(stderr io.Writer, stdin *os.File, opts importer.SupervisordOptions) (*importer.Result, error) {
	r, err := readOptionalPipe(stderr, stdin, "Or pass the config file: `runwisp import supervisord "+supervisordConfigPaths[0]+"`.")
	if err != nil {
		return nil, err
	}
	if r != nil {
		return importer.ParseSupervisordReader(r, opts)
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
	path := pm2DumpPath()
	r, err := readOptionalPipe(stderr, stdin, "To import what `pm2 save` wrote instead, run `runwisp import pm2 "+textutil.ShellWord(path)+"`.")
	if err != nil {
		return nil, err
	}
	if r != nil {
		return importer.ParsePM2Reader(r, opts)
	}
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
func openImportSource(stderr io.Writer, source string, stdin *os.File) (io.Reader, func(), error) {
	if source == "-" || source == "" {
		r, err := readStdinOrHint(stderr, stdin,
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
