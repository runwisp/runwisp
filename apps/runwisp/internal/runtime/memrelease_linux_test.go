// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPristineFileMappings(t *testing.T) {
	entry := func(header, anon, swap string) string {
		return header + "\nSize: 4 kB\nRss: 4 kB\nAnonymous: " + anon + " kB\nSwap: " + swap + " kB\nVmFlags: rd mr\n"
	}
	smaps := entry("1000-2000 r-xp 00000000 08:01 42 /usr/bin/runwisp", "0", "0") +
		entry("2000-3000 r--p 00001000 08:01 42 /usr/bin/runwisp (deleted)", "0", "0") +
		// Relocated pages of a PIE build: dropping them would crash the daemon.
		entry("3000-4000 r--p 00002000 08:01 42 /usr/bin/runwisp", "8", "0") +
		entry("4000-5000 r--p 00003000 08:01 42 /usr/bin/runwisp", "0", "8") +
		entry("5000-6000 rw-p 00004000 08:01 42 /usr/bin/runwisp", "0", "0") +
		entry("6000-7000 r--s 00000000 08:01 43 /data/runwisp.db-shm", "0", "0") +
		entry("7000-8000 r--p 00000000 00:00 0", "0", "0") +
		entry("8000-9000 r-xp 00000000 00:00 0 [vdso]", "0", "0") +
		// No Anonymous/Swap counts: nothing proves the pages are unmodified.
		"9000-a000 r-xp 00000000 08:01 42 /usr/bin/runwisp\nRss: 4 kB\n"

	assert.Equal(t, []memMapping{{0x1000, 0x2000}, {0x2000, 0x3000}}, pristineFileMappings(strings.NewReader(smaps)))
}

// residentFileKB returns the file-backed part of this process's RSS.
func residentFileKB(t *testing.T) int {
	t.Helper()
	status, err := os.ReadFile("/proc/self/status")
	require.NoError(t, err)
	_, rest, ok := strings.Cut(string(status), "RssFile:")
	require.True(t, ok)
	kb, err := strconv.Atoi(strings.Fields(rest)[0])
	require.NoError(t, err)
	return kb
}

// Runs against the live test process: everything after the release has to fault
// its code back in, so getting to the assertion shows the pages are recoverable.
func TestReleaseBinaryPages_ShrinksRSSAndKeepsRunning(t *testing.T) {
	before := residentFileKB(t)
	releaseBinaryPages()
	assert.Less(t, residentFileKB(t), before)
}
