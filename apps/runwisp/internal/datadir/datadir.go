// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package datadir owns the layout of the daemon's data directory: its paths, the
// permissions on secrets, and the lock that keeps two daemons out of one directory.
package datadir

import (
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"log/slog"

	"github.com/runwisp/runwisp/apps/runwisp/internal/atomicfile"
)

// EnsureDir creates dir and its parents with mode 0700, so other local users
// can't reach what is stored inside.
func EnsureDir(dir string) error {
	return ensureDir(dir, os.Chmod)
}

// ensureDir takes chmod as a parameter so the not-the-owner case is testable.
func ensureDir(dir string, chmod func(string, os.FileMode) error) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	// MkdirAll keeps a pre-existing directory's mode, so a data dir created
	// elsewhere (a Docker bind mount at 0755) would leave the database exposed.
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if info.Mode().Perm() == 0700 {
		return nil
	}
	if err := chmod(dir, 0700); err != nil {
		// We can't chmod a writable dir we don't own (a Kubernetes fsGroup volume, a
		// group-writable bind mount). Refusing would break every command and the
		// secrets inside are 0600 anyway, so only warn.
		if errors.Is(err, os.ErrPermission) {
			slog.Warn("Data dir permissions are looser than 0700 and can't be tightened", "dir", dir, "mode", info.Mode().Perm(), "err", err)
			return nil
		}
		return err
	}
	return nil
}

// IgnoreInGit writes a .gitignore that ignores everything in dir, unless there is
// one. An SDK app keeps its data dir inside the project, and the database and
// logs must never be committed.
func IgnoreInGit(dir string) error {
	f, err := os.OpenFile(filepath.Join(dir, ".gitignore"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := f.WriteString("*\n"); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// WriteSecretFile atomically writes data to path with mode 0600. An existing
// target must be a regular file owned by the caller: another local user could
// otherwise swap in a symlink to a file the caller can write, such as
// ~/.ssh/authorized_keys. Callers must EnsureDir the parent first.
func WriteSecretFile(path string, data []byte) error {
	if err := checkSecretFileTarget(path); err != nil {
		return err
	}
	return atomicfile.Write(path, data, 0o600)
}

// checkSecretFileTarget refuses a symlink, a non-regular file, or one owned by a
// different user.
func checkSecretFileTarget(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to write %s: path is a symlink", path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("refusing to write %s: not a regular file", path)
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && int(stat.Uid) != os.Geteuid() {
		return fmt.Errorf("refusing to write %s: owned by a different user", path)
	}
	return nil
}

// RandBase62 returns n cryptographically random base62 characters, about 5.95
// bits of entropy each.
func RandBase62(n int) (string, error) {
	const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	bound := big.NewInt(int64(len(alphabet)))
	b := make([]byte, n)
	for i := range b {
		v, err := rand.Int(rand.Reader, bound)
		if err != nil {
			return "", fmt.Errorf("failed to generate random base62 string: %w", err)
		}
		b[i] = alphabet[v.Int64()]
	}
	return string(b), nil
}

// GeneratePassword returns a random base62 password with 128+ bits of entropy.
func GeneratePassword() (string, error) {
	return RandBase62(22)
}

func PidFilePath(dataDir string) string {
	return filepath.Join(dataDir, "daemon.pid")
}

func ReadPidFile(dataDir string) (int, error) {
	data, err := os.ReadFile(PidFilePath(dataDir))
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(data)))
}

// DaemonLock is the ownership claim from AcquireDaemonLock. The zero value is
// not usable.
type DaemonLock struct {
	f *os.File
}

// AcquireDaemonLock claims dataDir with a flock on the PID file, held for the
// daemon's lifetime, so two daemons can never share a data dir. The kernel
// releases it when the process dies, SIGKILL included, so there is no stale PID
// to detect.
func AcquireDaemonLock(dataDir string) (*DaemonLock, error) {
	if err := EnsureDir(dataDir); err != nil {
		return nil, err
	}
	return acquireDaemonLock(dataDir, nil)
}

// acquireDaemonLock has a hook between opening and locking the PID file, so the
// unlink-while-waiting race can be tested.
func acquireDaemonLock(dataDir string, afterOpen func()) (*DaemonLock, error) {
	for {
		f, err := lockPidFile(dataDir, afterOpen)
		if err != nil {
			return nil, err
		}
		if f == nil {
			continue // the file was replaced under us, start over
		}
		if err := f.Truncate(0); err != nil {
			_ = f.Close()
			return nil, err
		}
		if _, err := f.WriteString(strconv.Itoa(os.Getpid()) + "\n"); err != nil {
			_ = f.Close()
			return nil, err
		}
		return &DaemonLock{f: f}, nil
	}
}

// lockPidFile returns a nil file and no error when the previous owner removed the
// file between our open and our lock. A lock on that unlinked inode doesn't
// count: a third daemon could create a fresh file and lock it too.
func lockPidFile(dataDir string, afterOpen func()) (*os.File, error) {
	path := PidFilePath(dataDir)
	if err := checkSecretFileTarget(path); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if afterOpen != nil {
		afterOpen()
	}
	if err := flockExclusive(f); err != nil {
		existingPid := "unknown"
		if pid, readErr := ReadPidFile(dataDir); readErr == nil {
			existingPid = strconv.Itoa(pid)
		}
		_ = f.Close()
		return nil, fmt.Errorf("a RunWisp daemon is already running for data dir %q (pid %s); stop it first", dataDir, existingPid)
	}
	if !isCurrentFile(f, path) {
		_ = f.Close()
		return nil, nil
	}
	return f, nil
}

// flockExclusive doesn't block, but retries a busy lock briefly: a PidFileLocked
// probe from a waiting CLI holds the lock for an instant and must not count as
// another daemon.
func flockExclusive(f *os.File) error {
	var err error
	for range 10 {
		if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
	return err
}

// PidFileLocked reports whether a daemon holds the PID file at path. Unlike
// signalling the PID, it can't be fooled by a reused PID or a renamed binary.
func PidFileLocked(path string) bool {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		return errors.Is(err, syscall.EWOULDBLOCK)
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

// ProcessAlive probes pid with signal 0. EPERM means the process exists under
// another user, so it counts as alive.
func ProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func isCurrentFile(f *os.File, path string) bool {
	held, err := f.Stat()
	if err != nil {
		return false
	}
	current, err := os.Stat(path)
	return err == nil && os.SameFile(held, current)
}

// Release removes the PID file, then unlocks it. In that order the file is only
// ever removed under the lock, so a daemon that locks it next either finds it
// gone and starts over, or finds one nobody removed. Best-effort.
func (l *DaemonLock) Release() {
	if l == nil || l.f == nil {
		return
	}
	if err := os.Remove(l.f.Name()); err != nil && !os.IsNotExist(err) {
		slog.Warn("Failed to remove PID file", "err", err)
	}
	if err := syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN); err != nil {
		slog.Warn("Failed to release daemon lock", "err", err)
	}
	if err := l.f.Close(); err != nil {
		slog.Warn("Failed to close daemon lock file", "err", err)
	}
}

func DBPath(dataDir string) string {
	return filepath.Join(dataDir, "runwisp.db")
}

// LogPath is where a launchd-managed daemon's stdout and stderr go.
func LogPath(dataDir string) string {
	return filepath.Join(dataDir, "daemon.log")
}

// SocketPath is the daemon's Unix socket. It lives in the 0700 data dir; the
// daemon also chmods it to 0600 and verifies the peer UID on accept.
func SocketPath(dataDir string) string {
	return filepath.Join(dataDir, "runwisp.sock")
}
