// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/autostart"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/configedit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/importer"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
	"golang.org/x/term"
)

func emitImport(stdout, stderr io.Writer, stdin *os.File, res *importer.Result, src importSource, f Flags, opts importOpts) error {
	// --write without -o goes to the machine-owned runwisp.d/imported.toml, wired
	// into the root config's include. -o always means a standalone file.
	staged := opts.write && opts.output == ""
	toml := config.SchemaDirective + res.TOML()
	if staged {
		toml = config.SchemaDirective + res.StagedTOML()
	}
	rep := importReport{res: res, source: src, validationErr: validateGeneratedTOML(toml)}
	if rep.validationErr != nil {
		rep.unloadable = unloadableItems(res)
	}

	// Plain stdout mode writes nothing anyway and already says so, so it keeps its
	// own epilogue.
	if opts.dryRun && (opts.write || opts.output != "") {
		return printImportPlan(stderr, rep, toml, f, opts)
	}

	if staged {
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
	printImportSummary(stderr, rep, opts, twoTierPlanEpilogue(rep, plan, layout, shutdownAdvice(rep.res, layout.RootPath)))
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
	printImportSummary(stderr, rep, opts, twoTierEpilogue(rep, staged, layout, shutdownAdvice(rep.res, layout.RootPath)))
	return nil
}

// shutdownAdvice is the [daemon] line a staged import can't write itself: without
// it the daemon's own limit cuts the imported graceful_stop short. "" when the root
// config already allows enough.
func shutdownAdvice(res *importer.Result, rootPath string) string {
	need := res.ShutdownTimeout()
	if need == 0 {
		return ""
	}
	have := config.DefaultDaemonShutdown
	if cfg, err := config.Load(rootPath); err == nil {
		have = cfg.Daemon.ShutdownTimeout
	}
	if have >= need {
		return ""
	}
	return fmt.Sprintf("Some of these may take %s to stop, and the daemon ends them after %s when it stops itself.\n"+
		"Set shutdown_timeout = \"%s\" under [daemon] in %s to give them that long.", need, have, need, filepath.Base(rootPath))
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
