// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/account"
	"github.com/runwisp/runwisp/apps/runwisp/internal/cronprobe"
	"github.com/runwisp/runwisp/apps/runwisp/internal/importer"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// `[daemon] include_cron`: crontabs read as live task sources on every load.
//
// The route is deliberately the long way round: parse with internal/importer,
// render its TOML, decode that through the ordinary parseWire. A direct path to
// model.Task would be a second answer to "what does this cron line mean". It
// also means the block `runwisp promote` writes is the one the daemon already
// runs.

// CronFinding is one thing an operator should know about a crontab RunWisp read
// live. It is re-derived every load rather than logged once: a skipped job has
// no runs, so nothing else would keep it visible.
type CronFinding struct {
	// Line is 1-based, as `crontab -l` numbers it (see
	// importer.Result.ListLine).
	File string
	Line int
	// Source is the derived name, or the raw line text when it didn't parse.
	// Task is empty when the job was skipped.
	Source string
	Task   string
	Reason string
	// Skipped means the job is not running at all, rather than running with a
	// caveat.
	Skipped bool
	// kind is unexported to keep the importer's enum off the daemon's API
	// surface.
	kind importer.NoteKind
}

func (f CronFinding) String() string {
	where := f.File
	if f.Line > 0 {
		where = fmt.Sprintf("%s:%d", f.File, f.Line)
	}
	what := f.Source
	if f.Task != "" {
		what = fmt.Sprintf("%s (task %q)", f.Source, f.Task)
	}
	return fmt.Sprintf("%s: %s \u2014 %s", where, what, f.Reason)
}

type cronMerge struct {
	// cronGlobs are the include_cron patterns, resolved. Kept apart from
	// includeGlobs because the two expand by different rules.
	cronGlobs []string
	// cronFiles are the crontabs that were read, in merge order.
	cronFiles []string
	// cronMatched also includes matches that failed to parse. Snapshot pins
	// this one, since staleness asks what the globs match.
	cronMatched []string
	// CronFindings is exported because Warnings and /api/daemon are the only
	// places a skipped job, which has no run record, can surface.
	CronFindings []CronFinding
	// cronBlocks maps each live task to the TOML that produced it. A crontab
	// has no TOML on disk, so `runwisp promote` needs these exact bytes.
	cronBlocks map[string]string
	// cronLines maps each live task to its crontab line, so `runwisp promote`
	// can check the line hasn't changed before commenting it out.
	cronLines map[string]cronLineOrigin
}

// cronLineOrigin holds the exact text the line had at load. `runwisp promote`
// refuses on any mismatch rather than trust a line number alone.
type cronLineOrigin struct {
	File string
	Line int
	Text string
}

func (m cronMerge) originSet() map[string]bool {
	set := make(map[string]bool, len(m.cronFiles))
	for _, f := range m.cronFiles {
		set[f] = true
	}
	return set
}

// mergeCronSources folds the jobs of every matched crontab into root.
// tomlMatched is what [daemon].include already claimed: one file under two
// readings is a hard error.
//
// A job RunWisp can't reproduce, or a whole file it can't read or trust, is a
// skipped finding rather than a rejected load, so one bad crontab can't take
// the rest of the config down. Every source failing at once is still an error:
// that is more likely a broken pattern.
func mergeCronSources(root *tomlConfig, patterns []string, rootDir, rootPath string,
	byName map[string]string, tomlMatched []string) (cronMerge, error) {
	if len(patterns) == 0 {
		return cronMerge{}, nil
	}

	var m cronMerge
	globs, matched, ignored, err := resolveCronIncludes(patterns, rootDir, rootPath)
	if err != nil {
		return cronMerge{}, err
	}
	m.cronGlobs = globs
	m.cronMatched = matched
	m.CronFindings = ignored
	if err := assertNoIncludeOverlap(matched, tomlMatched); err != nil {
		return cronMerge{}, err
	}

	// One namer across every source, seeded with the TOML names, so cron and
	// TOML names can't clash.
	owned := ownedFromWire(root)
	skipAnacron := startsAnacronHourly(matched)
	var refusals []error
	for _, path := range matched {
		res, err := parseCronSource(path, owned, skipAnacron)
		if err != nil {
			f := refusalFinding(path, err)
			if f.Skipped {
				refusals = append(refusals, err)
			}
			m.CronFindings = append(m.CronFindings, f)
			continue
		}
		if err := mergeCronResult(root, res, path, byName); err != nil {
			// RunWisp failed to read back TOML it generated itself. That is our bug,
			// so it stays a hard error rather than a finding about the crontab.
			return cronMerge{}, err
		}
		claimOwned(owned, res)
		m.collectBlocks(res, path)
		m.cronFiles = append(m.cronFiles, path)
		m.CronFindings = append(m.CronFindings, findingsFrom(res, path)...)
	}
	if len(m.cronFiles) == 0 && len(refusals) > 0 {
		return cronMerge{}, fmt.Errorf("daemon.include_cron: none of the %d matched cron source(s) could be read: %w",
			len(matched), errors.Join(refusals...))
	}
	return m, nil
}

