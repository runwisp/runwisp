// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/importer"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

type importOpts struct {
	output string // -o/--output: write TOML to this path
	write  bool   // --write: write to the --config path
	force  bool   // overwrite an existing file without prompting
	system bool   // cron: treat input as a system crontab (user column)
	quiet  bool   // suppress the stderr summary
	dryRun bool   // --dry-run: print the summary, write nothing
}

var importFlags importOpts

var importCmd = &cobra.Command{
	Use:   "import",
	Short: "Convert a crontab, PM2 apps, supervisord config, systemd units, or Ofelia jobs into runwisp.toml",
	Long: `Convert an existing crontab, PM2 process list, supervisord configuration,
systemd units, or Ofelia jobs into an annotated runwisp.toml.

The generated TOML is printed to stdout by default so you can review it (and
pipe it). Use -o/--output to save it, or --write to save it to the --config
path. Anything that can't map cleanly onto a RunWisp setting becomes an inline
# TODO comment and a note in the summary, so nothing is silently dropped.

Add --dry-run to a saving import to see the summary and every file it would
touch, without touching any of them.`,
}

var importCronCmd = &cobra.Command{
	Use:   "cron [FILE]",
	Short: "Convert a crontab into runwisp.toml",
	Long: `Convert a crontab into runwisp.toml.

Pipe a crontab in, or pass a file — both are first-class:

  crontab -l | runwisp import cron
  runwisp import cron /etc/crontab -o runwisp.toml

System crontabs (/etc/crontab, /etc/cron.d/*) carry a user column between the
schedule and the command. RunWisp detects them automatically — from the path,
or from the "# m h dom mon dow user command" header — and maps that column to a
per-task user. Force it on or off with --system / --system=false.`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		source, err := resolveImportSource(args, os.Stdin, "crontab")
		if err != nil {
			return err
		}
		cronOpts := resolveCronOptions(source, importFlags.system, cmd.Flags().Changed("system"))
		return runImportCron(cmd.OutOrStdout(), cmd.ErrOrStderr(), os.Stdin, source, cronOpts, flags, importFlags)
	},
}

var importSupervisordCmd = &cobra.Command{
	Use:   "supervisord [FILE...]",
	Short: "Convert a supervisord config into runwisp.toml",
	Long: `Convert a supervisord configuration into runwisp.toml. Each [program]
becomes a RunWisp service.

Pipe a config in, or pass one or more files (any [include] directives are
followed relative to each file). With neither, it reads
/etc/supervisor/supervisord.conf or /etc/supervisord.conf:

  runwisp import supervisord /etc/supervisor/supervisord.conf
  cat /etc/supervisor/supervisord.conf | runwisp import supervisord
  runwisp import supervisord /etc/supervisor/conf.d/*.conf -o runwisp.toml`,
	Args: cobra.ArbitraryArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runImportSupervisord(cmd.OutOrStdout(), cmd.ErrOrStderr(), os.Stdin, args, flags, importFlags)
	},
}

var importPM2Cmd = &cobra.Command{
	Use:   "pm2 [FILE...]",
	Short: "Convert PM2 apps into runwisp.toml",
	Long: `Convert PM2 apps into runwisp.toml. Each app becomes a RunWisp service, or a
task when its autorestart is off.

With no file, it reads the list 'pm2 save' wrote (~/.pm2/dump.pm2). You can also
pass an ecosystem file in JSON or YAML, or pipe in 'pm2 jlist':

  pm2 save && runwisp import pm2
  pm2 jlist | runwisp import pm2
  runwisp import pm2 ecosystem.json -o runwisp.toml

RunWisp never runs JavaScript, so it can't read an ecosystem.config.js. Use
'pm2 save' for that, or let Node.js print it as JSON:

  node -p 'JSON.stringify(require("./ecosystem.config.js"))' | runwisp import pm2

What RunWisp can't do (cluster mode's shared port, watch, max_memory_restart)
becomes a comment and a note. It does not stop PM2: the summary prints the
command to run, or each app runs twice.`,
	Args: cobra.ArbitraryArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runImportPM2(cmd.OutOrStdout(), cmd.ErrOrStderr(), os.Stdin, args, flags, importFlags)
	},
}

