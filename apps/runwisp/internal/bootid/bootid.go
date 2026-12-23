// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package bootid names the current machine or container boot, so a
// run_on_start = "boot" task can tell a reboot from a daemon restart.
// Current is "" when the platform exposes no boot identity. Process does the
// same for one pid and changes when that pid is reused.
package bootid

import (
	"strconv"
	"strings"
)

// qualify returns "" when either part is unknown: an unknown identity must
// never match.
func qualify(boot, start string) string {
	if boot == "" || start == "" {
		return ""
	}
	return boot + "#" + start
}

// processFromProc is the boot identity plus the process start time from
// /proc/<pid>/stat.
func processFromProc(readFile func(string) ([]byte, error), pid int) string {
	stat, err := readFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ""
	}
	return qualify(fromProc(readFile), statStartTime(string(stat)))
}

// fromProc pairs the kernel boot_id with the start time of PID 1. boot_id is
// not namespaced, so inside a container it is the host's; PID 1 there is the
// container's entrypoint, so its start time makes a container start count as a
// boot.
//
// When /proc/1/stat is unreadable (hidepid) boot_id alone is used, which is
// only wrong in a container that mounts /proc with hidepid.
func fromProc(readFile func(string) ([]byte, error)) string {
	raw, err := readFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	id := strings.TrimSpace(string(raw))
	if id == "" {
		return ""
	}
	if stat, err := readFile("/proc/1/stat"); err == nil {
		if start := statStartTime(string(stat)); start != "" {
			id += "/" + start
		}
	}
	return id
}

// statStartTime returns field 22 of a /proc/<pid>/stat line. The comm field (2)
// may itself hold spaces or ')', so fields are counted from the last ')'.
func statStartTime(stat string) string {
	i := strings.LastIndexByte(stat, ')')
	if i < 0 {
		return ""
	}
	fields := strings.Fields(stat[i+1:])
	if len(fields) < 20 {
		return ""
	}
	return fields[19]
}
