// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"cmp"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"log/slog"

	"github.com/runwisp/runwisp/apps/runwisp/internal/clilog"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/datadir"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/version"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

type Flags struct {
	CfgFile string
	// ConfigDoc is the config an app supplied on stdin (`--app`), used instead of
	// CfgFile. Nil means CfgFile is the config.
	ConfigDoc []byte
	DataDir   string
	Socket    string
	Host      string
	Port      int
	BasePath  string
	// NoHTTP is `daemon --no-http`: serve only the control socket.
	NoHTTP bool
	// Throwaway marks the demo: shutdown kills every run at once.
	Throwaway bool

	// Raw flag values; PersistentPreRunE resolves them with their env fallbacks into
	// LogLevel and LogFormat.
	logLevelRaw  string
	logFormatRaw string

	// PathArgs repeats the path flags given on the command line (" --data /srv/rw"),
	// so a command suggested to the user reaches the same daemon.
	PathArgs string

	LogLevel  slog.Level
	LogFormat clilog.Format
}

func (f Flags) DBPath() string {
	return datadir.DBPath(f.DataDir)
}

func (f Flags) LogDir() string {
	return filepath.Join(f.DataDir, "logs")
}

var flags Flags

var rootCmd = &cobra.Command{
	Use:   "runwisp",
	Short: "RunWisp — lightweight cron daemon with a web UI",
	Long: `RunWisp is a standalone cron daemon and process supervisor with a web UI and a terminal UI.

Tasks are defined in runwisp.toml (the sole source of truth). Machine-readable
surfaces for scripts and AI agents:
  runwisp schema           JSON Schema for runwisp.toml (also at ` + config.SchemaURL + `)
  runwisp validate --json  validate a config; errors carry key/line/column
  runwisp run <t> --json   run a task and print its outcome as JSON
  runwisp runs --json      past runs, filtered and sorted
  runwisp logs <t> --grep  search the output of every kept run
  runwisp status --json    daemon + task snapshot as JSON
  runwisp mcp              MCP server for AI apps without a shell
  runwisp openapi          the REST API's OpenAPI 3.1 spec
On a box that already runs cron: runwisp takeover retires cron and adopts its jobs.
Machine-readable reference for agents: https://docs.runwisp.com/llms.txt`,
	Version: version.Version,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runDefault(cmd.Context(), flags)
	},
	SilenceUsage:  true,
	SilenceErrors: true,
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		return resolveFlags(cmd)
	},
}

// resolveFlags finalizes the global flags. It doesn't create the data dir: only
// what writes to it does, so `list` or `status` leaves no .runwisp behind.
func resolveFlags(cmd *cobra.Command) error {
	if err := resolveLogConfig(); err != nil {
		return err
	}
	if err := resolvePortConfig(cmd); err != nil {
		return err
	}
	flags.PathArgs = pathArgs(cmd)
	// By path: naming the command variables here would be an initialization cycle.
	path := cmd.CommandPath()
	resolvePathDefaults(os.Geteuid(), path == "runwisp service install" || path == "runwisp takeover")
	return nil
}

func pathArgs(cmd *cobra.Command) string {
	var b strings.Builder
	for _, name := range []string{"config", "data", "socket"} {
		if flag := cmd.Flag(name); flag != nil && flag.Changed {
			b.WriteString(" --" + name + " " + textutil.ShellWord(flag.Value.String()))
		}
	}
	return b.String()
}

