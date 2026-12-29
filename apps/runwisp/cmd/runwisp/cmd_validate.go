// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/basepath"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/spf13/cobra"
)

type validateOpts struct {
	JSON    bool
	Explain bool
	Now     time.Time
}

var validateJSON, validateExplain, validateApp bool

var validateCmd = &cobra.Command{
	Use:   "validate",
	Short: "Validate runwisp.toml without starting anything",
	Long:  `Parses and validates the configuration file. Prints a summary on success or a structured error on failure. Useful for CI pipelines and pre-commit checks.`,
	Example: `  runwisp validate
  runwisp validate -c ./deploy/runwisp.toml
  runwisp validate --explain   # each schedule in words, with its next firings
  runwisp validate --json   # machine-readable; errors carry key/line/column`,
	RunE: func(cmd *cobra.Command, args []string) error {
		f, err := withAppDocument(flags, cmd.InOrStdin(), validateApp)
		if err != nil {
			return err
		}
		return runValidate(cmd.OutOrStdout(), f, validateOpts{JSON: validateJSON, Explain: validateExplain, Now: time.Now()})
	},
}

func init() {
	validateCmd.Flags().BoolVar(&validateExplain, "explain", false, "describe each schedule in words and list its next 3 firings in the scheduler's timezone, with DST effects marked")
	validateCmd.Flags().BoolVar(&validateJSON, "json", false, "emit a machine-readable JSON document to stdout instead of the human summary")
	validateCmd.Flags().BoolVar(&validateApp, "app", false, appFlagUsage)
}

func loadValidateConfig(f Flags) (*config.Config, error) {
	if f.ConfigDoc != nil {
		return config.LoadDocument(f.CfgFile, f.ConfigDoc)
	}
	return config.Load(f.CfgFile)
}

// errAppSuppliesConfig replaces "no runwisp.toml" when the daemon here gets its
// config from an app: the app is the one that can check it.
var errAppSuppliesConfig = errors.New("this RunWisp gets its config from an app. " +
	"Check it with the app's check command, such as `php artisan runwisp:check` or `php runwisp.php check`")

// runValidate prints a short summary to w, or returns a userFacing error. With
// opts.JSON, w gets a single validateJSONDoc either way, and a failure still
// returns the error for the exit code.
func runValidate(w io.Writer, f Flags, opts validateOpts) error {
	cfg, err := loadValidateConfig(f)
	if errors.Is(err, fs.ErrNotExist) && f.ConfigDoc == nil && connectedAppDaemon(context.Background(), f) {
		err = errAppSuppliesConfig
	}
	if err != nil {
		return validateFailure(w, f, opts, err)
	}
	basePath, err := basepath.Normalize(f.BasePath)
	if err == nil {
		err = validateExternalURLBasePath(cfg.Daemon.ExternalURL, basePath)
	}
	if err != nil {
		return validateFailure(w, f, opts, fmt.Errorf("RUNWISP_BASE_PATH: %w", err))
	}

	tasks, services := 0, 0
	for i := range cfg.Tasks {
		if cfg.Tasks[i].Kind.IsService() {
			services++
		} else {
			tasks++
		}
	}

	var schedules []scheduleJSON
	if opts.Explain {
		schedules = explainSchedules(cfg, opts.Now)
	}

	if opts.JSON {
		return writeJSON(w, validateJSONDoc{
			SchemaVersion:  jsonSchemaVersion,
			Valid:          true,
			ConfigPath:     f.CfgFile,
			Timezone:       cfg.Scheduler.Timezone,
			TimezoneSource: cfg.Scheduler.Source,
			Tasks:          tasks,
			Services:       services,
			Warnings:       messagesFromStrings(config.Warnings(cfg)),
			Errors:         []messageJSON{},
			Notes:          messagesFromStrings(validateNotes(cfg)),
			Schedules:      schedules,
		})
	}

	tz := cfg.Scheduler.Timezone
	if cfg.Scheduler.Source != "" {
		tz = fmt.Sprintf("%s (%s)", tz, cfg.Scheduler.Source)
	}

	fmt.Fprintf(w, "✓ %s is valid.\n", f.CfgFile)
	fmt.Fprintf(w, "  tasks:    %d\n", tasks)
	fmt.Fprintf(w, "  services: %d\n", services)
	fmt.Fprintf(w, "  timezone: %s\n", tz)
	printSchedules(w, schedules)
	if len(schedules) > 0 {
		fmt.Fprintln(w)
	}
	// Advisory findings the daemon would log at boot. They don't affect the exit
	// code.
	for _, warning := range config.Warnings(cfg) {
		fmt.Fprintf(w, "! %s\n", warning)
	}
	for _, note := range validateNotes(cfg) {
		fmt.Fprintf(w, "note: %s\n", note)
	}
	// Held tasks are no finding, the config is fine, so they get their own block.
	held := config.Held(cfg)
	printHeldBlock(w, held.Tasks, held.CronState)
	return nil
}

func validateFailure(w io.Writer, f Flags, opts validateOpts, err error) error {
	missing := f.ConfigDoc == nil && configMissing(f, err)
	if missing {
		err = configLoadError(f, err)
	}
	if opts.JSON {
		// An agent reads the failure from stdout; the returned error still drives a
		// non-zero exit.
		if werr := writeJSON(w, validateJSONDoc{
			SchemaVersion: jsonSchemaVersion,
			Valid:         false,
			ConfigPath:    f.CfgFile,
			Warnings:      messagesFromStrings(nil),
			Errors:        messagesFromError(err),
		}); werr != nil {
			return werr
		}
	}
	if missing {
		return err
	}
	title := fmt.Sprintf("%s is not valid", f.CfgFile)
	if errors.Is(err, errAppSuppliesConfig) {
		title = "there is no runwisp.toml to validate"
	}
	return &userFacingError{title: title, details: err.Error()}
}
