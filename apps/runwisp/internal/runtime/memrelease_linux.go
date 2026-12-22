// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"bufio"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

type memMapping struct{ start, end uintptr }

// releaseBinaryPages unmaps the binary's own code and read-only data. Startup
// (package init, config parsing, migrations, route registration) pages in some
// 20 MB of it that an idle daemon never reads again, and Linux keeps it resident
// until the machine runs short. Whatever is still needed faults back in from the
// page cache, normally without touching the disk.
//
// MADV_COLD goes first so the pages land on the inactive list: that is what
// takes them out of `docker stats` and makes them the first the kernel drops.
// MADV_DONTNEED alone would leave them marked active.
func releaseBinaryPages() {
	f, err := os.Open("/proc/self/smaps")
	if err != nil {
		slog.Debug("binary page release skipped", "err", err)
		return
	}
	defer f.Close()
	for _, m := range pristineFileMappings(f) {
		// COLD needs Linux 5.4; without it DONTNEED still lowers RSS.
		_, _, _ = unix.Syscall(unix.SYS_MADVISE, m.start, m.end-m.start, unix.MADV_COLD)
		if _, _, errno := unix.Syscall(unix.SYS_MADVISE, m.start, m.end-m.start, unix.MADV_DONTNEED); errno != 0 {
			slog.Debug("binary page release failed", "err", errno)
		}
	}
}

// pristineFileMappings reads smaps and returns the private, read-only file
// mappings in which no page differs from the file. The last part is a safety
// condition: MADV_DONTNEED discards modified pages, and a PIE build has
// relocated pointers in read-only mappings, so dropping those would crash the
// daemon. The kernel counts such pages as Anonymous, or Swap once swapped out.
// A mapping missing either count is left alone.
func pristineFileMappings(smaps io.Reader) []memMapping {
	var out []memMapping
	var cur memMapping
	candidate, anonClean := false, false
	sc := bufio.NewScanner(smaps)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "Anonymous:":
			anonClean = fields[1] == "0"
		case "Swap:":
			if candidate && anonClean && fields[1] == "0" {
				out = append(out, cur)
			}
			candidate = false
		default:
			if strings.HasSuffix(fields[0], ":") {
				continue
			}
			// Header: start-end perms offset dev inode path
			cur, candidate = parseReadOnlyFileMapping(fields)
			anonClean = false
		}
	}
	return out
}

func parseReadOnlyFileMapping(fields []string) (memMapping, bool) {
	if len(fields) < 6 || !strings.HasPrefix(fields[5], "/") {
		return memMapping{}, false
	}
	if perms := fields[1]; perms != "r-xp" && perms != "r--p" {
		return memMapping{}, false
	}
	lo, hi, _ := strings.Cut(fields[0], "-")
	start, errLo := strconv.ParseUint(lo, 16, 64)
	end, errHi := strconv.ParseUint(hi, 16, 64)
	if errLo != nil || errHi != nil || end <= start {
		return memMapping{}, false
	}
	return memMapping{uintptr(start), uintptr(end)}, true
}
