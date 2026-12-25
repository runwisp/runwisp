// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/account"
	"github.com/runwisp/runwisp/apps/runwisp/internal/autostart"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/configedit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/importer"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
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
	opts := importer.CronOptions{}
	if source != "" && source != "-" {
		opts.UserExists = account.Exists
	}
	// Only a file this host's cron reads takes its CRON_TZ semantics and has its
	// distro guards answered by this host's files.
	if importer.CronOwnsPath(source) {
		opts.Flavor = hostCronFlavor()
		opts.HostStat = os.Stat
		opts.Seed, _ = os.Hostname() // the times include_cron picks for this host
	}
	// A spool crontab's owner is its file name, so the imported job runs as the
	// account cron ran it as.
	opts.User, _ = importer.UserSpoolOwner(source)
	opts.OwnerUnknown = source == "-"
	opts.LookPath, opts.DaemonPATH = importer.LookPathIn, os.Getenv("PATH")
	if importer.AnacronOwnsPath(source) {
		opts.User = "root" // the system anacron runs every job as root
	}
	// The same names include_cron gives these jobs, so both agree on which is which.
	if suffix, qualify := importer.CronNameSuffix(source); qualify {
		opts.NameSuffix, opts.QualifyNames = suffix, true
	}
	switch {
	case systemSet:
		opts.System = systemFlag
	case importer.IsSystemCrontabPath(source):
		opts.System = true
	default:
		opts.Detect = true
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

func emitImport(stdout, stderr io.Writer, stdin *os.File, res *importer.Result, src importSource, f Flags, opts importOpts) error {
	toml := config.SchemaDirective + res.TOML()
	rep := importReport{res: res, source: src, validationErr: validateGeneratedTOML(toml)}
	if rep.validationErr != nil {
		rep.unloadable = unloadableItems(res)
	}

	// Plain stdout mode writes nothing anyway and already says so, so it keeps its
	// own epilogue.
	if opts.dryRun && (opts.write || opts.output != "") {
		return printImportPlan(stderr, rep, toml, f, opts)
	}

	// --write without -o goes to the machine-owned runwisp.d/imported.toml, wired
	// into the root config's include. -o always means a standalone file.
	if opts.write && opts.output == "" {
		return stageImport(stderr, f.CfgFile, toml, rep, opts)
	}

	if opts.output == "" {
		if _, err := io.WriteString(stdout, toml); err != nil {
			return err
		}
		printImportSummary(stderr, rep, opts, singleFileEpilogue(rep, ""))
		return unloadableErr(rep)
	}

	if err := confirmAndWrite(stderr, stdin, opts.output, toml, opts); err != nil {
		return err
	}
	printImportSummary(stderr, rep, opts, singleFileEpilogue(rep, opts.output))
	return unloadableErr(rep)
}

// unloadableErr makes a draft that doesn't load exit non-zero for scripts.
func unloadableErr(rep importReport) error {
	if rep.validationErr == nil {
		return nil
	}
	return &userFacingError{title: "the imported config won't load until the items above are fixed"}
}

// printImportPlan is --dry-run: the report a real run prints, then every file it
// would touch. rep.validationErr proves the generated content loads. Whether the
// merge loads can't be known without writing, except when the root config is
// already broken, which is reported.
func printImportPlan(stderr io.Writer, rep importReport, toml string, f Flags, opts importOpts) error {
	if opts.output != "" {
		_, err := os.Stat(opts.output)
		printImportSummary(stderr, rep, opts,
			singleFilePlanEpilogue(rep, opts.output, err == nil && !opts.force))
		return nil
	}

	layout := configedit.NewLayout(f.CfgFile)
	plan, err := configedit.PlanStage(layout, []byte(toml))
	if err != nil {
		return stageError(err, layout)
	}
	printImportSummary(stderr, rep, opts, twoTierPlanEpilogue(rep, plan, layout))
	return nil
}

// stageImport installs the import through configedit, which owns the atomic
// write. Content that doesn't load is refused before anything is written: wired
// in, it would stop every task at the next restart, and on a taken-over box cron
// is masked too.
func stageImport(stderr io.Writer, rootPath, stagingContent string, rep importReport, opts importOpts) error {
	layout := configedit.NewLayout(rootPath)
	if rep.validationErr != nil {
		printImportSummary(stderr, rep, opts, func(io.Writer, importStyles) {})
		return &userFacingError{
			title:   "the imported config would not load, so nothing was written",
			details: rep.validationErr.Error() + "\n\n" + unloadableAdvice(rep.unloadable),
		}
	}
	staged, err := configedit.Stage(configedit.StageRequest{
		Layout:  layout,
		Staging: []byte(stagingContent),
	})
	if err != nil {
		return stageError(err, layout)
	}
	printImportSummary(stderr, rep, opts, twoTierEpilogue(rep, staged, layout))
	return nil
}

// stageError translates a configedit failure. Every case here left the
// operator's config exactly as it was.
func stageError(err error, layout configedit.Layout) error {
	rootName := filepath.Base(layout.RootPath)

	if errors.Is(err, configedit.ErrIncludeNeedsManualWiring) {
		return &userFacingError{
			title: fmt.Sprintf("%s already sets a custom [daemon].include", rootName),
			details: fmt.Sprintf(
				"Add %q to that list, then run this import again. Nothing was written.",
				config.StagingIncludeGlob),
		}
	}
	if conflict, ok := errors.AsType[*configedit.ConflictError](err); ok {
		return &userFacingError{
			title:   "import conflicts with your existing config — nothing was written",
			details: conflict.Err.Error(),
		}
	}
	if preexisting, ok := errors.AsType[*configedit.PreexistingError](err); ok {
		return &userFacingError{
			title: fmt.Sprintf("%s didn't load before this import either — nothing was written", rootName),
			details: preexisting.Err.Error() +
				"\n\nThat's a pre-existing problem, not a conflict with the import. Fix it, then re-run.",
		}
	}
	return configEditError(err, layout)
}

// configEditError is the last case shared by `import --write` and `promote`: a
// filesystem failure names its file, anything else falls back to the root config.
func configEditError(err error, layout configedit.Layout) error {
	if write, ok := errors.AsType[*configedit.WriteError](err); ok {
		return &userFacingError{
			title:   fmt.Sprintf("can't write %s", write.Path),
			details: write.Err.Error(),
		}
	}
	return &userFacingError{
		title:   fmt.Sprintf("can't update %s", filepath.Base(layout.RootPath)),
		details: err.Error(),
	}
}

func confirmAndWrite(stderr io.Writer, stdin *os.File, target, toml string, opts importOpts) error {
	if _, err := os.Stat(target); err == nil && !opts.force {
		prompter := autostart.NewStdioPrompter(stdin, stderr, term.IsTerminal(int(stdin.Fd())), false)
		ok, err := prompter.Confirm(fmt.Sprintf("%s already exists. Overwrite?", target), false)
		if err != nil {
			if errors.Is(err, autostart.ErrNeedsYes) {
				return &userFacingError{
					title:   fmt.Sprintf("%s already exists", target),
					details: "Re-run with --force to overwrite it, or -o to write somewhere else.",
				}
			}
			return err
		}
		if !ok {
			return &userFacingError{title: "aborted — nothing was written"}
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	txn := configedit.New()
	txn.Write(target, []byte(toml), configedit.DefaultPerm)
	if err := txn.Apply(nil); err != nil {
		return &userFacingError{
			title:   fmt.Sprintf("can't write %s", target),
			details: err.Error(),
		}
	}
	return nil
}

// unloadableItems finds the rows whose own TOML fails to load, so the verdict
// names those and not every row that needs a look.
func unloadableItems(res *importer.Result) []importer.Item {
	var out []importer.Item
	for _, it := range res.Items() {
		if it.Name != "" && validateGeneratedTOML(config.SchemaDirective+res.BlockTOML(it.Name)) != nil {
			out = append(out, it)
		}
	}
	return out
}

func unloadableAdvice(items []importer.Item) string {
	const standalone = "or use -o FILE to get a standalone file you can edit by hand."
	if len(items) == 0 {
		return "Fix the source and re-run, " + standalone
	}
	names := make([]string, len(items))
	for i, it := range items {
		names[i] = it.Name
		if it.Source != "" && it.Source != it.Name {
			names[i] += " (" + it.Source + ")"
		}
	}
	them := textutil.Pluralize(len(items), "it", "them")
	return "Can't load: " + strings.Join(names, ", ") + ". Fix " + them + " in the source, or re-run without " + them + ", " + standalone
}

// validateGeneratedTOML goes through a temp file because config.Load works on
// paths.
func validateGeneratedTOML(toml string) error {
	dir, err := os.MkdirTemp("", "runwisp-import-*")
	if err != nil {
		return nil // can't validate; don't block the import
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "runwisp.toml")
	if err := os.WriteFile(path, []byte(toml), 0o600); err != nil {
		return nil
	}
	_, err = config.Load(path)
	return err
}
