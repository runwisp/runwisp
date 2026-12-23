// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"path/filepath"
	"slices"

	"github.com/runwisp/runwisp/apps/runwisp/internal/importer"
)

// First-run cron detection, before any runwisp.toml exists. It drives the same
// resolveCronIncludes and parseCronSource as include_cron, so detection and
// live parsing can't disagree about what counts as a job.

// DefaultCronPatterns returns the include_cron patterns to offer this account.
// Root gets every system source and user spool. Anyone else gets only their own
// spool file: /etc/crontab and cron.d jobs mostly run as other users, which an
// unprivileged daemon can't become. An empty username yields nothing.
func DefaultCronPatterns(euid int, username string) []string {
	if euid == 0 {
		patterns := []string{importer.SystemCrontabPath, importer.SystemCronDirGlob(), importer.AnacrontabPath}
		for _, dir := range importer.UserSpoolDirs() {
			patterns = append(patterns, dir+"/*")
		}
		return patterns
	}
	if username == "" {
		return nil
	}
	patterns := make([]string, 0, len(importer.UserSpoolDirs()))
	for _, dir := range importer.UserSpoolDirs() {
		patterns = append(patterns, dir+"/"+username)
	}
	return patterns
}

type CronScan struct {
	Globs []string
	// Files are the crontabs that were read, even if no job in them is live.
	Files []string
	// Jobs counts the jobs across Files.
	Jobs int
	// Live is how many of Jobs would run under include_cron today.
	Live int
	// Blocked has one reason per crontab RunWisp refused outright (untrusted,
	// or owned by an account it can't become).
	Blocked []string
	// CronRefuses has one reason per crontab or line that cron itself ignores.
	// Nothing that ran is lost, but its author probably thinks it runs.
	CronRefuses []string
	// Skipped has one reason per job that would not run in a crontab RunWisp
	// did read, plus the glob hits it passed over that crond would have run.
	Skipped []string
	// Mails is true when some job runs under a MAILTO, which RunWisp ignores.
	Mails bool
	// HiddenOutput counts the jobs whose command redirects its output, so
	// their runs in RunWisp show none.
	HiddenOutput int
	// DevNullDropped counts the jobs whose trailing >/dev/null 2>&1 the
	// importer dropped, so their runs now show output cron threw away.
	DevNullDropped int
	// CronTZIgnored are the crontabs whose CRON_TZ this host's cron ignores
	// (see importer.CronFlavor). Their jobs still run; the zone has no effect.
	CronTZIgnored []string
	// Noop has one `file:line: why` per job whose own distro guard makes it do
	// nothing on this host. They count in neither Jobs nor Skipped.
	Noop []string
	// LiveJobs are the jobs counted in Live, in read order.
	LiveJobs []CronJob
}

// CronJob is one crontab line that runs under include_cron and the task it
// becomes.
type CronJob struct {
	Task string
	File string
	Line int
	Run  string
}

// ScanCronSources tallies what `[daemon] include_cron` would find once cfgPath
// exists. It never fails: a bad pattern just yields an empty CronScan, the same
// as a box with no cron.
func ScanCronSources(patterns []string, cfgPath string) CronScan {
	var scan CronScan
	if len(patterns) == 0 {
		return scan
	}
	rootDir := filepath.Dir(cfgPath)
	globs, matched, ignored, err := resolveCronIncludes(patterns, rootDir, cfgPath)
	if err != nil {
		return scan
	}
	scan.Globs = globs
	scan.Skipped = appendSkipped(scan.Skipped, ignored)

	owned := importer.Owned{}
	skipAnacron := startsAnacronHourly(matched)
	for _, path := range matched {
		res, err := parseCronSource(path, owned, skipAnacron)
		if err != nil {
			scan.addRefusal(path, err)
			continue
		}
		scan.Files = append(scan.Files, path)
		claimOwned(owned, res)
		scan.addFindings(findingsFrom(res, path), path)
		scan.Mails = scan.Mails || res.CronMails()
		scan.countJobs(res, path)
	}
	return scan
}

// addRefusal files a crontab RunWisp would not read, worded like the CronFinding
// a loaded config reports.
func (scan *CronScan) addRefusal(path string, err error) {
	if f := refusalFinding(path, err); f.Skipped {
		scan.Blocked = append(scan.Blocked, f.String())
	} else {
		scan.CronRefuses = append(scan.CronRefuses, f.String())
	}
}

// addFindings files what one read crontab had to say.
func (scan *CronScan) addFindings(findings []CronFinding, path string) {
	scan.Skipped = appendSkipped(scan.Skipped, findings)
	for _, f := range findings {
		if f.kind == importer.NoteUserColumnSuspect && !f.Skipped {
			scan.CronRefuses = append(scan.CronRefuses, f.String())
		}
	}
	if slices.ContainsFunc(findings, func(f CronFinding) bool { return f.kind == importer.NoteCronTZIgnored }) {
		scan.CronTZIgnored = append(scan.CronTZIgnored, path)
	}
}

func (scan *CronScan) countJobs(res *importer.Result, path string) {
	for _, it := range res.Items() {
		if why := it.NoopHere(); why != "" {
			scan.Noop = append(scan.Noop, fmt.Sprintf("%s:%d: %s", path, res.ListLine(it.Line), why))
			continue
		}
		if slices.ContainsFunc(it.Notes, func(n importer.Note) bool { return cronRefusesLine(n, path) }) {
			continue
		}
		scan.Jobs++
		if hasNote(it, importer.NoteOutputRedirected) {
			scan.HiddenOutput++
		}
		if hasNote(it, importer.NoteDevNullDropped) {
			scan.DevNullDropped++
		}
		if it.LiveEligible() {
			scan.Live++
			scan.LiveJobs = append(scan.LiveJobs, CronJob{Task: it.Name, File: path, Line: res.ListLine(it.Line), Run: it.Run})
		}
	}
}

func hasNote(it importer.Item, kind importer.NoteKind) bool {
	return slices.ContainsFunc(it.Notes, func(n importer.Note) bool { return n.Kind == kind })
}

// appendSkipped keeps only the findings that mean "this is not running".
func appendSkipped(reasons []string, findings []CronFinding) []string {
	for _, f := range findings {
		if f.Skipped {
			reasons = append(reasons, f.String())
		}
	}
	return reasons
}
