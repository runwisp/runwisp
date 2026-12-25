// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package importer

import (
	"bufio"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// This file is the only place that knows where crontabs live on disk.

const SystemCrontabPath = "/etc/crontab"

// SystemCronDirGlob is the system crontab directory as an include_cron pattern.
func SystemCronDirGlob() string {
	return "/etc/cron.d/*"
}

// CronOwnsPath reports whether a live system cron would read this file itself.
// include_cron can also point at a crontab nowhere cron looks, and those jobs are
// RunWisp's alone even while cron runs.
//
// Any file directly in a spool directory counts, whatever its name. When in doubt,
// say cron owns it: a job wrongly held is badged as held, a job wrongly ours is
// fired twice without a trace.
func CronOwnsPath(path string) bool {
	if path == "" || path == "-" {
		return false
	}
	clean := filepath.Clean(path)
	if IsSystemCrontabPath(clean) {
		return true
	}
	return IsSpoolCrontabDir(filepath.Dir(clean))
}

// CronUnits are the systemd units cron ships under across distros. systemd-cron
// has no daemon, hence its target and path units.
//
// One list, because internal/config probes it to hold jobs and internal/autostart
// to pick the units to mask. If they disagreed, jobs would fire twice.
func CronUnits() []string {
	return []string{"cron.service", "crond.service", "cronie.service", "vixie-cron.service", "dcron.service",
		"cron.target", "cron-update.path"}
}

// UserSpoolDirs are the per-user cron spool directories of every supported OS and
// distro. A missing layout is dangerous: UserSpoolOwner then finds no owner, and
// the user's jobs run as the daemon.
func UserSpoolDirs() []string {
	return []string{
		"/var/spool/cron/crontabs", // Debian, Ubuntu
		"/var/spool/cron",          // RHEL, classic SUSE
		"/var/spool/cron/tabs",     // openSUSE
		"/usr/lib/cron/tabs",       // macOS
		"/var/at/tabs",             // macOS/BSD, alongside at(1)'s spool
		"/etc/crontabs",            // Alpine and other BusyBox crond
	}
}

// CronFlavor is the cron implementation a crontab was written for. It decides
// what CRON_TZ means and which crontabs cron ignores.
type CronFlavor int

const (
	// CronFlavorUnknown covers cronie and anything not recognized: CRON_TZ is the
	// schedule's timezone.
	CronFlavorUnknown CronFlavor = iota
	// CronFlavorDebian is Debian/Ubuntu's `cron` package. It has no CRON_TZ
	// support: every job fires in the system timezone and CRON_TZ is only
	// exported to the command.
	CronFlavorDebian
	// CronFlavorLenient is dcron or systemd-cron. They run crontabs other crons
	// ignore: neither checks a file's mode, and dcron's cron.d has no user column.
	CronFlavorLenient
)

// unitDirs are where systemd units are installed, relative to the root.
var unitDirs = []string{"etc/systemd/system", "usr/local/lib/systemd/system", "usr/lib/systemd/system", "lib/systemd/system"}

// dpkgStatusPath is dpkg's database of installed packages, relative to the root.
const dpkgStatusPath = "var/lib/dpkg/status"

func HostCronFlavor() CronFlavor { return detectCronFlavor(os.DirFS("/")) }

func detectCronFlavor(root fs.FS) CronFlavor {
	if debianCronInstalled(root) {
		return CronFlavorDebian
	}
	for _, dir := range unitDirs {
		for _, unit := range []string{"dcron.service", "cron.target", "cron-update.path"} {
			if _, err := fs.Lstat(root, dir+"/"+unit); err == nil {
				return CronFlavorLenient
			}
		}
	}
	return CronFlavorUnknown
}

// debianCronInstalled reports whether dpkg lists `cron` as installed. Only the
// package state says which cron is there: Debian also packages cronie, and a
// removed cron leaves files behind.
func debianCronInstalled(root fs.FS) bool {
	f, err := root.Open(dpkgStatusPath)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	pkg := ""
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if name, ok := strings.CutPrefix(line, "Package: "); ok {
			pkg = name
		} else if status, ok := strings.CutPrefix(line, "Status: "); ok && pkg == "cron" {
			// "install ok installed"; a removed package reads "... config-files".
			return strings.HasSuffix(status, " installed")
		}
	}
	return false
}

