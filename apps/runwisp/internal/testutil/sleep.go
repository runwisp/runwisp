// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package testutil

import (
	"os"
	"path/filepath"
	"testing"
)

// StubSleep makes sleep(1) a no-op on PATH, so demo tasks run at full speed. It
// uses t.Setenv, so the test can't be parallel.
func StubSleep(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sleep"), []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec // the stub must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}