// refusalFinding reports a crontab RunWisp won't read. One cron refuses too
// isn't Skipped: none of its jobs were running.
func refusalFinding(path string, err error) CronFinding {
	return CronFinding{File: path, Source: filepath.Base(path), Reason: err.Error(), Skipped: !cronRefusesToo(err)}
}

// startsAnacronHourly reports whether cron.hourly starts anacron here while
// RunWisp reads a trusted anacrontab too: every job in it would run twice.
func startsAnacronHourly(matched []string) bool {
	if !slices.ContainsFunc(matched, importer.AnacronOwnsPath) {
		return false
	}
	if _, err := cronHostStat(importer.HourlyAnacronPath); err != nil {
		return false
	}
	return assertCronFileTrusted(importer.AnacrontabPath, "root") == nil
}

// collectBlocks records the TOML and the crontab line behind every live job,
// for `runwisp promote`. The line is re-read because the importer doesn't keep
// it. If that fails the job is left out of m.cronLines, and a later promote
// refuses instead of guessing.
func (m *cronMerge) collectBlocks(res *importer.Result, path string) {
	data, _ := os.ReadFile(path)
	fileLines := splitCronLines(data)
	for _, it := range res.Items() {
		if !it.LiveEligible() {
			continue
		}
		if m.cronBlocks == nil {
			m.cronBlocks = map[string]string{}
		}
		m.cronBlocks[it.Name] = res.BlockTOML(it.Name)

		if it.Line < 1 || it.Line > len(fileLines) {
			continue
		}
		if m.cronLines == nil {
			m.cronLines = map[string]cronLineOrigin{}
		}
		m.cronLines[it.Name] = cronLineOrigin{
			File: path,
			Line: it.Line,
			Text: strings.TrimRight(fileLines[it.Line-1], "\r\n"),
		}
	}
}

