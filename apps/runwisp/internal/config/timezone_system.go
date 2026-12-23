// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"os"
	"strings"
	"time"
)

// ResolveSystemTimezone returns the host's IANA timezone name. It tries TZ, then
// /etc/timezone (Debian, Ubuntu), then the /etc/localtime symlink (Fedora, Arch,
// macOS), and falls back to "UTC".
func ResolveSystemTimezone() string {
	if name := tzFromEnv(os.Getenv("TZ")); name != "" {
		return validSystemZone(name)
	}
	if name := tzFromEtcTimezone(); name != "" {
		return validSystemZone(name)
	}
	if name := tzFromLocaltimeSymlink(); name != "" {
		return validSystemZone(name)
	}
	return "UTC"
}

// validSystemZone returns "UTC" for a name the tz database doesn't know. A bad
// host setting would otherwise fail validation later and brick boot.
func validSystemZone(name string) string {
	if _, err := time.LoadLocation(name); err != nil {
		return "UTC"
	}
	return name
}

func tzFromEnv(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" || v == ":" {
		return ""
	}
	v = strings.TrimPrefix(v, ":")
	if strings.HasPrefix(v, "/") {
		return tzFromZoneinfoPath(v)
	}
	if isPlausibleZoneName(v) {
		return v
	}
	return ""
}

func tzFromEtcTimezone() string {
	data, err := os.ReadFile("/etc/timezone")
	if err != nil {
		return ""
	}
	name := strings.TrimSpace(string(data))
	if isPlausibleZoneName(name) {
		return name
	}
	return ""
}

func tzFromLocaltimeSymlink() string {
	target, err := os.Readlink("/etc/localtime")
	if err != nil {
		return ""
	}
	return tzFromZoneinfoPath(target)
}

// tzFromZoneinfoPath extracts "Europe/Bratislava" from
// "/usr/share/zoneinfo/Europe/Bratislava" or a relative form of it.
func tzFromZoneinfoPath(path string) string {
	const marker = "zoneinfo/"
	idx := strings.Index(path, marker)
	if idx < 0 {
		return ""
	}
	name := path[idx+len(marker):]
	if isPlausibleZoneName(name) {
		return name
	}
	return ""
}

// isPlausibleZoneName only checks the shape; validSystemZone does the lookup.
func isPlausibleZoneName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'A' && r <= 'Z':
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == '/' || r == '_' || r == '-' || r == '+':
		default:
			return false
		}
	}
	return true
}
