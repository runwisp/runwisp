// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package importer

import (
	"hash/fnv"
	"strconv"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/cronspec"
)

// cronFieldRanges are the bounds a random range falls back to when it leaves
// one out (`~`, `30~`), in crontab field order.
var cronFieldRanges = [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 6}}

// pickRandomTimes replaces each random range in a five-field schedule
// (`0~59 3 * * *`, understood by cronie and Debian 13's cron) with one value
// inside it. cron rolls again on every load; a value hashed from seed stays the
// same across reloads, so the job doesn't move, and differs between hosts. A
// schedule without one, or with one that isn't valid, comes back unchanged.
func pickRandomTimes(schedule, seed string) string {
	fields := strings.Fields(schedule)
	if len(fields) != len(cronFieldRanges) || !strings.Contains(schedule, "~") {
		return schedule
	}
	for i, field := range fields {
		terms := strings.Split(field, ",")
		for k, term := range terms {
			from, to, random := strings.Cut(term, "~")
			if !random {
				continue
			}
			lo, okLo := boundOr(from, cronFieldRanges[i][0])
			hi, okHi := boundOr(to, cronFieldRanges[i][1])
			if !okLo || !okHi || lo > hi {
				return schedule
			}
			h := fnv.New32a()
			_, _ = h.Write([]byte(seed + "\n" + strconv.Itoa(i) + "." + strconv.Itoa(k)))
			terms[k] = strconv.Itoa(lo + int(h.Sum32()%uint32(hi-lo+1)))
		}
		fields[i] = strings.Join(terms, ",")
	}
	return strings.Join(fields, " ")
}

func boundOr(s string, fallback int) (int, bool) {
	if s == "" {
		return fallback, true
	}
	n, err := strconv.Atoi(s)
	return n, err == nil
}

// validSchedule reports whether a schedule is one an import could use as is.
func validSchedule(schedule string) bool {
	return cronspec.Validate(pickRandomTimes(schedule, ""), "") == nil
}
