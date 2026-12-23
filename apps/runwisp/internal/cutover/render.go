// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package cutover

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/importer"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
)

// Render writes the plan an operator reads before approving anything. The
// install sub-lines come straight from autostart.Step.Description, never from a
// systemctl command built here.
func Render(w io.Writer, p Plan) {
	// These plans looked at nothing (see Compute) or have nothing to take over,
	// so the blocker says it all.
	if b, ok := p.FirstBlocker(); ok && (b.Kind == BlockerNeedsRoot || b.Kind == BlockerNoSystemd || b.Kind == BlockerNoCronJobs) {
		return
	}
	renderFindings(w, p)
	// A blocked plan still says what it found, but listing steps it won't run
	// would read as if it were about to.
	if p.Blocked() {
		return
	}

	if len(p.Steps) > 0 {
		fmt.Fprintln(w)
		for i, s := range p.Steps {
			renderStep(w, i+1, s)
		}
	}

	renderSettings(w, p)

	if p.MasksCron && p.pending(StepInstallService) {
		fmt.Fprintf(w, "\nNothing is destructive until RunWisp is in place: RunWisp stops and masks %s\n"+
			"only after the unit exists, and if RunWisp then fails to start, cron is unmasked and\n"+
			"restarted rather than leaving this box with no scheduler.\n", unitNames(p.Evidence.CronUnit))
	}
	if !p.MasksCron && !p.NothingToDo() {
		fmt.Fprintln(w, "\nThere is nothing to mask: this host has no cron service, so RunWisp owns these\n"+
			"jobs the moment it starts.")
	}
	if p.Evidence.Scan.Mails && !p.NothingToDo() {
		fmt.Fprintf(w, "\n%s\n", cronMailStops)
	}
	renderOutputNotes(w, p)
}

// renderOutputNotes says what happens to the output of jobs that redirect it, so
// an operator doesn't learn it from an empty run.
func renderOutputNotes(w io.Writer, p Plan) {
	if p.NothingToDo() {
		return
	}
	if n := p.Evidence.Scan.DevNullDropped; n > 0 {
		fmt.Fprintf(w, "\n%s output to /dev/null so cron would not mail it. RunWisp sends no\n"+
			"mail, so it drops that redirect and the run's log shows the output.\n",
			textutil.Count(n, "job sent its", "jobs sent their"))
	}
	if n := p.Evidence.Scan.HiddenOutput; n > 0 {
		fmt.Fprintf(w, "\n%s output (to a log file, say), so %s in RunWisp\n"+
			"won't show it. To see it in RunWisp, remove the redirect from the crontab line,\n"+
			"then run %s.\n",
			textutil.Count(n, "job still redirects its", "jobs still redirect their"),
			textutil.Pluralize(n, "its runs", "their runs"), p.ReloadCommand)
	}
}

// cronMailStops is shown for crontabs that set MAILTO. RunWisp sends no such
// mail, and an operator may rely on it to hear of failures.
const cronMailStops = "Cron mail stops: a crontab sets MAILTO, and RunWisp does not send that mail.\n" +
	"To hear about failures, set up notifications: " + notificationsDocs

const notificationsDocs = "https://docs.runwisp.com/notifications/"

// renderFindings prints what the machine scan found, even on a blocked plan.
func renderFindings(w io.Writer, p Plan) {
	ev := p.Evidence
	if ev.CronUnit != "" && ev.CronActive {
		fmt.Fprintf(w, "RunWisp is taking over from %s.\n\n", unitNames(ev.CronUnit))
	}

	switch {
	case ev.Scan.Jobs > 0:
		fmt.Fprintf(w, "Found %s on this box:\n", textutil.Count(ev.Scan.Jobs, "cron job", "cron jobs"))
		if len(ev.Scan.LiveJobs) == 0 {
			fmt.Fprintf(w, "  %s\n", strings.Join(ev.Sources, ", "))
		}
		renderJobs(w, ev.Scan.LiveJobs)
		if skipped := ev.Scan.Jobs - ev.Scan.Live; skipped > 0 {
			fmt.Fprintf(w, "  (%d of them %s a fix first and would not run)\n", skipped, textutil.Pluralize(skipped, "needs", "need"))
		}
		if ev.Scan.Live > 0 && !p.NothingToDo() {
			fmt.Fprintln(w, "  A run that would overlap the previous one now waits for it instead of\n"+
				"  starting alongside it, as cron did (on_overlap = \"queue\").")
		}
		if tz := ev.Scan.CronTZIgnored; len(tz) > 0 {
			fmt.Fprintf(w, "  (CRON_TZ in %s is ignored, as this host's cron ignores it)\n",
				JoinSources(DescribeSources(tz)))
		}
	case len(ev.ReadFiles) > 0:
		fmt.Fprintf(w, "RunWisp already reads %s.\n", strings.Join(DescribeSources(ev.ReadFiles), ", "))
	default:
		fmt.Fprintln(w, "No cron jobs found on this box.")
	}
	if noop := ev.Scan.Noop; len(noop) > 0 {
		fmt.Fprintf(w, "Left out %s that %s nothing on this box:\n  %s\n",
			textutil.Count(len(noop), "job", "jobs"), textutil.Pluralize(len(noop), "does", "do"),
			strings.Join(noop, "\n  "))
	}
	if refuses := ev.Scan.CronRefuses; len(refuses) > 0 {
		fmt.Fprintf(w, "Cron ignores these, and so does RunWisp:\n  %s\n", strings.Join(refuses, "\n  "))
	}
}

