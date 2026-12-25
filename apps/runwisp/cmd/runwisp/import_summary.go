// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/configedit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/importer"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

// This file owns how an import reads. Every row the parser opened has to reach
// this output, or a job would be dropped silently. The layout itself lives in
// import_report.go.

type importStyles struct {
	ok, changed, attn, dim lipgloss.Style
}

// newImportStyles uses uikit's terminal shades, which read on a light or a dark
// terminal without probing it.
func newImportStyles() importStyles {
	return importStyles{
		ok:      lipgloss.NewStyle().Foreground(uikit.ColorTermSuccess),
		changed: lipgloss.NewStyle().Foreground(uikit.ColorTermAccent),
		attn:    lipgloss.NewStyle().Bold(true).Foreground(uikit.ColorTermWarning),
		dim:     lipgloss.NewStyle().Faint(true),
	}
}

// importSource is what an import read from: its label, and the advice for
// retiring it.
type importSource struct {
	label string
	// stillRuns warns that importing did not disable the source, so until the
	// operator turns it off both schedulers run the same jobs. It takes the result to
	// name the exact units.
	stillRuns func(*importer.Result) []string
}

func fixedLines(lines ...string) func(*importer.Result) []string {
	return func(*importer.Result) []string { return lines }
}

var (
	sourceCrontab = importSource{
		label: "crontab",
		stillRuns: fixedLines(
			"cron still runs these jobs. Comment them out (`crontab -e`, or move the",
			"file out of /etc/cron.d; in a container, drop cron from the CMD) before",
			"RunWisp runs them, or each one runs twice.",
		),
	}
	sourceAnacrontab = importSource{
		label: "anacrontab",
		stillRuns: fixedLines(
			"anacron still runs these jobs. Retire it (`runwisp takeover` does, or",
			"`systemctl mask --now anacron.timer anacron.service`) before RunWisp runs",
			"them, or each one runs twice.",
		),
	}
	sourceSupervisord = importSource{
		label: "supervisord config",
		stillRuns: fixedLines(
			"supervisord still manages these programs. Stop them there before RunWisp",
			"runs them, or each one runs twice.",
		),
	}
	sourceOfelia = importSource{
		label: "Ofelia config",
		stillRuns: fixedLines(
			"Ofelia still runs these jobs. Stop it (`docker compose stop ofelia`) before",
			"RunWisp runs them, or each one runs twice.",
		),
	}
	sourceSystemd = importSource{label: "systemd units", stillRuns: systemdStillRuns}
	sourcePM2     = importSource{label: "PM2 apps", stillRuns: pm2StillRuns}
)

// pm2StillRuns names the apps to delete. --force, because `pm2 save` keeps the old
// list when none are left.
func pm2StillRuns(res *importer.Result) []string {
	var apps []string
	for _, it := range res.Items() {
		if name := textutil.ShellWord(it.Source); it.Name != "" && !slices.Contains(apps, name) {
			apps = append(apps, name)
		}
	}
	return []string{
		"PM2 still runs these apps. Delete them there before RunWisp runs them, or",
		"each one runs twice:",
		"  pm2 delete " + strings.Join(apps, " ") + " && pm2 save --force",
	}
}

// systemdStillRuns names the units to disable: the timer for a timer import,
// since its service is static and can't be disabled, else the service. A unit
// read from stdin has no name to give.
func systemdStillRuns(res *importer.Result) []string {
	var units []string
	for _, it := range res.Items() {
		if it.Name != "" && (strings.HasSuffix(it.Source, ".timer") || strings.HasSuffix(it.Source, ".service")) {
			units = append(units, it.Source)
		}
	}
	if len(units) == 0 {
		units = []string{"<unit>"}
	}
	return []string{
		"systemd still runs these units. Disable them before RunWisp runs them, or",
		"each one runs twice:",
		"  sudo systemctl disable --now " + strings.Join(units, " "),
	}
}

// validationErr is why the generated config doesn't load, nil when it does.
type importReport struct {
	res           *importer.Result
	source        importSource
	validationErr error
	// unloadable are the rows whose own TOML fails to load. Empty with validationErr
	// set means no single row is to blame.
	unloadable []importer.Item
}

