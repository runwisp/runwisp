// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package configedit is the only writer of RunWisp's config files, so
// internal/config stays a pure reader. Writes go through a Txn: temp file and
// rename per file, a gate on the result, and a rollback of every file when it
// refuses. Edits change the file's bytes and never re-render a parsed document,
// so the operator's comments and formatting survive.
package configedit

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// DefaultPerm is for new config files: config holds no secrets and is meant to
// be read.
const DefaultPerm fs.FileMode = 0o644

// Txn is a set of config writes applied as one gated unit. Not safe for
// concurrent use.
type Txn struct {
	queued []queuedWrite
	disk   diskOps
}

type queuedWrite struct {
	path   string
	data   []byte
	perm   fs.FileMode
	remove bool
	// preserveOwner carries the existing file's uid/gid onto the replacement.
	preserveOwner bool
}

func New() *Txn { return &Txn{disk: hostDisk()} }

// Write queues a file's full contents. perm only applies to a new file: an
// existing one keeps its mode, so a 0600 runwisp.toml is never loosened. The
// last write to a path wins. Nothing touches the disk until Apply.
func (t *Txn) Write(path string, data []byte, perm fs.FileMode) {
	t.enqueue(queuedWrite{path: path, data: data, perm: perm})
}

// Remove queues a deletion, which a refused gate undoes. A missing file is not an
// error.
func (t *Txn) Remove(path string) {
	t.enqueue(queuedWrite{path: path, remove: true})
}

// WritePreservingOwner queues a rewrite that keeps the file's uid/gid: a user's
// spool crontab must stay theirs when root rewrites it. The file must exist, or
// it would end up owned by the daemon.
func (t *Txn) WritePreservingOwner(path string, data []byte) {
	t.enqueue(queuedWrite{path: path, data: data, preserveOwner: true})
}

// enqueue keeps at most one operation per path, the last one.
func (t *Txn) enqueue(w queuedWrite) {
	for i := range t.queued {
		if t.queued[i].path == w.path {
			t.queued[i] = w
			return
		}
	}
	t.queued = append(t.queued, w)
}

// Apply writes or removes every queued file, then calls gate. If gate or any
// operation fails, every touched file is restored exactly. A nil gate accepts.
//
// Directories it created are not removed on rollback: an empty runwisp.d/ is
// harmless, deleting one we may not have created isn't.
func (t *Txn) Apply(gate func() error) error {
	backups := make([]fileBackup, 0, len(t.queued))
	rollback := func() {
		for i := range backups {
			backups[i].restore(t.disk)
		}
	}

	// Each path is queued at most once, so its backup is always the original.
	for _, w := range t.queued {
		// Act on the file a symlink points at, never on the link: a runwisp.toml
		// linked into a dotfiles repo must stay a link.
		target, err := resolveSymlinks(w.path)
		if err != nil {
			rollback()
			return &WriteError{Path: w.path, Err: err}
		}
		op := w
		op.path = target
		backup, err := backupFile(target)
		if err != nil {
			rollback()
			return &WriteError{Path: w.path, Err: err}
		}
		backups = append(backups, backup)
		if err := op.perform(t.disk, backup); err != nil {
			rollback()
			return &WriteError{Path: w.path, Err: err}
		}
	}
	if gate == nil {
		return nil
	}
	if err := gate(); err != nil {
		rollback()
		return err
	}
	return nil
}

// perform carries out one operation; was is the file's state before it.
func (w queuedWrite) perform(d diskOps, was fileBackup) error {
	if w.remove {
		if err := os.Remove(w.path); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		return d.syncDir(filepath.Dir(w.path))
	}
	perm, owner := w.perm, was.owner
	if was.existed {
		perm = was.perm
	}
	if w.preserveOwner {
		if _, err := os.Stat(w.path); err != nil {
			return fmt.Errorf("stat %s: %w", w.path, err)
		}
		if owner == nil {
			return fmt.Errorf("cannot determine %s's owner on this platform; refusing to rewrite it", w.path)
		}
		return d.atomicReplace(w.path, w.data, perm, owner)
	}
	// ponytail: a freshly created directory isn't fsynced into its parent, so a
	// power loss right after the first write to a new runwisp.d/ can lose it.
	if err := os.MkdirAll(filepath.Dir(w.path), 0o755); err != nil {
		return err
	}
	// Root keeps the owner too: `sudo runwisp import --write` must not hand the
	// operator's runwisp.toml to root.
	if d.euid != 0 {
		owner = nil
	}
	return d.atomicReplace(w.path, w.data, perm, owner)
}