const planWidth = 80

// minCommandWidth keeps a recognizable start of the command when a long name or
// path leaves no room for it within planWidth.
const minCommandWidth = 20

// renderJobs lists each job as `name  ← file:line  command`, aligned, with the
// command cut to fit planWidth.
func renderJobs(w io.Writer, jobs []config.CronJob) {
	nameW, fromW := 0, 0
	from := make([]string, len(jobs))
	for i, j := range jobs {
		from[i] = fmt.Sprintf("%s:%d", j.File, j.Line)
		nameW = max(nameW, utf8.RuneCountInString(j.Task))
		fromW = max(fromW, utf8.RuneCountInString(from[i]))
	}
	const gaps = 8 // the columns' indent, spacing and "← ", in runes
	cmdW := max(minCommandWidth, planWidth-nameW-fromW-gaps)
	for i, j := range jobs {
		fmt.Fprintf(w, "  %-*s  ← %-*s  %s\n", nameW, j.Task, fromW, from[i], truncate(strings.Join(strings.Fields(j.Run), " "), cmdW))
	}
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// unitNames renders space-separated units as prose: "cron.service, anacron.timer
// and anacron.service".
func unitNames(units string) string {
	return textutil.JoinAnd(strings.Fields(units))
}

// renderStep writes one numbered step, with autostart's sub-steps nested under
// the install. A satisfied step is marked rather than dropped, so "already done"
// can't be mistaken for "not going to happen".
func renderStep(w io.Writer, n int, s Step) {
	marker := fmt.Sprintf("%2d.", n)
	if s.Satisfied {
		marker = "  ✓"
	}
	fmt.Fprintf(w, "%s %s\n", marker, s.Detail)

	for _, sub := range s.Install.Steps {
		fmt.Fprintf(w, "       %s\n", sub.Description)
	}
}

// renderSettings shows what would be baked into the unit. Skipped when the
// install is already satisfied, as nothing would change.
func renderSettings(w io.Writer, p Plan) {
	if !p.pending(StepInstallService) {
		return
	}
	fmt.Fprintf(w, "\nResolved settings:\n"+
		"  Binary:    %s\n"+
		"  Config:    %s\n"+
		"  Data dir:  %s\n"+
		"  Host:      %s\n"+
		"  Port:      %d\n",
		p.Opts.Binary, p.Opts.Config, p.Opts.DataDir, p.Opts.Host, p.Opts.Port)
}

// PromptQuestion names the unit being retired, so the operator never approves a
// bare "Proceed?" before cron stops.
func PromptQuestion(p Plan) string {
	if !p.pending(StepInstallService) && p.Evidence.DaemonStale {
		return "Reload RunWisp?"
	}
	if p.MasksCron {
		return fmt.Sprintf("Take over from %s?", unitNames(p.Evidence.CronUnit))
	}
	return "Install RunWisp as a system service and read these crontabs?"
}

// DescribeOffer is the first-run prompt body. It states every effect, boot
// persistence included: masking cron for a daemon that dies with the terminal
// would leave nothing firing at all.
func DescribeOffer(p Plan) string {
	mail := ""
	if p.Evidence.Scan.Mails {
		mail = "  · stop cron's MAILTO mail; RunWisp sends none (notifications:\n" +
			"    " + notificationsDocs + ")\n"
	}
	return fmt.Sprintf(`
RunWisp can take over from cron. It will:
  · read %s as RunWisp tasks (nothing rewritten; crontab -e still works, then runwisp reload)
  · install itself as a system service, so it starts on boot
  · stop and mask %s, so nothing fires twice
%s
Take over from cron?`, JoinSources(p.Evidence.Sources), unitNames(p.Evidence.CronUnit), mail)
}

// DescribeSources renders cron files as a short list: files under a cron.d
// directory collapse to the directory, and a spool file names its owner.
func DescribeSources(files []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, f := range files {
		switch {
		case f == importer.SystemCrontabPath:
			add(f)
		case importer.IsSystemCrontabPath(f):
			add(filepath.Dir(f))
		default:
			if owner, ok := importer.UserSpoolOwner(f); ok {
				add(owner + "'s crontab")
			} else {
				add(f)
			}
		}
	}
	return out
}

// JoinSources renders DescribeSources' output as prose.
func JoinSources(sources []string) string {
	if len(sources) == 0 {
		return "your crontabs"
	}
	return textutil.JoinAnd(sources)
}
