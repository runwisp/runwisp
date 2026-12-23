// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package importer

import (
	"bufio"
	"io"
	"path/filepath"
	"strconv"
	"strings"
)

// AnacrontabPath is the table anacron reads. On Debian, Ubuntu and Fedora it runs
// /etc/cron.daily, weekly and monthly: the /etc/crontab lines for those step
// aside when anacron is installed.
const AnacrontabPath = "/etc/anacrontab"

// IsAnacrontab decides by the file's name whether path is in anacrontab format.
func IsAnacrontab(path string) bool {
	return filepath.Base(path) == "anacrontab"
}

// AnacronOwnsPath reports whether a live anacron reads this file itself, like
// CronOwnsPath for cron.
func AnacronOwnsPath(path string) bool {
	return path != "" && filepath.Clean(path) == AnacrontabPath
}

// AnacronUnits are the systemd units that run anacron. Like CronUnits, one list
// for both the hold probe and the take-over mask.
func AnacronUnits() []string {
	return []string{"anacron.timer", "anacron.service"}
}

// anacronDefaultHour applies without START_HOURS_RANGE. Debian's anacron.timer
// first fires at 07:30, so 07:00 plus the job's delay is about when anacron would
// have started it.
const anacronDefaultHour = 7

// ParseAnacrontab converts an anacrontab into the same Result shape as
// ParseCrontab. Each `period delay job-id command` line becomes a cron task named
// after its job-id:
//
//   - the period becomes a schedule at START_HOURS_RANGE's first hour (07:00
//     without one) plus the delay in minutes: daily, Mondays for 7 days, the 1st
//     for @monthly, January 1st for @yearly;
//   - catch_up = 1, so a job that was due while the machine was off runs once
//     when it comes back, as with anacron.
//
// Jobs run as opts.User. RANDOM_DELAY is not carried over.
func ParseAnacrontab(r io.Reader, opts CronOptions) (*Result, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	// An anacrontab has no user column.
	opts.System, opts.Detect = false, false
	res := &Result{}
	cp := &crontabParser{
		res:     res,
		names:   newNamer(res, opts.Existing, clashSuffix(opts)),
		opts:    opts,
		env:     map[string]string{},
		anacron: true,
	}
	hour := anacronStartHour(string(data))

	sc := bufio.NewScanner(strings.NewReader(string(data)))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for line := 1; sc.Scan(); line++ {
		cp.line = line
		cp.feedAnacronLine(sc.Text(), hour)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return cp.res, nil
}

// feedAnacronLine handles comments and environment lines as in a crontab, and
// rewrites a job line into the crontab job it schedules like.
func (cp *crontabParser) feedAnacronLine(raw string, hour int) {
	line := strings.TrimSpace(raw)
	if line == "" || strings.HasPrefix(line, "#") {
		cp.feedLine(raw)
		return
	}
	if name, _, ok := cronEnvLine(line); ok {
		// Anacron's own settings, not the jobs' environment.
		if name != "START_HOURS_RANGE" && name != "RANDOM_DELAY" {
			cp.feedLine(raw)
		}
		return
	}
	fields, command, ok := splitFields(line, 3)
	schedule, exact := anacronSchedule(fields, hour)
	if !ok || command == "" || schedule == "" || strings.Contains(fields[2], "/") {
		cp.addItem(line).note(NoteLineUnparseable,
			"this isn't `period delay job-id command`, so nothing was imported for it.")
		cp.pendingComment = ""
		return
	}
	cp.jobName = fields[2]
	cp.approxPeriod = !exact
	cp.handleJob(schedule + " " + command)
	cp.jobName, cp.approxPeriod = "", false
}

// anacronSchedule maps a period and delay onto a cron expression. exact is false
// for an N-day period other than 1 and 7, which cron can only approximate as
// every Nth day of the month.
func anacronSchedule(fields []string, hour int) (schedule string, exact bool) {
	if len(fields) < 3 {
		return "", false
	}
	delay, err := strconv.Atoi(fields[1])
	if err != nil || delay < 0 {
		return "", false
	}
	at := strconv.Itoa(delay%60) + " " + strconv.Itoa((hour+delay/60)%24)
	switch fields[0] {
	case "1", "@daily":
		return at + " * * *", true
	case "7", "@weekly":
		return at + " * * 1", true
	case "@monthly":
		return at + " 1 * *", true
	case "@yearly", "@annually":
		return at + " 1 1 *", true
	}
	days, err := strconv.Atoi(fields[0])
	if err != nil || days < 1 {
		return "", false
	}
	return at + " */" + strconv.Itoa(days) + " * *", false
}

// anacronStartHour is the first hour of START_HOURS_RANGE (`3-22` on Fedora), or
// anacronDefaultHour.
func anacronStartHour(data string) int {
	for _, raw := range strings.Split(data, "\n") {
		name, value, ok := cronEnvLine(strings.TrimSpace(raw))
		if !ok || name != "START_HOURS_RANGE" {
			continue
		}
		start, _, _ := strings.Cut(value, "-")
		if h, err := strconv.Atoi(strings.TrimSpace(start)); err == nil && h >= 0 && h < 24 {
			return h
		}
	}
	return anacronDefaultHour
}

// HourlyAnacronPath is how cronie starts anacron on Fedora, RHEL and its
// rebuilds, Amazon Linux and Arch: cron runs /etc/cron.hourly every hour, and
// this script in it runs `anacron -s`. Those distros have no anacron unit.
const HourlyAnacronPath = "/etc/cron.hourly/0anacron"

// withoutHourlyAnacron rewrites `run-parts /etc/cron.hourly` to run the same
// scripts without HourlyAnacronPath. ok is false for any other command.
//
// The script would start anacron, and anacron would run every job in
// /etc/anacrontab a second time. `run-parts --test` lists what it would run, on
// both the shell run-parts of the Red Hat family and the C one elsewhere.
func withoutHourlyAnacron(command string) (rewritten string, ok bool) {
	fields := strings.Fields(command)
	if len(fields) < 2 || filepath.Base(fields[0]) != "run-parts" ||
		filepath.Clean(fields[len(fields)-1]) != filepath.Dir(HourlyAnacronPath) {
		return "", false
	}
	for _, flag := range fields[1 : len(fields)-1] {
		if !strings.HasPrefix(flag, "-") {
			return "", false
		}
	}
	return "rc=0; for job in $(" + fields[0] + " --test " + filepath.Dir(HourlyAnacronPath) + "); do " +
		"[ \"$job\" = " + HourlyAnacronPath + " ] || \"$job\" || rc=$?; done; exit $rc", true
}