var importOfeliaCmd = &cobra.Command{
	Use:   "ofelia [FILE...]",
	Short: "Convert Ofelia jobs into runwisp.toml",
	Long: `Convert Ofelia (mcuadros/ofelia) jobs into runwisp.toml. Each job becomes a
task. job-exec runs in your container, job-run starts a container with
'docker run', and job-local runs on the host.

Pass Ofelia's INI config, a compose file whose services carry ofelia.* labels
(a .yml or .yaml file), or pipe an INI config in:

  runwisp import ofelia docker-compose.yml
  runwisp import ofelia config.ini -o runwisp.toml
  cat config.ini | runwisp import ofelia

A compose job-exec becomes a task with compose_file and compose_service, so it
runs in the same container Ofelia ran it in. Jobs RunWisp can't run (Swarm
services) become an inline # TODO and a note. It does not stop Ofelia: do that
yourself, or each job runs twice.`,
	Args: cobra.ArbitraryArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runImportOfelia(cmd.OutOrStdout(), cmd.ErrOrStderr(), os.Stdin, args, flags, importFlags)
	},
}

var importSystemdCmd = &cobra.Command{
	Use:   "systemd [UNIT...]",
	Short: "Convert systemd service and timer units into runwisp.toml",
	Long: `Convert one or more systemd .service and .timer units into runwisp.toml. A
Type=oneshot unit becomes a run-once task; any other service becomes a RunWisp
service. A .timer and the service it starts become one scheduled task.

Pass unit names or files, or pipe one in. A bare name is looked up in
/etc/systemd/system, /run/systemd/system, /usr/lib/systemd/system and
~/.config/systemd/user. Drop-ins (NAME.d/*.conf in those directories) are
applied, as systemd applies them:

  runwisp import systemd backup.timer
  runwisp import systemd /etc/systemd/system/myapp.service
  systemctl cat myapp.service | runwisp import systemd
  runwisp import systemd /etc/systemd/system/*.timer -o runwisp.toml

Anything RunWisp can't model — sandboxing, socket activation, Type=notify,
multiple ExecStart lines — becomes a note on the unit's row, so nothing is
silently dropped. It does not disable the units: the summary prints the
'systemctl disable --now' command to run, or each job runs twice.`,
	Args: cobra.ArbitraryArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runImportSystemd(cmd.OutOrStdout(), cmd.ErrOrStderr(), os.Stdin, args, flags, importFlags)
	},
}

func init() {
	for _, c := range []*cobra.Command{importCronCmd, importPM2Cmd, importSupervisordCmd, importSystemdCmd, importOfeliaCmd} {
		c.Flags().StringVarP(&importFlags.output, "output", "o", "", "write the generated TOML to this file instead of stdout")
		c.Flags().BoolVar(&importFlags.write, "write", false, "write to the --config path (default runwisp.toml)")
		c.Flags().BoolVar(&importFlags.force, "force", false, "overwrite the target file without prompting")
		c.Flags().BoolVar(&importFlags.quiet, "quiet", false, "print only the items that need a fix, and what to do next")
		c.Flags().BoolVar(&importFlags.dryRun, "dry-run", false, "print the summary without writing anything")
	}
	importCronCmd.Flags().BoolVar(&importFlags.system, "system", false, "force system-crontab parsing (user column); --system=false forces per-user. Auto-detected when unset")

	importCmd.AddCommand(importCronCmd, importPM2Cmd, importSupervisordCmd, importSystemdCmd, importOfeliaCmd)
}

func runImportCron(stdout, stderr io.Writer, stdin *os.File, source string, cronOpts importer.CronOptions, f Flags, opts importOpts) error {
	if err := checkImportFlags(opts); err != nil {
		return err
	}
	cronOpts.Existing = ownedEntries(f, opts)

	r, closeFn, err := openImportSource(source, stdin)
	if err != nil {
		return err
	}
	defer closeFn()

	parse, kind := importer.ParseCrontab, sourceCrontab
	if importer.IsAnacrontab(source) {
		parse, kind = importer.ParseAnacrontab, sourceAnacrontab
	}
	res, err := parse(r, cronOpts)
	if err != nil {
		return &userFacingError{title: "failed to read " + kind.label, details: err.Error()}
	}
	return emitImport(stdout, stderr, stdin, res, kind, f, opts)
}