// writeStillRuns prints the "old scheduler is still running these" warning, but
// not for an invalid config or an empty import, where RunWisp would run nothing.
func (rep importReport) writeStillRuns(w io.Writer, st importStyles) {
	tasks, services := rep.emitted()
	if rep.validationErr != nil || tasks+services == 0 || rep.source.stillRuns == nil {
		return
	}
	lines := rep.source.stillRuns(rep.res)
	fmt.Fprintln(w)
	fmt.Fprintf(w, "%s %s\n", st.attn.Render("!"), lines[0])
	for _, line := range lines[1:] {
		fmt.Fprintf(w, "  %s\n", line)
	}
}

// emitted counts the tasks and services that landed in a file, without skipped
// jobs.
func (rep importReport) emitted() (tasks, services int) {
	t := rep.res.Tally()
	return t.Tasks, t.Services
}

// writeLoadError prints config.Load's own error, unless the verdict already named
// the rows to blame.
func (rep importReport) writeLoadError(w io.Writer, st importStyles) bool {
	if rep.validationErr == nil || len(rep.unloadable) > 0 {
		return false
	}
	fmt.Fprintf(w, "%s the generated config didn't validate yet:\n  %s\n",
		st.attn.Render("!"), rep.validationErr.Error())
	return true
}

// printImportSummary writes the counts, rows, notes and verdict to stderr, then
// the epilogue for how the import was delivered. --quiet still names the jobs
// that need a fix, as scripts use it and a config that won't load must not pass
// silently.
func printImportSummary(w io.Writer, rep importReport, opts importOpts, epilogue func(io.Writer, importStyles)) {
	width := terminalWidth(w)
	w = colorprofile.NewWriter(w, os.Environ())
	st := newImportStyles()
	items := rep.res.Items()

	if opts.quiet {
		if rep.res.Tally().Blocked == 0 && rep.validationErr == nil {
			return
		}
		items = onlyBlocking(items)
	} else {
		fmt.Fprintf(w, "\nImported %s → %s\n", rep.source.label, pluralizeCounts(rep.emitted()))
	}

	lay := newItemLayout(items, width)
	for _, it := range items {
		writeLines(w, importItemLines(it, lay, st))
	}
	if !opts.quiet {
		writeLines(w, importNoteLines(rep.res.Notes(), width, st))
	}
	if footer := importFooterLine(rep.res, rep.unloadable); footer != "" {
		fmt.Fprintln(w)
		fmt.Fprintln(w, footer)
	}

	fmt.Fprintln(w)
	epilogue(w, st)
}

func writeLines(w io.Writer, lines []string) {
	for _, line := range lines {
		fmt.Fprintln(w, line)
	}
}

// singleFileEpilogue reports a standalone import: stdout (target "") or -o. The
// daemon loads neither yet, so both point at `runwisp validate`.
func singleFileEpilogue(rep importReport, target string) func(io.Writer, importStyles) {
	return func(w io.Writer, st importStyles) {
		if rep.validationErr != nil {
			if rep.writeLoadError(w, st) {
				fmt.Fprintln(w, "Fix that, then re-run `runwisp validate`.")
			} else {
				fmt.Fprintln(w, "Fix the items above, then re-run `runwisp validate`.")
			}
			return
		}
		if target != "" {
			fmt.Fprintf(w, "Wrote %s. Review it, then run `runwisp validate`.\n", target)
		} else {
			fmt.Fprintln(w, "Review the TOML above, save it as runwisp.toml, then run `runwisp validate`.")
		}
		rep.writeStillRuns(w, st)
	}
}

// wiringMood is the tense of the two-tier epilogues: what a write did, or what a
// dry run would do.
type wiringMood struct {
	created string // RootCreated: two format args, root path then glob
	wired   string // RootWired: same two
}

var (
	moodDid   = wiringMood{created: "Created %s and wired it to load %s.", wired: "Wired %s to load %s."}
	moodWould = wiringMood{created: "Would create %s and wire it to load %s.", wired: "Would wire %s to load %s."}
)

// line phrases one root outcome. RootAlreadyIncluded reads the same in both moods.
func (m wiringMood) line(outcome configedit.RootOutcome, rootPath string) string {
	glob := config.StagingIncludeGlob
	switch outcome {
	case configedit.RootCreated:
		return fmt.Sprintf(m.created, rootPath, glob)
	case configedit.RootWired:
		return fmt.Sprintf(m.wired, rootPath, glob)
	default:
		return fmt.Sprintf("%s already loads %s.", rootPath, glob)
	}
}