func init() {
	// A sane setup for anything logged before flags are parsed.
	configureLogs(clilog.Options{Level: slog.LevelInfo, Format: clilog.FormatAuto})

	// "" lets PersistentPreRunE tell an unset flag from one set to the default. Cobra
	// evaluates defaults in init(), too early for the euid and env, so the real
	// default is filled in there.
	rootCmd.PersistentFlags().StringVarP(&flags.CfgFile, "config", "c", "", "path to configuration file (default: the installed service's, else ./runwisp.toml, or /etc/runwisp/runwisp.toml as root; env: RUNWISP_CONFIG)")
	rootCmd.PersistentFlags().StringVar(&flags.DataDir, "data", "", "directory for all persistent data (default: the installed service's, else ./.runwisp, or /var/lib/runwisp as root; env: RUNWISP_DATA)")
	rootCmd.PersistentFlags().StringVar(&flags.Socket, "socket", os.Getenv("RUNWISP_SOCKET"), "control socket path; daemon binds it, CLI connects to it (default: <data>/runwisp.sock; env: RUNWISP_SOCKET)")
	rootCmd.PersistentFlags().IntVarP(&flags.Port, "port", "p", 9477, "HTTP server port (env: RUNWISP_PORT)")
	rootCmd.PersistentFlags().StringVar(&flags.Host, "host", cmp.Or(os.Getenv("RUNWISP_HOST"), "127.0.0.1"), "HTTP server bind address (use 0.0.0.0 to listen on all interfaces) (env: RUNWISP_HOST)")
	rootCmd.PersistentFlags().StringVar(&flags.BasePath, "base-path", os.Getenv("RUNWISP_BASE_PATH"), "public URL path prefix for the Web UI and API, e.g. /runwisp (env: RUNWISP_BASE_PATH)")
	rootCmd.PersistentFlags().StringVar(&flags.logLevelRaw, "log-level", "", "log verbosity: debug, info, warn, error (env: RUNWISP_LOG_LEVEL)")
	rootCmd.PersistentFlags().StringVar(&flags.logFormatRaw, "log-format", "", "log format: auto, text, json (env: RUNWISP_LOG_FORMAT)")

	addNoHTTPFlag(rootCmd)

	rootCmd.AddCommand(
		daemonCmd, stationCmd, tuiCmd, validateCmd, sdkCronCmd, importCmd,
		promoteCmd, listCmd, runCmd, runsCmd, statusCmd, logsCmd, startCmd,
		stopCmd, restartCmd, pauseCmd, resumeCmd, reloadCmd, passwordCmd,
		openapiCmd, schemaCmd, serviceCmd, takeoverCmd, demoCmd, upgradeCmd,
		mcpCmd,
	)

	installAgentHelpPointer(rootCmd, func() bool { return term.IsTerminal(int(os.Stdout.Fd())) })
	hideDemoPathFlags(demoCmd)
}

// installAgentHelpPointer appends the machine-readable docs pointer to every
// subcommand's --help when piped. It hooks the root's children because
// fang.Execute replaces the root help func, and resolves that func at call time
// to wrap whatever fang installed.
func installAgentHelpPointer(root *cobra.Command, isTTY func() bool) {
	for _, sub := range root.Commands() {
		sub.SetHelpFunc(func(cmd *cobra.Command, args []string) {
			cmd.Root().HelpFunc()(cmd, args)
			writeAgentHelpPointer(cmd.OutOrStdout(), isTTY())
		})
	}
}

func writeAgentHelpPointer(w io.Writer, isTTY bool) {
	if isTTY {
		return
	}
	fmt.Fprintln(w, "\nAI agent? Machine-readable reference: https://docs.runwisp.com/llms.txt")
}

// resolveLogConfig resolves the log flags with their env fallbacks (flags win)
// and installs a non-daemon slog handler; the daemon reconfigures it later. An
// unknown value is an error, not a silent fallback.
func resolveLogConfig() error {
	level, err := clilog.ParseLevel(cmp.Or(flags.logLevelRaw, os.Getenv("RUNWISP_LOG_LEVEL")))
	if err != nil {
		return &userFacingError{title: err.Error()}
	}
	format, err := clilog.ParseFormat(cmp.Or(flags.logFormatRaw, os.Getenv("RUNWISP_LOG_FORMAT")))
	if err != nil {
		return &userFacingError{title: err.Error()}
	}

	flags.LogLevel = level
	flags.LogFormat = format
	configureLogs(clilog.Options{Level: level, Format: format})
	return nil
}

// resolvePortConfig reads RUNWISP_PORT only when --port wasn't passed. A malformed
// value is a startup error.
func resolvePortConfig(cmd *cobra.Command) error {
	if cmd.Flags().Changed("port") {
		return nil
	}
	raw := strings.TrimSpace(os.Getenv("RUNWISP_PORT"))
	if raw == "" {
		return nil
	}
	port, err := strconv.Atoi(raw)
	if err != nil || port <= 0 || port > 65535 {
		return &userFacingError{title: fmt.Sprintf("RUNWISP_PORT must be a valid port number (got %q)", raw)}
	}
	flags.Port = port
	return nil
}

// resolveDefaultPath takes euid as a parameter so tests can describe another
// machine.
func resolveDefaultPath(env, rootDefault, userDefault string, euid int) string {
	if env != "" {
		return env
	}
	if euid == 0 {
		return rootDefault
	}
	return userDefault
}

func defaultConfigPath(euid int, env string) string {
	return resolveDefaultPath(env, systemConfigFile, "runwisp.toml", euid)
}

func defaultDataDir(euid int, env string) string {
	return resolveDefaultPath(env, "/var/lib/runwisp", ".runwisp", euid)
}

// addNoHTTPFlag is local, not persistent: only a command that runs the daemon can
// act on --no-http.
func addNoHTTPFlag(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&flags.NoHTTP, "no-http", false, "don't open the HTTP port (no Web UI or remote API); the TUI and CLI still work over the control socket")
}