func runImportSupervisord(stdout, stderr io.Writer, stdin *os.File, sources []string, f Flags, opts importOpts) error {
	if err := checkImportFlags(opts); err != nil {
		return err
	}
	svOpts := importer.SupervisordOptions{Existing: ownedEntries(f, opts)}
	var res *importer.Result
	var err error
	switch {
	case len(sources) == 0:
		// Piped input wins; with none, read the distro's own config.
		var data []byte
		if !term.IsTerminal(int(stdin.Fd())) {
			if data, err = readPiped(stdin); err != nil {
				return err
			}
		}
		if len(bytes.TrimSpace(data)) > 0 {
			res, err = importer.ParseSupervisordReader(bytes.NewReader(data), svOpts)
			break
		}
		path, ok := firstExisting(supervisordConfigPaths)
		if !ok {
			return &userFacingError{
				title: "no supervisord config given",
				details: "Looked in " + strings.Join(supervisordConfigPaths, " and ") + ". Pass a config file, " +
					"or pipe one in, e.g. `runwisp import supervisord /path/to/supervisord.conf`.",
			}
		}
		fmt.Fprintf(stderr, "Reading %s\n", path)
		res, err = importer.ParseSupervisordFiles([]string{path}, svOpts)
	case len(sources) == 1 && sources[0] == "-":
		r, rerr := readStdinOrHint(stdin, "Pipe a config in: `cat /path/to/supervisord.conf | runwisp import supervisord`.")
		if rerr != nil {
			return rerr
		}
		res, err = importer.ParseSupervisordReader(r, svOpts)
	default:
		if slices.Contains(sources, "-") {
			return &userFacingError{title: "can't mix - (stdin) with file paths for supervisord import"}
		}
		res, err = importer.ParseSupervisordFiles(sources, svOpts)
	}
	if err != nil {
		return &userFacingError{title: "failed to read supervisord config", details: err.Error()}
	}
	return emitImport(stdout, stderr, stdin, res, sourceSupervisord, f, opts)
}

func runImportPM2(stdout, stderr io.Writer, stdin *os.File, sources []string, f Flags, opts importOpts) error {
	if err := checkImportFlags(opts); err != nil {
		return err
	}
	pmOpts := importer.PM2Options{Existing: ownedEntries(f, opts), Root: os.Geteuid() == 0}
	pmOpts.Dir, _ = os.Getwd() // where `pm2 start` would look too
	var res *importer.Result
	var err error
	switch {
	case len(sources) == 0:
		res, err = parsePipedOrSavedPM2(stderr, stdin, pmOpts)
	case len(sources) == 1 && sources[0] == "-":
		r, rerr := readStdinOrHint(stdin, "Pipe the process list in: `pm2 jlist | runwisp import pm2`.")
		if rerr != nil {
			return rerr
		}
		res, err = importer.ParsePM2Reader(r, pmOpts)
	default:
		if slices.Contains(sources, "-") {
			return &userFacingError{title: "can't mix - (stdin) with file paths for PM2 import"}
		}
		res, err = importer.ParsePM2Files(sources, pmOpts)
	}
	if errors.Is(err, importer.ErrPM2JavaScript) {
		return &userFacingError{
			title: "RunWisp can't read a JavaScript ecosystem file",
			details: "Start the apps with PM2, then import what it saved:\n" +
				"  pm2 save && runwisp import pm2\n" +
				"Or pipe the running list in:\n" +
				"  pm2 jlist | runwisp import pm2\n" +
				"Or let Node.js print the file as JSON:\n" +
				"  node -p 'JSON.stringify(require(\"./ecosystem.config.js\"))' | runwisp import pm2",
		}
	}
	if ufe, ok := isUserFacing(err); ok {
		return ufe
	}
	if err != nil {
		return &userFacingError{title: "failed to read PM2 apps", details: err.Error()}
	}
	return emitImport(stdout, stderr, stdin, res, sourcePM2, f, opts)
}

