// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	str2duration "github.com/xhit/go-str2duration/v2"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// umaskPattern demands at least three digits, because "22" could mean octal 022
// or decimal 22.
var umaskPattern = regexp.MustCompile(`^[0-7]{3,4}$`)

// parseEnvBase resolves an omitted env_base here: the executor treats the zero
// value as invalid.
func parseEnvBase(raw string) (model.EnvBase, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return model.EnvBaseInherit, nil
	}
	base := model.EnvBase(trimmed)
	if !base.Valid() {
		return "", fmt.Errorf("%q must be %q or %q", raw, model.EnvBaseInherit, model.EnvBaseClean)
	}
	return base, nil
}

// parseUmask returns the canonical 4-digit form ("022" → "0022"). Empty means
// inherit the daemon's umask. The result is digits only, so it is safe to put
// into the child shell wrapper.
func parseUmask(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if !umaskPattern.MatchString(trimmed) {
		return "", fmt.Errorf("%q must be 3 or 4 octal digits (e.g. \"022\" or \"0027\")", raw)
	}
	v, err := strconv.ParseInt(trimmed, 8, 32)
	if err != nil {
		return "", fmt.Errorf("%q is not a valid octal value", raw)
	}
	if v > 0o777 {
		return "", fmt.Errorf("%q exceeds the maximum umask 0777", raw)
	}
	return fmt.Sprintf("%04o", v), nil
}

// parseField parses one wire field and records the first failure in firstErr,
// so a converter checks the error once, after its last field.
func parseField[T, V any](firstErr *error, what string, parse func(T) (V, error), raw T) V {
	v, err := parse(raw)
	if err != nil && *firstErr == nil {
		*firstErr = fmt.Errorf("invalid %s: %w", what, err)
	}
	return v
}

// parseDuration also accepts day and week suffixes ("2d", "1w"), as
// config.schema.json advertises. Empty is zero. Errors are reworded for the
// operator.
func parseDuration(raw string) (time.Duration, error) {
	if strings.TrimSpace(raw) == "" {
		return 0, nil
	}
	d, err := str2duration.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("%q is not a valid duration; use a duration like \"30s\", \"5m\", \"2h30m\", \"2d\", \"1w\"", raw)
	}
	return d, nil
}

// parseDurationPtr keeps an explicit "0s" apart from an omitted key (nil).
func parseDurationPtr(raw string) (*time.Duration, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	d, err := parseDuration(raw)
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// parseKeepFor returns 0 for an omitted key and rejects an explicit zero or
// negative.
func parseKeepFor(raw string) (time.Duration, error) {
	if strings.TrimSpace(raw) == "" {
		return 0, nil
	}
	d, err := parseDuration(raw)
	if err != nil {
		return 0, err
	}
	if d <= 0 {
		return 0, fmt.Errorf("non-positive duration %q is not allowed; pick a positive duration or omit the field to inherit the default", raw)
	}
	return d, nil
}

// parseLogMaxSize returns 0 for an omitted key and rejects an explicit zero or
// negative.
func parseLogMaxSize(raw string) (int64, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, nil
	}
	n, err := ParseByteSize(trimmed)
	if err != nil {
		return 0, err
	}
	if n <= 0 {
		return 0, fmt.Errorf("non-positive byte size %q is not allowed; pick a positive byte size or omit the field to inherit the default", raw)
	}
	return n, nil
}

// minMaxMemory is less than any program needs. It catches a missing unit: "512" is
// 512 bytes.
const minMaxMemory = 1 << 20

// parseMaxMemory keeps an explicit "0", which opts out of [defaults], apart from an
// omitted key (nil).
func parseMaxMemory(raw string) (*int64, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	n, err := ParseByteSize(raw)
	if err != nil {
		return nil, err
	}
	if n != 0 && n < minMaxMemory {
		return nil, fmt.Errorf("%q is less than 1mb; add a unit, like \"512mb\", or use \"0\" for no limit", raw)
	}
	return &n, nil
}

// parseMaxCPUs is parseMaxMemory for cores.
func parseMaxCPUs(raw *float64) (*float64, error) {
	// Negated, so that nan fails too.
	if raw != nil && *raw != 0 && !(*raw >= 0.01 && *raw <= 1<<16) {
		return nil, fmt.Errorf("%g is not a number of CPU cores; use at least 0.01, like 0.5 or 2, or 0 for no limit", *raw)
	}
	return raw, nil
}

// parseKeepRuns: nil inherits [defaults], 0 keeps no completed runs.
// validateKeepRuns rejects values above the cap.
func parseKeepRuns(raw *int) (*int, error) {
	if raw == nil {
		return nil, nil
	}
	if *raw < 0 {
		return nil, fmt.Errorf("must be a non-negative integer; got %d", *raw)
	}
	return raw, nil
}

func parseScopedByteSize(scope, raw string) (int64, error) {
	if strings.TrimSpace(raw) == "" {
		return 0, nil
	}
	n, err := ParseByteSize(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid %s: %w", scope, err)
	}
	return n, nil
}

// parseExternalURL also trims trailing slashes. Empty means notifications carry
// no link.
func parseExternalURL(raw string) (string, error) {
	u, err := parseHTTPURL("daemon.external_url", raw)
	return strings.TrimRight(u, "/"), err
}

// parseHTTPURL accepts an absolute http(s) URL or nothing. The error never
// repeats the URL, which may carry a secret (heartbeat_url).
func parseHTTPURL(key, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err
		}
		return "", fmt.Errorf("invalid %s: %w", key, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("invalid %s: must start with http:// or https://", key)
	}
	if u.Host == "" {
		return "", fmt.Errorf("invalid %s: missing host", key)
	}
	return trimmed, nil
}

// parseTLSMode is case-insensitive. Empty gets its default in ApplyDefaults.
func parseTLSMode(raw string) (string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	switch trimmed {
	case "", TLSModeAuto, TLSModeOff:
		return trimmed, nil
	default:
		return "", fmt.Errorf("invalid daemon.tls: %q (must be \"auto\" or \"off\")", raw)
	}
}

// parseMetricsListen checks the shape of a host:port. Empty means share the main
// listener.
func parseMetricsListen(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	_, port, err := net.SplitHostPort(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid daemon.metrics_listen: %w", err)
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 0 || p > 65535 {
		return "", fmt.Errorf("invalid daemon.metrics_listen: %q is not a valid port", port)
	}
	return trimmed, nil
}