// splitCronLines must count lines as the importer's bufio.Scanner does, so a
// trailing newline adds no extra line.
func splitCronLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	lines := strings.Split(string(data), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// parseCronSource refuses a crontab that isn't trustworthy to take
// daemon-privileged shell from.
func parseCronSource(path string, owned importer.Owned, skipHourlyAnacron bool) (*importer.Result, error) {
	opts := cronOptionsFor(path, owned)
	opts.SkipHourlyAnacron = skipHourlyAnacron
	parse := importer.ParseCrontab
	if importer.IsAnacrontab(path) {
		parse = importer.ParseAnacrontab
	}
	if err := assertSpoolRunnable(path, opts.User); err != nil {
		return nil, fmt.Errorf("daemon.include_cron: %w", err)
	}
	if err := assertCronFileTrusted(path, opts.User); err != nil {
		return nil, fmt.Errorf("daemon.include_cron: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read cron source %s: %w", path, err)
	}
	return parse(strings.NewReader(string(data)), opts)
}

// assertSpoolRunnable refuses a user's spool crontab the daemon can read but
// not honour. Its jobs run as that user, and only root can become another
// account; loading it anyway would run them under the wrong identity.
func assertSpoolRunnable(path, runAs string) error {
	if runAs == "" || os.Geteuid() == 0 {
		return nil
	}
	if current, err := user.Current(); err == nil && current.Username == runAs {
		// The daemon already is that account: someone running their own crontab.
		return nil
	}
	return fmt.Errorf("cron source %s holds %s's jobs, which only a root daemon can run as them; "+
		"this daemon runs as uid %d — run RunWisp as root to adopt other users' crontabs, "+
		"or point include_cron only at your own", path, runAs, os.Geteuid())
}

// cronOptionsFor decides how to read one crontab, from its path alone:
// /etc/crontab and cron.d files have a user column, a spool crontab doesn't and
// its owner is the filename. Trusting that name is only safe because
// assertCronFileTrusted requires the file to be owned by that account.
//
// Detect stays off, unlike in `runwisp import cron`: its guess about the user
// column would silently drop an ordinary line like `* * * * * echo ticked`.
//
// The host's cron flavor only applies to files the host's cron reads itself.
func cronOptionsFor(path string, owned importer.Owned) importer.CronOptions {
	spoolOwner, _ := importer.UserSpoolOwner(path)
	if importer.AnacronOwnsPath(path) {
		// The system anacron runs every job as root, so the file must be
		// root-owned.
		spoolOwner = "root"
	}
	flavor := importer.CronFlavorUnknown
	var hostStat func(string) (fs.FileInfo, error)
	if importer.CronOwnsPath(path) {
		flavor = cronFlavor()
		// Only a crontab this box's cron reads is guarded by this box's files.
		hostStat = cronHostStat
	}
	// The name depends on the source, never on how many files matched: a new
	// file in /etc/cron.d must not rename running tasks.
	suffix, qualify := importer.CronNameSuffix(path)
	return importer.CronOptions{
		Flavor:   flavor,
		HostStat: hostStat,
		System:   importer.IsSystemCrontabPath(path),
		User:     spoolOwner,
		Existing: owned,
		// Without this, `* * * * * echo hi` in /etc/cron.d would schedule "hi" as
		// user `echo`.
		UserExists:   cronUserExists,
		NameSuffix:   suffix,
		QualifyNames: qualify,
		Seed:         hostname(),
	}
}

// Vars so tests can describe another machine. Never assigned outside tests.
var cronUserExists = account.Exists

// hostname seeds the times picked from a crontab's random ranges, so hosts
// sharing one crontab don't all pick the same.
func hostname() string {
	name, _ := os.Hostname()
	return name
}

var cronHostStat = os.Stat

var cronFlavor = importer.HostCronFlavor

// mergeCronResult decodes the live half of a parse through the ordinary wire
// path and folds it into root.
func mergeCronResult(root *tomlConfig, res *importer.Result, path string, byName map[string]string) error {
	live := res.LiveTOML()
	wire, err := parseWire([]byte(live), filepath.Dir(path))
	if err != nil {
		// The crontab parsed fine, so the message must not blame it.
		return fmt.Errorf("cron source %s: RunWisp generated a config it could not read back (this is a bug): %w", path, err)
	}
	if err := recordEntryOrigins(wire, path, byName); err != nil {
		return err
	}
	mergeEntryTables(root, wire)
	return nil
}

// ownedFromWire lists the entry names a merged wire already claims, so the cron
// parse renames around them. Command and user are included because a same-named
// task that runs something else is a different job, and dropping it on the name
// alone would retire a live job.
func ownedFromWire(w *tomlConfig) importer.Owned {
	owned := make(importer.Owned, len(w.Tasks)+len(w.Services)+len(w.Compose))
	for name, t := range w.Tasks {
		owned[name] = importer.OwnedEntry{Kind: model.KindTask, Run: t.Run, User: t.User}
	}
	for name, s := range w.Services {
		owned[name] = importer.OwnedEntry{Kind: model.KindService, Run: s.Run, User: s.User}
	}
	for name := range w.Compose {
		// A compose alias has no comparable command; an empty Run never matches,
		// so it always forces a rename.
		owned[name] = importer.OwnedEntry{Kind: model.KindTask}
	}
	return owned
}

// claimOwned reserves one source's names so the next source renames around
// them. It records no command: crond runs every line of every crontab, so the
// same command in another file is still another job.
func claimOwned(owned importer.Owned, res *importer.Result) {
	for _, it := range res.Items() {
		if !it.LiveEligible() {
			continue
		}
		owned[it.Name] = importer.OwnedEntry{Kind: it.Kind}
	}
}

// findingsFrom returns every job that won't run and every caveat to act on. A
// rename is not one: names don't move between reloads, and a repeated FYI
// teaches operators to stop reading warnings.
func findingsFrom(res *importer.Result, path string) []CronFinding {
	return append(fileFindings(res, path), jobFindings(res, path)...)
}

// fileFindings reports notes about the crontab itself (MAILTO, a relative
// SHELL), which belong to no Item.
func fileFindings(res *importer.Result, path string) []CronFinding {
	var out []CronFinding
	for _, n := range res.Notes() {
		if !n.Blocking() {
			continue
		}
		reason := n.Message
		if n.Kind == importer.NoteMailto {
			// The import report carries the full explanation; a warning repeated on
			// every reload gets one line.
			reason = cronMailtoWarning
		}
		out = append(out, CronFinding{
			File:   path,
			Source: filepath.Base(path),
			Reason: reason,
			kind:   n.Kind,
		})
	}
	return out
}

const cronMailtoWarning = "sets MAILTO, but RunWisp doesn't mail job output; " +
	"to get failures by mail, add a sendmail notifier: https://docs.runwisp.com/notifications/providers/sendmail/"

func jobFindings(res *importer.Result, path string) []CronFinding {
	var out []CronFinding
	for _, it := range res.Items() {
		live := it.LiveEligible()
		for _, n := range it.Notes {
			if !worthReporting(n, live) {
				continue
			}
			f := CronFinding{File: path, Line: res.ListLine(it.Line), Source: it.Source, Reason: n.Message, Skipped: !live, kind: n.Kind}
			switch {
			case cronRefusesLine(n, path):
				f.Skipped = false
				f.Reason += " cron ignores this line for the same reason, so it isn't running today either."
			case unknownCronUser(n, path):
				f.Reason += " cron ignores the whole file because of this line, so none of its jobs run today. RunWisp runs the others."
			}
			if live {
				f.Task = it.Name
			}
			out = append(out, f)
		}
	}
	return out
}

// cronRefusesLine reports whether cron itself won't run the line a note is
// about, but runs the rest of its file. Debian's cron drops the whole file.
func cronRefusesLine(n importer.Note, path string) bool {
	return unknownCronUser(n, path) && cronFlavor() != importer.CronFlavorDebian
}

// unknownCronUser reports whether a note is about a user column in cron's own
// file that names no account on this machine, and cron ignores it for that.
func unknownCronUser(n importer.Note, path string) bool {
	return n.Kind == importer.NoteUserColumnSuspect && importer.CronOwnsPath(path) && cronFlavor() != importer.CronFlavorLenient
}

// worthReporting decides whether one job note earns a finding. A dropped job
// yields only the note that says why it dropped.
func worthReporting(n importer.Note, live bool) bool {
	return n.Blocking() && (live || n.UnsafeLive())
}

// dropAnsweredFindings removes findings the rest of the config already answers.
// Only MAILTO so far: once a notifier can deliver output, the gap is closed. It
// is re-derived every load, so removing the notifier brings the finding back.
func dropAnsweredFindings(cfg *Config) {
	if len(cfg.Notify.Notifiers) == 0 {
		return
	}
	cfg.CronFindings = slices.DeleteFunc(cfg.CronFindings, func(f CronFinding) bool {
		return f.kind == importer.NoteMailto
	})
}

// resolveCronIncludes expands the patterns against the root config dir and
// returns them with the matches in cronReadOrder and the hits passed over. No
// matches is not an error.
func resolveCronIncludes(patterns []string, rootDir, rootPath string) (globs, matched []string, ignored []CronFinding, err error) {
	rootAbs, _ := filepath.Abs(rootPath)
	seen := map[string]struct{}{}
	for _, pat := range patterns {
		abs, err := resolvePath(rootDir, pat)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("daemon.include_cron %q: %w", pat, err)
		}
		globs = append(globs, abs)
		hits, err := filepath.Glob(abs)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("daemon.include_cron %q: %w", pat, err)
		}
		if hasGlobMeta(abs) {
			if ig := unlistableDirFinding(abs); ig != nil {
				ignored = append(ignored, *ig)
			}
			hits, ignored = partitionCrondEligible(hits, ignored)
		}
		matched = appendGlobHits(matched, hits, rootAbs, seen)
	}
	slices.SortFunc(matched, cronReadOrder)
	return globs, matched, ignored, nil
}

