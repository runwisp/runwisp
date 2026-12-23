// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
)

// AssertFileTrusted refuses a path that someone other than root or this daemon
// could have written. Use it before baking a path into a privileged context (a
// --system unit's config). Every directory above the file is checked too: a
// writable one lets an attacker swap a component after the check.
func AssertFileTrusted(path, what string) error {
	if err := assertPathTrusted(path, what, -1); err != nil {
		return err
	}
	return assertAncestorsTrusted(path, -1)
}

// AssertPrivilegedConfigTrust re-checks the root config and every included TOML
// file when the daemon runs as root. Root executes whatever the config says, so
// a user-writable directory or repointable symlink on the way to it is a
// root-RCE path. Cron sources are checked in every Load already.
//
// It is a no-op for other users, who can only run what they already could, and
// inside a container, where the config is the operator's own bind mount and
// rarely root-owned on the host.
func AssertPrivilegedConfigTrust(cfg *Config, rootPath string) error {
	return assertPrivilegedConfigTrust(cfg, rootPath, os.Geteuid())
}

func assertPrivilegedConfigTrust(cfg *Config, rootPath string, euid int) error {
	if euid != 0 || RunningInContainer() {
		return nil
	}
	if err := AssertFileTrusted(rootPath, "the config file"); err != nil {
		return err
	}
	return assertIncludesTrusted(cfg, euid)
}

// assertIncludesTrusted is assertPrivilegedConfigTrust for an app's document,
// which has no root file but still pulls includes from disk.
func assertIncludesTrusted(cfg *Config, euid int) error {
	if euid != 0 || RunningInContainer() {
		return nil
	}
	for _, inc := range cfg.includeFiles {
		if err := AssertFileTrusted(inc, "the included config file"); err != nil {
			return err
		}
	}
	return nil
}

// RunningInContainer looks for the marker files Docker and Podman write
// themselves, whatever the base image. A var so tests can override it.
var RunningInContainer = func() bool {
	for _, marker := range [...]string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(marker); err == nil {
			return true
		}
	}
	return false
}

// assertCronFileTrusted refuses a crontab that someone other than the job's own
// identity could have written: its shell runs with the daemon's privilege, so a
// group-writable /etc/cron.d file would escalate every member of that group.
// crond checks its own spool much the same way.
//
// runAs is the account the file's jobs run as, empty for the daemon itself. It
// may own the file too: anything alice puts in her crontab she could already
// run herself. That ownership is also what makes taking her name from the
// filename safe.
func assertCronFileTrusted(path, runAs string) error {
	extra, err := runAsUID(runAs)
	if err != nil {
		return err
	}
	if err := assertPathTrusted(path, "cron source", extra); err != nil {
		return err
	}
	return assertAncestorsTrusted(path, extra)
}

// runAsUID returns the uid that may also own the file, or -1 for none. An
// unknown account is refused here: nothing could corroborate the file's
// ownership, and a failed load names the file.
func runAsUID(runAs string) (int, error) {
	if runAs == "" {
		return -1, nil
	}
	u, err := user.Lookup(runAs)
	if err != nil {
		return -1, fmt.Errorf("cron source for user %q: cannot resolve that account on this machine "+
			"(%w) — RunWisp cannot confirm the file belongs to whoever its jobs would run as", runAs, err)
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return -1, fmt.Errorf("cron source for user %q: account has a non-numeric uid %q", runAs, u.Uid)
	}
	return uid, nil
}

// assertPathTrusted rejects a symlink (hence Lstat), because it can be
// repointed after the check. extraOwner is one more acceptable uid, or -1.
func assertPathTrusted(path, what string, extraOwner int) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("cannot stat %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s %s is a symlink; RunWisp will not take commands through a symlink "+
			"(its target can be repointed after the check) — point it at the real file", what, path)
	}
	return assertInfoTrusted(info, path, what, extraOwner)
}

func assertInfoTrusted(info os.FileInfo, path, what string, extraOwner int) error {
	// The kernel ignores a symlink's mode; its owner and the directory holding
	// it decide who can repoint it.
	if info.Mode()&os.ModeSymlink == 0 {
		if err := assertNotGroupOrWorldWritable(info, path, what); err != nil {
			return err
		}
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		// No uid on this filesystem; the mode check above still stands.
		return nil
	}
	owner := int(stat.Uid)
	if owner == 0 || owner == os.Geteuid() || (extraOwner >= 0 && owner == extraOwner) {
		return nil
	}
	return fmt.Errorf("%s %s is owned by uid %d, which is neither root, this daemon (uid %d), "+
		"nor the account its jobs would run as; RunWisp will not take commands from it",
		what, path, owner, os.Geteuid())
}

// assertAncestorsTrusted checks every directory from the file's parent up to
// the root, since write access to any of them can redirect the path.
//
// Symlinked directories are legitimate (macOS /etc, Alpine's cron spool), so
// for those only the owner is checked, and then the resolved path is walked
// too: that is where the real directories get their mode checks.
func assertAncestorsTrusted(path string, extraOwner int) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", path, err)
	}
	dir := filepath.Dir(abs)
	if err := assertDirChainTrusted(dir, extraOwner); err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", dir, err)
	}
	if real == dir {
		return nil
	}
	return assertDirChainTrusted(real, extraOwner)
}

// assertDirChainTrusted checks dir and each of its parents up to the root.
func assertDirChainTrusted(dir string, extraOwner int) error {
	for {
		info, err := os.Lstat(dir)
		if err != nil {
			return fmt.Errorf("cannot stat %s: %w", dir, err)
		}
		if err := assertInfoTrusted(info, dir, "a directory on the path to a trusted file", extraOwner); err != nil {
			return err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
}

// assertNotGroupOrWorldWritable lets a sticky directory pass: only a file's
// owner or root can replace an entry there, which makes /tmp (1777) and a cron
// spool (1730 root:crontab) safe as path components. A writable file gets no
// such pass.
func assertNotGroupOrWorldWritable(info os.FileInfo, path, what string) error {
	perm := info.Mode().Perm()
	if perm&0o022 == 0 {
		return nil
	}
	if info.IsDir() && info.Mode()&os.ModeSticky != 0 {
		return nil
	}
	if perm&0o002 != 0 {
		return fmt.Errorf("%s %s is world-writable (mode %04o); anyone on this machine "+
			"could run commands as this daemon — chmod it to at most 0755", what, path, perm)
	}
	return fmt.Errorf("%s %s is writable by its group (mode %04o); anyone in that group "+
		"can run commands as this daemon — chmod it to at most 0755", what, path, perm)
}