func runImportOfelia(stdout, stderr io.Writer, stdin *os.File, sources []string, f Flags, opts importOpts) error {
	if err := checkImportFlags(opts); err != nil {
		return err
	}
	ofOpts := importer.OfeliaOptions{Existing: ownedEntries(f, opts)}
	var res *importer.Result
	var err error
	switch {
	case len(sources) == 0:
		if term.IsTerminal(int(stdin.Fd())) {
			return &userFacingError{
				title:   "no Ofelia config given",
				details: "Pass a config.ini or a compose file, or pipe an INI config in, e.g. `cat config.ini | runwisp import ofelia`.",
			}
		}
		fallthrough
	case len(sources) == 1 && sources[0] == "-":
		r, rerr := readStdinOrHint(stdin, "Pipe an INI config in, e.g. `cat config.ini | runwisp import ofelia`, or pass a file.")
		if rerr != nil {
			return rerr
		}
		res, err = importer.ParseOfeliaReader(r, ofOpts)
	default:
		if slices.Contains(sources, "-") {
			return &userFacingError{title: "can't mix - (stdin) with file paths for Ofelia import"}
		}
		res, err = importer.ParseOfeliaFiles(sources, ofOpts)
	}
	if err != nil {
		return &userFacingError{title: "failed to read Ofelia config", details: err.Error()}
	}
	return emitImport(stdout, stderr, stdin, res, sourceOfelia, f, opts)
}

func runImportSystemd(stdout, stderr io.Writer, stdin *os.File, sources []string, f Flags, opts importOpts) error {
	if err := checkImportFlags(opts); err != nil {
		return err
	}
	sdOpts := importer.SystemdOptions{Existing: ownedEntries(f, opts)}
	var res *importer.Result
	var err error
	switch {
	case len(sources) == 0:
		if term.IsTerminal(int(stdin.Fd())) {
			return &userFacingError{
				title:   "no systemd unit given",
				details: "Pass a .service or .timer file, or pipe one in — e.g. `cat myapp.service | runwisp import systemd`.",
			}
		}
		fallthrough
	case len(sources) == 1 && sources[0] == "-":
		r, rerr := readStdinOrHint(stdin, "Pass a unit, e.g. `runwisp import systemd shop-digest.timer`, "+
			"or pipe one in: `systemctl cat myapp.service | runwisp import systemd`.")
		if rerr != nil {
			return rerr
		}
		res, err = importer.ParseSystemdReader(r, sdOpts)
	default:
		if slices.Contains(sources, "-") {
			return &userFacingError{title: "can't mix - (stdin) with file paths for systemd import"}
		}
		paths, perr := systemdUnitPaths(stderr, sources)
		if perr != nil {
			return perr
		}
		sdOpts.UnitDirs = systemdSearchDirs()
		res, err = importer.ParseSystemdFiles(paths, sdOpts)
	}
	if err != nil {
		return &userFacingError{title: "failed to read systemd unit", details: err.Error()}
	}
	return emitImport(stdout, stderr, stdin, res, sourceSystemd, f, opts)
}

// checkImportFlags rejects a dry run without a summary: it would read a file,
// write nothing and say nothing.
func checkImportFlags(opts importOpts) error {
	if opts.dryRun && opts.quiet {
		return &userFacingError{
			title:   "--dry-run and --quiet contradict each other",
			details: "A dry run writes nothing, so the summary is all it has to show you. Drop one of the two.",
		}
	}
	return nil
}

// ownedEntries is what the live config already owns, so a re-import with --write
// skips jobs it holds and renames real clashes. Other outputs are standalone
// files and reserve nothing, and neither does a config that doesn't load, which
// configedit reports itself.
func ownedEntries(f Flags, opts importOpts) importer.Owned {
	if !opts.write || opts.output != "" {
		return nil
	}
	cfg, err := config.Load(f.CfgFile)
	if err != nil {
		return nil
	}
	return importer.OwnedFrom(cfg.Tasks)
}
