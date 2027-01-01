// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

var envComment = regexp.MustCompile(`[ \t]+#`)

// loadEnvFile reads a dotenv file with no expansion: a password like
// `Tr0ub4dour$XYZ` or `pass#word` must reach the process unchanged.
func loadEnvFile(baseDir, path string) (map[string]string, error) {
	resolved, err := resolvePath(baseDir, path)
	if err != nil {
		return nil, err
	}
	return ReadEnvFile(resolved)
}

// ReadEnvFile parses the file literally and validates it like an inline `env`
// block. A missing file wraps fs.ErrNotExist.
func ReadEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read env_file %s: %w", path, err)
	}
	defer f.Close()

	values, err := parseEnvFile(f)
	if err != nil {
		return nil, fmt.Errorf("read env_file %s: %w", path, err)
	}
	if err := validateEnvMap(fmt.Sprintf("env_file %s", path), values); err != nil {
		return nil, err
	}
	return values, nil
}

// envValue drops the quotes and a trailing comment, a '#' after whitespace. What is
// inside quotes, or after a quote that never closes, is kept byte for byte.
func envValue(raw string) string {
	val := strings.TrimSpace(raw)
	if val != "" && (val[0] == '"' || val[0] == '\'') {
		for i := 1; i < len(val); i++ {
			if val[i] != val[0] {
				continue
			}
			if rest := val[i+1:]; rest == "" || commentStart(rest) == 0 {
				return val[1:i]
			}
		}
		return val
	}
	if i := commentStart(raw); i >= 0 {
		return strings.TrimSpace(raw[:i])
	}
	return val
}

// commentStart returns where the whitespace before the first comment begins, or -1.
func commentStart(s string) int {
	loc := envComment.FindStringIndex(s)
	if loc == nil {
		return -1
	}
	return loc[0]
}

// parseEnvFile reads KEY=VALUE lines. It skips blank and '#' lines, ignores an
// `export` prefix and reads the value with envValue.
func parseEnvFile(r io.Reader) (map[string]string, error) {
	values := make(map[string]string)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	lineNum := 0
	for sc.Scan() {
		lineNum++
		line := sc.Text()
		if lineNum == 1 {
			line = strings.TrimPrefix(line, "\ufeff") // see TrimBOM
		}
		line = strings.TrimLeft(line, " \t")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "export"); ok && strings.TrimLeft(rest, " \t") != rest {
			line = rest
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("line %d: missing '=' separator", lineNum)
		}
		key = strings.TrimSpace(key)
		values[key] = envValue(val)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return values, nil
}
