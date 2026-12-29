// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package basepath normalizes the optional public URL prefix under which the
// daemon serves its HTTP surface.
package basepath

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

var segmentChars = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)

// Normalize returns "" for root and a canonical "/segment/..." path otherwise.
// Only unescaped URL path characters are accepted; percent escapes, query and
// fragment would make routing and cookie paths ambiguous.
func Normalize(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "/" {
		return "", nil
	}
	if !strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("base path %q must start with /", raw)
	}
	raw = strings.TrimRight(raw, "/")
	if raw == "" {
		return "", nil
	}
	if strings.Contains(raw, "//") || strings.ContainsAny(raw, "?#\\%") {
		return "", fmt.Errorf("base path %q must be a plain URL path without query, fragment or percent escapes", raw)
	}
	for _, seg := range strings.Split(strings.TrimPrefix(raw, "/"), "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("base path %q contains an empty or dot segment", raw)
		}
		if !segmentChars.MatchString(seg) {
			return "", fmt.Errorf("base path %q may only contain letters, digits and -._~", raw)
		}
	}
	return raw, nil
}

// Join prefixes an absolute application path with a normalized base path.
func Join(base, p string) string {
	if base == "" {
		return p
	}
	if p == "" || p == "/" {
		return base
	}
	return base + "/" + strings.TrimPrefix(p, "/")
}

// Strip removes base from p when p is at or below it. The second result says
// whether it matched.
func Strip(base, p string) (string, bool) {
	if base == "" {
		return p, true
	}
	if p == base {
		return "/", true
	}
	if strings.HasPrefix(p, base+"/") {
		return strings.TrimPrefix(p, base), true
	}
	return p, false
}

// ExternalURL makes a configured or detected public URL agree with base.
// The origin is kept and path+query are replaced by base.
func ExternalURL(raw, base string) string {
	if raw == "" || base == "" {
		return strings.TrimRight(raw, "/")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return raw
	}
	u.Path = base
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/")
}

// URLPath returns the path portion of a full URL, without a trailing slash.
func URLPath(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(u.Path, "/"), nil
}