// cronReadOrder orders matched crontabs by kind, which decides who keeps a bare
// name when two sources derive the same one: root's crontab, then /etc/crontab,
// then everything else by path. A user crontab or /etc/cron.d file carries its
// source in every name (importer.CronNameSuffix), so it rarely clashes at all.
//
// ponytail: two files of the same unqualified kind (two crontab-format files
// outside cron's own paths) still settle a clash by path order, so adding a
// lexically earlier one can take a bare name. Qualify those too if anyone
// points include_cron at several of them.
func cronReadOrder(a, b string) int {
	return cmp.Or(cmp.Compare(cronReadRank(a), cronReadRank(b)), strings.Compare(a, b))
}

func cronReadRank(path string) int {
	if owner, ok := importer.UserSpoolOwner(path); ok && owner == "root" {
		return 0
	}
	if filepath.Clean(path) == importer.SystemCrontabPath {
		return 1
	}
	return 2
}

// notRead reports a glob hit that was passed over. skipped marks one crond
// itself would run.
func notRead(path, reason string, skipped bool) CronFinding {
	return CronFinding{
		File: path, Source: filepath.Base(path), Reason: "not read as a cron source: " + reason, Skipped: skipped,
	}
}

// unlistableDirFinding reports a directory this process can't list.
// filepath.Glob returns no matches for one, exactly as for an empty directory,
// so a non-root daemon would find nothing in /var/spool/cron/crontabs and say
// nothing. crond can read it, hence Skipped.
func unlistableDirFinding(pattern string) *CronFinding {
	dir := filepath.Dir(pattern)
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return nil
	}
	if _, err := os.ReadDir(dir); err != nil {
		f := notRead(dir, fmt.Sprintf("cannot list this directory (%v); any crontabs inside are not being read", err), true)
		return &f
	}
	return nil
}

