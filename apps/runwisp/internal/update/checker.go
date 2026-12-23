// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package update polls concierge.runwisp.com for the latest release and reports
// whether this daemon is out of date. The check is best-effort: a failure is
// swallowed and never blocks the daemon. upgrade.go backs `runwisp upgrade`, which
// only runs when the operator asks.
package update

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/mod/semver"

	"github.com/runwisp/runwisp/apps/runwisp/internal/version"
)

// DefaultBaseURL is the concierge endpoint.
const DefaultBaseURL = "https://concierge.runwisp.com"

const (
	// fallbackInterval applies when the request failed or carried no usable ttl.
	fallbackInterval = 6 * time.Hour
	// minInterval clamps the server's ttl, so a misconfigured concierge can't make
	// the daemon hammer it.
	minInterval    = 1 * time.Hour
	requestTimeout = 10 * time.Second
)

// checkResponse mirrors the /v1/check 200 body.
type checkResponse struct {
	Version    string `json:"version"`
	Prerelease bool   `json:"prerelease"`
	TTL        int    `json:"ttl"`
}

// Checker owns the update state and the goroutine that refreshes it. The zero value
// is not usable; construct it with NewChecker.
type Checker struct {
	current string // running daemon version (may lack a leading "v")
	os      string
	arch    string
	source  string // install channel, see InstallSource
	// eligible is false in CI and for builds outside the release workflow
	// (version.Official), which never check.
	eligible bool

	baseURL string
	client  *http.Client
	wake    chan struct{} // nudges Run when SetEnabled flips the toggle

	mu        sync.RWMutex
	enabled   bool
	available bool
	latest    string
	// cancelCheck cancels the check in flight, if any.
	cancelCheck context.CancelFunc
}

// NewChecker builds a checker for the running build. goos and goarch are only sent
// for stats; enabled is the [daemon] check_updates toggle.
func NewChecker(current, goos, goarch string, enabled bool) *Checker {
	return &Checker{
		current:  current,
		os:       goos,
		arch:     goarch,
		source:   InstallSource(),
		eligible: version.IsOfficial() && !InCI(os.Getenv("CI")),
		enabled:  enabled,
		baseURL:  DefaultBaseURL,
		client:   &http.Client{Timeout: requestTimeout},
		wake:     make(chan struct{}, 1),
	}
}

// SetEnabled applies a reloaded check_updates. Turning it on checks right away;
// turning it off cancels a check in flight and clears the result, since nothing
// would keep it current.
func (c *Checker) SetEnabled(enabled bool) {
	c.mu.Lock()
	changed := c.enabled != enabled
	c.enabled = enabled
	if !enabled {
		c.available, c.latest = false, ""
		if c.cancelCheck != nil {
			c.cancelCheck()
		}
	}
	c.mu.Unlock()
	if changed {
		select {
		case c.wake <- struct{}{}:
		default:
		}
	}
}

// startCheck returns a context that SetEnabled(false) cancels, or false while
// checking is off. Pair with finishCheck.
func (c *Checker) startCheck(ctx context.Context) (context.Context, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.enabled {
		return nil, false
	}
	checkCtx, cancel := context.WithCancel(ctx)
	c.cancelCheck = cancel
	return checkCtx, true
}

func (c *Checker) finishCheck() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cancelCheck()
	c.cancelCheck = nil
}

// InstallSource reports how this binary was installed. Every channel ships the same
// binary, so it can't be baked in: the Docker image and npm wrapper set
// RUNWISP_INSTALL_SOURCE, and the other channels write a .runwisp-source file next
// to the binary, which also covers a daemon started without the wrapper.
func InstallSource() string {
	if s := os.Getenv("RUNWISP_INSTALL_SOURCE"); s != "" {
		return s
	}
	if exe, err := Executable(); err == nil {
		if b, err := os.ReadFile(filepath.Join(filepath.Dir(exe), ".runwisp-source")); err == nil {
			if s := strings.TrimSpace(string(b)); s != "" {
				return s
			}
		}
	}
	return "other"
}

// Executable is the running binary's real path, symlinks resolved.
func Executable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

// Status reports whether a newer release exists and its version as concierge
// returned it ("v0.3.0"). Safe for concurrent use.
func (c *Checker) Status() (available bool, latest string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.available, c.latest
}

// Run checks at once and then again after each response's ttl, until ctx is
// cancelled. An ineligible build returns immediately without any request; a
// disabled checker idles until SetEnabled turns it on.
func (c *Checker) Run(ctx context.Context) {
	if !c.eligible || !IsRelease(c.current) {
		return
	}
	for {
		var next <-chan time.Time // nil while disabled: wait for a wake only
		if checkCtx, ok := c.startCheck(ctx); ok {
			next = time.After(c.checkOnce(checkCtx))
			c.finishCheck()
		}
		select {
		case <-ctx.Done():
			return
		case <-next:
		case <-c.wake:
		}
	}
}

// checkOnce performs one GET and returns how long to wait before the next. A
// failure keeps the last known state, so an indicator that is lit stays lit through
// an outage.
func (c *Checker) checkOnce(ctx context.Context) time.Duration {
	resp, err := c.fetch(ctx)
	if err != nil {
		slog.Debug("update check failed", "err", err)
		return fallbackInterval
	}

	available := !resp.Prerelease && IsNewer(resp.Version, c.current)
	c.mu.Lock()
	if c.enabled { // turned off mid-request: keep the cleared state
		c.available = available
		c.latest = resp.Version
	}
	c.mu.Unlock()

	if resp.TTL <= 0 {
		return fallbackInterval
	}
	return max(time.Duration(resp.TTL)*time.Second, minInterval)
}

func (c *Checker) fetch(ctx context.Context) (checkResponse, error) {
	q := url.Values{}
	q.Set("current", c.current)
	q.Set("os", c.os)
	q.Set("arch", c.arch)
	q.Set("source", c.source)
	u := c.baseURL + "/v1/check?" + q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return checkResponse{}, err
	}
	req.Header.Set("User-Agent", "runwisp/"+c.current)
	req.Header.Set("Accept", "application/json")

	res, err := c.client.Do(req)
	if err != nil {
		return checkResponse{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return checkResponse{}, errors.New("unexpected status " + http.StatusText(res.StatusCode))
	}

	var body checkResponse
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		return checkResponse{}, err
	}
	return body, nil
}

// InCI reports whether the CI variable marks a CI run. A daemon started there is
// not an install and must not count as one.
func InCI(ci string) bool {
	switch strings.ToLower(strings.TrimSpace(ci)) {
	case "", "0", "false":
		return false
	}
	return true
}

// IsRelease reports whether current is a published release. Any 0.0.0 base, such as
// the default "0.0.0-dev", is a dev build and never checks.
func IsRelease(current string) bool {
	base := normalize(current)
	if i := strings.IndexAny(base, "-+"); i >= 0 {
		base = base[:i]
	}
	return semver.IsValid(base) && base != "v0.0.0"
}

func IsNewer(latest, current string) bool {
	lv, cv := normalize(latest), normalize(current)
	if !semver.IsValid(lv) || !semver.IsValid(cv) {
		return false
	}
	return semver.Compare(lv, cv) > 0
}

// normalize adds the leading "v" that golang.org/x/mod/semver requires.
func normalize(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || strings.HasPrefix(v, "v") {
		return v
	}
	return "v" + v
}
