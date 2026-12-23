// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package atomicfile replaces files whole, so a crash or a concurrent reader
// never sees half of one.
package atomicfile

import (
	"io/fs"
	"os"
	"path/filepath"
)

// Write replaces path with a file holding data, mode perm, owned by the caller.
// The data lands in a temp file in the same directory (so the rename is
// same-filesystem), is fsync'd, and only then takes over the name: on any
// failure path is left untouched. The rename never follows a symlink at path,
// and it works on a binary that is being executed.
func Write(path string, data []byte, perm fs.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // a no-op once the rename succeeded
	if err := fill(tmp, data, perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func fill(f *os.File, data []byte, perm fs.FileMode) error {
	if _, err := f.Write(data); err != nil {
		return err
	}
	// CreateTemp already made it 0600, and some filesystems (vfat) refuse any chmod.
	if perm != 0o600 {
		if err := f.Chmod(perm); err != nil {
			return err
		}
	}
	return f.Sync()
}
