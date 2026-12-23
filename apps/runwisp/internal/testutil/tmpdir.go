// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package testutil

import (
	"os"
	"testing"
)

// ShortTempDir returns a temp directory without the test name in its path.
// macOS limits a socket path to 104 bytes, which t.TempDir can exceed.
func ShortTempDir(t testing.TB) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "rw-")
	if err != nil {
		t.Fatalf("create short temp dir: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Logf("cleanup short temp dir %s: %v", dir, err)
		}
	})
	return dir
}