// hasGlobMeta gates the crond-eligibility filter: it applies to a glob's hits,
// never to a file the operator named outright.
func hasGlobMeta(pattern string) bool {
	return strings.ContainsAny(pattern, "*?[")
}

// partitionCrondEligible splits glob hits into the ones crond would read and
// the ones it passes over. Reading a file crond skips (`backup.dpkg-old`,
// `job.disabled`, a README) would run jobs the operator believes are off.
func partitionCrondEligible(hits []string, ignored []CronFinding) ([]string, []CronFinding) {
	kept := make([]string, 0, len(hits))
	for _, h := range hits {
		info, err := os.Lstat(h)
		switch {
		case err != nil:
			// Keep it: the read that follows reports the real error.
			kept = append(kept, h)
		case info.IsDir() || strings.HasPrefix(filepath.Base(h), "."):
			// Directories and dotfiles are normal here (Debian's
			// /var/spool/cron/crontabs, /etc/cron.d/.placeholder), so no finding.
		case !isRegularFile(h):
			// A symlink to a file counts: cron runs a root-owned one in
			// /etc/cron.d, and assertCronFileTrusted checks every link.
			ignored = append(ignored, notRead(h, "it is not a regular file", false))
		case !crondGlobEligibleName(h):
			ignored = append(ignored, ineligibleNameFinding(h))
		default:
			kept = append(kept, h)
		}
	}
	return kept, ignored
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// crondGlobEligibleName picks the naming rule for where h lives: account names
// in the two spool directories, run-parts everywhere else.
func crondGlobEligibleName(h string) bool {
	base := filepath.Base(h)
	if importer.IsSpoolCrontabDir(filepath.Dir(h)) {
		// `crontab -e` writes tmp.<pid> in the spool directory before renaming
		// it. It passes as an account name, so exclude it explicitly.
		if strings.HasPrefix(base, "tmp.") {
			return false
		}
		return importer.IsPlausibleAccountName(base)
	}
	return isCrondEligibleName(base)
}

func ineligibleNameFinding(h string) CronFinding {
	switch {
	case importer.IsSpoolCrontabDir(filepath.Dir(h)):
		return notRead(h, "crond ignores this name (not a plausible account name), so it is not part of the schedule", false)
	case importer.CronOwnsPath(h) && !hostCronIgnoresName(filepath.Base(h)):
		return notRead(h, "only names made of letters, digits, - and _ are, but this machine's cron may run it. Rename the file, or delete it if its jobs are not needed", true)
	}
	return notRead(h, "crond ignores this name (letters, digits, - and _ only), so it is not part of the schedule", false)
}

// hostCronIgnoresName reports whether this machine's cron passes over a cron.d
// file for a name isCrondEligibleName refuses. Only Debian's cron has that rule.
// cronie runs `backup.sh`, and even `job.disabled`; dcron and systemd-cron
// differ again, so for them only what none of them runs counts.
func hostCronIgnoresName(name string) bool {
	switch cronFlavor() {
	case importer.CronFlavorDebian:
		return true
	case importer.CronFlavorLenient:
		return strings.HasPrefix(name, ".")
	}
	if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "#") {
		return true
	}
	return slices.ContainsFunc([]string{"~", ".rpmsave", ".rpmorig", ".rpmnew"}, func(suffix string) bool {
		return strings.HasSuffix(name, suffix)
	})
}