// IsSystemCrontabPath reports whether a path is a conventional system crontab,
// whose lines carry a user column.
func IsSystemCrontabPath(path string) bool {
	if path == "" || path == "-" {
		return false
	}
	clean := filepath.Clean(path)
	if clean == SystemCrontabPath {
		return true
	}
	return slices.Contains(strings.Split(clean, string(filepath.Separator)), "cron.d")
}

// UserSpoolOwner returns the account a spool crontab belongs to, which is its
// filename, and whether the path is in a spool at all.
//
// The name is only a claim. The caller must also require the file to be owned by
// that account (config.assertCronFileTrusted), as crond does, or a filename could
// escalate privileges.
func UserSpoolOwner(path string) (string, bool) {
	if path == "" || path == "-" {
		return "", false
	}
	clean := filepath.Clean(path)
	dir, base := filepath.Split(clean)
	if !IsSpoolCrontabDir(filepath.Clean(dir)) {
		return "", false
	}
	// Anything else in there, such as a lock file, is not a crontab.
	if base == "" || !IsPlausibleAccountName(base) {
		return "", false
	}
	return base, true
}

// CronNameSuffix is how a crontab's path shows up in its task names: the owner for
// a spool crontab, else the basename without its extension. qualify is true when
// every name carries it: a non-root user's crontab or a /etc/cron.d file.
func CronNameSuffix(path string) (suffix string, qualify bool) {
	if owner, ok := UserSpoolOwner(path); ok {
		return model.SanitizeTaskName(owner), owner != "root"
	}
	base := filepath.Base(path)
	base = strings.TrimSuffix(base, filepath.Ext(base))
	clean := filepath.Clean(path)
	return model.SanitizeTaskName(base), clean != SystemCrontabPath && IsSystemCrontabPath(clean)
}

// CronOptionsForPath is what a crontab's path alone says about reading it. A system
// crontab has a user column; a spool crontab doesn't, and its owner is the filename.
// The host's cron flavor and files (stat) only matter for a file its cron reads.
func CronOptionsForPath(path string, flavor func() CronFlavor, stat func(string) (fs.FileInfo, error)) CronOptions {
	opts := CronOptions{System: IsSystemCrontabPath(path)}
	opts.User, _ = UserSpoolOwner(path)
	if AnacronOwnsPath(path) {
		opts.User = "root" // the system anacron runs every job as root
	}
	if CronOwnsPath(path) {
		opts.Flavor, opts.HostStat = flavor(), stat
	}
	opts.NameSuffix, opts.QualifyNames = CronNameSuffix(path)
	return opts
}

// IsSpoolCrontabDir reports whether dir is one of UserSpoolDirs, so that an
// arbitrary directory named `crontabs` isn't taken for a spool.
func IsSpoolCrontabDir(dir string) bool {
	return slices.Contains(UserSpoolDirs(), filepath.Clean(dir))
}

// IsPlausibleAccountName is strict because the name is handed to the OS as a
// run-as identity. The include_cron glob filter must share this rule: a stricter
// one would silently drop crontabs crond runs.
func IsPlausibleAccountName(name string) bool {
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '-', r == '_', r == '.', r == '$':
		default:
			return false
		}
	}
	return true
}

// LookPathIn is exec.LookPath with the given PATH, or "" when nothing is found.
func LookPathIn(name, pathList string) string {
	for _, dir := range filepath.SplitList(pathList) {
		p := filepath.Join(dir, name)
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}