// maxSymlinkHops is Linux's own MAXSYMLINKS.
const maxSymlinkHops = 40

// resolveSymlinks follows path while it is a symlink. Unlike
// filepath.EvalSymlinks it accepts a dangling target, which is where a new file
// gets created.
func resolveSymlinks(path string) (string, error) {
	for range maxSymlinkHops {
		info, err := os.Lstat(path)
		if err != nil || info.Mode()&fs.ModeSymlink == 0 {
			return path, nil
		}
		target, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		path = target
	}
	return "", fmt.Errorf("%s: too many levels of symbolic links", path)
}

// WriteError reports a file that could not be written or removed. The
// transaction has been rolled back already.
type WriteError struct {
	Path string
	Err  error
}

func (e *WriteError) Error() string { return fmt.Sprintf("write %s: %v", e.Path, e.Err) }
func (e *WriteError) Unwrap() error { return e.Err }

// fileBackup is a file's prior state.
type fileBackup struct {
	path    string
	existed bool
	perm    fs.FileMode
	// owner is nil when the platform can't report it. Restore needs it because
	// a rename takes on the temp file's ownership.
	owner   *ownerID
	content []byte
}

func backupFile(path string) (fileBackup, error) {
	b := fileBackup{path: path, perm: DefaultPerm}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return b, nil
	}
	if err != nil {
		return b, err
	}
	b.existed = true
	b.content = data
	if info, err := os.Stat(path); err == nil {
		b.perm = info.Mode().Perm()
		if stat, ok := info.Sys().(*syscall.Stat_t); ok {
			b.owner = &ownerID{uid: int(stat.Uid), gid: int(stat.Gid)}
		}
	}
	return b, nil
}

// restore is best-effort: it runs on an already-failing path, where a second
// error would bury the first.
func (b fileBackup) restore(d diskOps) {
	if b.existed {
		_ = d.atomicReplace(b.path, b.content, b.perm, b.owner)
		return
	}
	_ = os.Remove(b.path)
}

// diskOps holds the process-level facts and syscalls the write path depends on,
// so tests can fake them.
type diskOps struct {
	euid  int
	chown func(name string, uid, gid int) error
	fsync func(f *os.File) error
}

func hostDisk() diskOps {
	return diskOps{euid: os.Geteuid(), chown: os.Chown, fsync: (*os.File).Sync}
}

// syncDir makes a rename or removal inside dir survive a power loss.
func (d diskOps) syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := d.fsync(f)
	closeErr := f.Close()
	if syncErr != nil {
		return fmt.Errorf("sync %s: %w", dir, syncErr)
	}
	return closeErr
}

type ownerID struct{ uid, gid int }

// atomicReplace writes a temp file in the same directory and renames it over
// path. The file is fsynced before the rename and the directory after it;
// without both, a power loss can leave an empty /etc/crontab. A failed chown to
// owner is a failed write.
func (d diskOps) atomicReplace(path string, data []byte, perm fs.FileMode, owner *ownerID) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func(err error) error {
		_ = os.Remove(tmpName)
		return err
	}
	_, writeErr := tmp.Write(data)
	if writeErr == nil {
		writeErr = d.fsync(tmp)
	}
	closeErr := tmp.Close()
	if writeErr != nil {
		return cleanup(writeErr)
	}
	if closeErr != nil {
		return cleanup(closeErr)
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		return cleanup(err)
	}
	if owner != nil {
		if err := d.chown(tmpName, owner.uid, owner.gid); err != nil {
			return cleanup(fmt.Errorf("preserve owner of %s: %w", path, err))
		}
	}
	if err := os.Rename(tmpName, path); err != nil {
		return cleanup(err)
	}
	return d.syncDir(dir)
}