// isCrondEligibleName is crond's run-parts rule: letters, digits, hyphens and
// underscores, no dots.
func isCrondEligibleName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

// assertNoIncludeOverlap rejects a file claimed by both include and
// include_cron, since the two readings produce different tasks.
func assertNoIncludeOverlap(cronMatched, tomlMatched []string) error {
	for _, f := range cronMatched {
		if slices.Contains(tomlMatched, f) {
			return fmt.Errorf("%s is matched by both daemon.include and daemon.include_cron; "+
				"a file is either RunWisp TOML or a crontab, not both", f)
		}
	}
	return nil
}

func cronSourceWarnings(cfg *Config) []string {
	var out []string
	skipped := 0
	for _, f := range cfg.CronFindings {
		if f.Skipped {
			skipped++
			out = append(out, "cron source: skipped "+f.String())
			continue
		}
		out = append(out, "cron source: "+f.String())
	}
	if skipped > 0 {
		out = append(out, fmt.Sprintf(
			"cron source: %d job(s) in your crontabs are not running \u2014 fix the lines above, "+
				"or convert them with `runwisp import cron`", skipped))
	}
	return append(out, unownedCronFilesWarning(cfg)...)
}

// CronHold is what the runtime watcher starts from: the liveness answer this
// config's holds came from, and whether it reads any crontab. If it reads none,
// no probe could change anything and the watcher doesn't start.
func CronHold(cfg *Config) (state cronprobe.State, readsCron bool) {
	if cfg == nil {
		return cronprobe.State{}, false
	}
	return cfg.cronDaemon, len(cfg.cronFiles) > 0
}

// HeldSummary lists the tasks RunWisp stood down for because the system cron
// still fires them, and in what sense cron is live. It is not a warning:
// nothing is wrong with the config.
type HeldSummary struct {
	Tasks []string
	// CronState is prose ("is running", "is enabled to start on boot"), empty
	// when nothing is held.
	CronState string
}

func (h HeldSummary) Any() bool { return len(h.Tasks) > 0 }

// Held reads the same markers the scheduler does, so the two can't disagree.
func Held(cfg *Config) HeldSummary {
	if cfg == nil || !cfg.cronDaemon.Live && !cfg.cronDaemon.AnacronLive {
		return HeldSummary{}
	}
	var names []string
	for i := range cfg.Tasks {
		if cfg.Tasks[i].HeldBy == model.HeldByCron {
			names = append(names, cfg.Tasks[i].Name)
		}
	}
	if len(names) == 0 {
		return HeldSummary{}
	}
	state := cfg.cronDaemon.State
	if !cfg.cronDaemon.Live {
		state = cfg.cronDaemon.AnacronState
	}
	return HeldSummary{Tasks: names, CronState: state}
}

// unownedCronFilesWarning covers a crontab-format file outside cron's own
// paths. It isn't held, because cron shouldn't be reading it; if a live crond
// somehow does, its jobs fire twice and RunWisp can't tell.
func unownedCronFilesWarning(cfg *Config) []string {
	if !cfg.cronDaemon.Live {
		return nil
	}
	var unowned []string
	for _, f := range cfg.cronFiles {
		if !importer.CronOwnsPath(f) {
			unowned = append(unowned, f)
		}
	}
	if len(unowned) == 0 {
		return nil
	}
	return []string{fmt.Sprintf(
		"cron source: a system cron daemon %s, and RunWisp is also running the jobs in %s — "+
			"if cron reads that file too, every one of them fires twice. RunWisp can't tell: "+
			"it isn't a path cron looks in, so those jobs are not held.",
		cfg.cronDaemon.State, strings.Join(unowned, ", "))}
}
