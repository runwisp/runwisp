// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package configedit

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
)

// The crontab half of promoting a cron-sourced task: comment out its source line,
// so cron stops firing the job RunWisp now owns. Commented rather than deleted,
// so the operator can see it and undo it.
//
// Every line is checked byte for byte against the file right before the
// rewrite, and one mismatch refuses the whole batch.

// CronCommentOut is one crontab line a promotion comments out. Text is the
// original line.
type CronCommentOut struct {
	Name string
	File string
	Line int
	Text string
}

// CronSourceMismatchError reports that a task's recorded crontab line changed,
// moved or was never captured. Nothing is written for any task in the batch,
// because a stale line number could hit the wrong job.
type CronSourceMismatchError struct {
	Name, File, Reason string
	Line               int
}

func (e *CronSourceMismatchError) Error() string {
	if e.File == "" {
		return fmt.Sprintf("task %q: %s", e.Name, e.Reason)
	}
	return fmt.Sprintf("%s:%d (task %q): %s", e.File, e.Line, e.Name, e.Reason)
}

// PlanCronCommentOuts returns the lines to comment out and the new content of
// each affected file. Each file is read once, and the lines are verified against
// the same bytes that are rewritten. Names must be cron-sourced.
func PlanCronCommentOuts(names []string, cfg *config.Config, rootPath string) ([]CronCommentOut, map[string][]byte, error) {
	if len(names) == 0 {
		return nil, nil, nil
	}
	if abs, err := filepath.Abs(rootPath); err == nil {
		rootPath = abs
	}

	byFile, order, outs, err := groupCronTargets(names, cfg)
	if err != nil {
		return nil, nil, err
	}
	edits := make(map[string][]byte, len(order))
	for _, file := range order {
		data, err := commentOutFile(file, byFile[file], rootPath)
		if err != nil {
			return nil, nil, err
		}
		edits[file] = data
	}
	return outs, edits, nil
}

// groupCronTargets buckets the targets by file, in first-seen order. outs is
// the flat list in names order.
func groupCronTargets(names []string, cfg *config.Config) (map[string][]CronCommentOut, []string, []CronCommentOut, error) {
	byFile := map[string][]CronCommentOut{}
	var order []string
	var outs []CronCommentOut
	for _, name := range names {
		file, line, text, ok := cfg.CronSourceLine(name)
		if !ok {
			return nil, nil, nil, &CronSourceMismatchError{
				Name:   name,
				Reason: "RunWisp has no recorded crontab line for it, so promote can't say which line to comment out",
			}
		}
		if _, seen := byFile[file]; !seen {
			order = append(order, file)
		}
		out := CronCommentOut{Name: name, File: file, Line: line, Text: text}
		byFile[file] = append(byFile[file], out)
		outs = append(outs, out)
	}
	return byFile, order, outs, nil
}

func commentOutFile(file string, targets []CronCommentOut, rootPath string) ([]byte, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		t := targets[0]
		return nil, &CronSourceMismatchError{Name: t.Name, File: file, Line: t.Line,
			Reason: fmt.Sprintf("cannot read it anymore: %v", err)}
	}
	lines := slices.Collect(strings.Lines(string(data)))
	drop := make(map[int]bool, len(targets))
	for _, t := range targets {
		if err := verifyCronTarget(lines, t); err != nil {
			return nil, err
		}
		drop[t.Line] = true
	}
	return commentOutCronLines(lines, drop, rootPath), nil
}

func verifyCronTarget(lines []string, t CronCommentOut) error {
	if t.Line < 1 || t.Line > len(lines) {
		return &CronSourceMismatchError{Name: t.Name, File: t.File, Line: t.Line,
			Reason: fmt.Sprintf("it now has %d line(s), so line %d no longer exists", len(lines), t.Line)}
	}
	if got := strings.TrimRight(lines[t.Line-1], "\r\n"); got != t.Text {
		return &CronSourceMismatchError{Name: t.Name, File: t.File, Line: t.Line,
			Reason: fmt.Sprintf("that line changed since it was read (was %q, now %q)", t.Text, got)}
	}
	return nil
}

// commentOutCronLines prefixes each line in drop with '#' and puts a pointer to
// runwisp.toml above it. Every other byte stays, line terminators included.
func commentOutCronLines(lines []string, drop map[int]bool, rootPath string) []byte {
	var b strings.Builder
	for i, ln := range lines {
		if drop[i+1] {
			b.WriteString(promotedMarker + rootPath)
			b.WriteString(lineTerminator(ln))
			b.WriteByte('#')
		}
		b.WriteString(ln)
	}
	return []byte(b.String())
}

// promotedMarker opens the annotation above a promoted line.
// PlanPromotedCronRestores looks for it to undo the move.
const promotedMarker = "# runwisp: this job was promoted to "

// CronRestore is one promoted crontab line to put back.
type CronRestore struct {
	File string
	Line int // 1-based, in the restored file
	Text string
}

// PlanPromotedCronRestores undoes commentOutCronLines in files, keeping every
// other byte, so `service uninstall` can hand the jobs back to cron. An
// unreadable file is skipped.
func PlanPromotedCronRestores(files []string) ([]CronRestore, map[string][]byte) {
	var restores []CronRestore
	edits := map[string][]byte{}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		lines := slices.Collect(strings.Lines(string(data)))
		var b strings.Builder
		n := 0
		for i := 0; i < len(lines); i++ {
			if i+1 < len(lines) && strings.HasPrefix(lines[i], promotedMarker) && strings.HasPrefix(lines[i+1], "#") {
				job := lines[i+1][1:]
				n++
				restores = append(restores, CronRestore{File: file, Line: i + 1 - (n - 1), Text: strings.TrimRight(job, "\r\n")})
				b.WriteString(job)
				i++
				continue
			}
			b.WriteString(lines[i])
		}
		if n > 0 {
			edits[file] = []byte(b.String())
		}
	}
	return restores, edits
}

// lineTerminator returns s's own terminator, or "\n" when it has none.
func lineTerminator(s string) string {
	if strings.HasSuffix(s, "\r\n") {
		return "\r\n"
	}
	return "\n"
}