func twoTierEpilogue(rep importReport, staged configedit.StageResult, layout configedit.Layout) func(io.Writer, importStyles) {
	return func(w io.Writer, st importStyles) {
		fmt.Fprintf(w, "Staged %s in %s\n", pluralizeCounts(rep.emitted()), staged.StagingPath)
		writeStagingMerge(w, staged, false)
		fmt.Fprintln(w, moodDid.line(staged.Root, layout.RootPath))

		fmt.Fprintln(w)
		fmt.Fprintf(w, "Validated — the daemon loads these on next start or `runwisp reload`.\n")
		rep.writeStillRuns(w, st)
		fmt.Fprintln(w)
		fmt.Fprintf(w, "They show as %s: imported, not yet native. Graduate one into\n", st.dim.Render("staged"))
		fmt.Fprintf(w, "%s when you want to own it:\n", filepath.Base(layout.RootPath))
		fmt.Fprintln(w, "  runwisp promote <name>")
	}
}

// writeStagingMerge says whether entries staged by earlier imports were kept, or
// replaced because this import uses their name.
func writeStagingMerge(w io.Writer, res configedit.StageResult, dryRun bool) {
	kept, replaced := "Kept", "Replaced"
	if dryRun {
		kept, replaced = "Would keep", "Would replace"
	}
	if len(res.Kept) > 0 {
		fmt.Fprintf(w, "%s %s from earlier imports: %s. Delete a block from %s to drop it.\n",
			kept, textutil.Count(len(res.Kept), "entry", "entries"), strings.Join(res.Kept, ", "),
			filepath.Base(res.StagingPath))
	}
	if len(res.Replaced) > 0 {
		fmt.Fprintf(w, "%s the staged copy of %s.\n", replaced, strings.Join(res.Replaced, ", "))
	}
}

// singleFilePlanEpilogue is --dry-run for -o. An existing target is no error
// here, but it does say that a real run needs --force.
func singleFilePlanEpilogue(rep importReport, target string, wouldOverwrite bool) func(io.Writer, importStyles) {
	return func(w io.Writer, st importStyles) {
		if wouldOverwrite {
			fmt.Fprintf(w, "Would overwrite %s — a real run needs --force (or -o elsewhere).\n", target)
		} else {
			fmt.Fprintf(w, "Would write %s.\n", target)
		}
		planTail(w, st, rep)
	}
}

func twoTierPlanEpilogue(rep importReport, plan configedit.StageResult, layout configedit.Layout) func(io.Writer, importStyles) {
	return func(w io.Writer, st importStyles) {
		fmt.Fprintf(w, "Would stage %s in %s\n", pluralizeCounts(rep.emitted()), plan.StagingPath)
		writeStagingMerge(w, plan, true)
		fmt.Fprintln(w, moodWould.line(plan.Root, layout.RootPath))

		if plan.PreLoadErr != nil {
			// A real run refuses on this too, so saying it here saves a round trip.
			fmt.Fprintln(w)
			fmt.Fprintf(w, "%s %s doesn't load as it stands, so a real run would refuse:\n  %s\n",
				st.attn.Render("!"), filepath.Base(layout.RootPath), plan.PreLoadErr.Error())
		} else if rep.validationErr == nil {
			// Name the one thing a dry run can't check: proving the merge loads would mean
			// writing both files.
			fmt.Fprintln(w)
			fmt.Fprintln(w, "Not checked: whether these merge with the tasks you already have.")
			fmt.Fprintln(w, "A real run checks that, and rolls both files back if it fails.")
		}
		planTail(w, st, rep)
	}
}

// planTail prints the validation error, unless the rows explained it, and says
// that nothing was written.
func planTail(w io.Writer, st importStyles, rep importReport) {
	if rep.validationErr != nil && len(rep.unloadable) == 0 {
		fmt.Fprintln(w)
		rep.writeLoadError(w, st)
	}
	rep.writeStillRuns(w, st)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Nothing was written.")
}

func pluralizeCounts(tasks, services int) string {
	var parts []string
	if tasks > 0 {
		parts = append(parts, textutil.Count(tasks, "task", "tasks"))
	}
	if services > 0 {
		parts = append(parts, textutil.Count(services, "service", "services"))
	}
	if len(parts) == 0 {
		return "nothing"
	}
	return strings.Join(parts, ", ")
}
