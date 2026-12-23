// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package autostart

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type ResolveBinaryOptions struct {
	ExecutablePath string
	EvalSymlinks   func(string) (string, error)
	HomeDir        string
	// Stat, when non-nil, makes ResolveBinary require a regular, executable
	// file: the unit bakes the path into a root-run ExecStart. Nil only in
	// tests without a real filesystem.
	Stat func(string) (os.FileInfo, error)
}

// ResolveBinary picks the binary path baked into the unit. It rejects transient
// locations outright (--force doesn't help) and returns a warning for awkward
// but acceptable ones.
func ResolveBinary(opts ResolveBinaryOptions) (path, warning string, err error) {
	exe := opts.ExecutablePath
	if exe == "" {
		return "", "", errors.New("resolve binary: empty executable path")
	}
	resolved := exe
	if opts.EvalSymlinks != nil {
		// Fail closed: this path ends up in a root-run ExecStart.
		r, err := opts.EvalSymlinks(exe)
		if err != nil {
			return "", "", fmt.Errorf("resolve binary %q: %w", exe, err)
		}
		if r != "" {
			resolved = r
		}
	}
	if !filepath.IsAbs(resolved) {
		abs, err := filepath.Abs(resolved)
		if err != nil {
			return "", "", fmt.Errorf("resolve binary: %w", err)
		}
		resolved = abs
	}
	resolved = homebrewOptPath(resolved)

	if reason := transientBinaryReason(resolved); reason != "" {
		return "", "", fmt.Errorf(
			"refusing to install service pointing at %s — %s; copy the binary to a stable path (e.g. ~/.local/bin/runwisp) and retry",
			resolved, reason,
		)
	}

	if opts.Stat != nil {
		info, err := opts.Stat(resolved)
		if err != nil {
			return "", "", fmt.Errorf("resolve binary %q: %w", resolved, err)
		}
		if mode := info.Mode(); !mode.IsRegular() {
			return "", "", fmt.Errorf("resolve binary %q: not a regular file", resolved)
		} else if mode.Perm()&0o111 == 0 {
			return "", "", fmt.Errorf("resolve binary %q: not executable", resolved)
		}
	}

	warning = awkwardBinaryWarning(resolved, opts.HomeDir)
	return resolved, warning, nil
}

// homebrewOptPath swaps a versioned Homebrew keg path for its stable
// <prefix>/opt symlink. `brew upgrade` deletes the old keg, which would leave
// the unit pointing at nothing.
func homebrewOptPath(p string) string {
	prefix, rest, ok := strings.Cut(p, "/Cellar/runwisp/")
	if !ok {
		return p
	}
	_, inKeg, ok := strings.Cut(rest, "/")
	if !ok {
		return p
	}
	return prefix + "/opt/runwisp/" + inKeg
}

// transientBinaryReason says why p won't survive a reboot (or the next
// `go run`). Empty means it will.
func transientBinaryReason(p string) string {
	// First, because `go run` paths usually live under /tmp too.
	if strings.Contains(p, "/go-build") && strings.Contains(p, "/exe/") {
		return "this looks like a `go run` cache path"
	}
	return transientPathReason(p, "/var/tmp is not a durable install location")
}

// transientPathReason says why p won't survive a reboot. Empty means it will.
// varTmpReason is the caller's own wording for the /var/tmp case.
func transientPathReason(p, varTmpReason string) string {
	// macOS resolves /tmp and /var to /private/tmp and /private/var.
	if rest, ok := strings.CutPrefix(p, "/private/"); ok {
		p = "/" + rest
	}
	switch {
	case strings.HasPrefix(p, "/tmp/"), p == "/tmp":
		return "/tmp is wiped on reboot"
	case strings.HasPrefix(p, "/var/tmp/"), p == "/var/tmp":
		return varTmpReason
	case strings.HasPrefix(p, "/dev/shm/"), p == "/dev/shm":
		return "/dev/shm is a tmpfs that is wiped on reboot"
	}
	return ""
}

// awkwardBinaryWarning returns a hint when the path works but is unfortunate.
func awkwardBinaryWarning(p, home string) string {
	if strings.Contains(p, " ") {
		return "binary path contains spaces; consider copying to ~/.local/bin/runwisp"
	}
	if home != "" {
		if strings.HasPrefix(p, filepath.Join(home, "go", "bin")+string(filepath.Separator)) {
			return "binary is under ~/go/bin; rebuilds will replace it. Consider copying to ~/.local/bin/runwisp."
		}
		if strings.HasPrefix(p, filepath.Join(home, ".cache")+string(filepath.Separator)) {
			return "binary is under ~/.cache; cache cleanup may delete it. Consider copying to ~/.local/bin/runwisp."
		}
	}
	return ""
}

type ResolveDataDirOptions struct {
	// Explicit is the --data value ("" or ".runwisp" for the default).
	Explicit string
	// ExplicitSet is true when the user actually passed --data.
	ExplicitSet bool

	HomeDir     string
	XDGDataHome string

	// BareDefaultHasDB says whether ./.runwisp holds a real DB. Injected so
	// ResolveDataDir does no I/O.
	BareDefaultHasDB bool
}

type ResolveDataDirResult struct {
	Path   string
	Action ResolveAction
	// Detail explains Action; for ResolveActionPrompt it is the Y/n question.
	Detail string
}

type ResolveAction int

const (
	ResolveActionAccept ResolveAction = iota
	// ResolveActionPrompt means ask the question in Detail (default yes).
	ResolveActionPrompt
	ResolveActionReject
	// ResolveActionWarn means print Detail as a warning and proceed.
	ResolveActionWarn
	// ResolveActionNotice means print Detail as a neutral line and proceed.
	ResolveActionNotice
)

// defaultDataDirFlag must match the --data default in cmd_root.go.
const defaultDataDirFlag = ".runwisp"

const configFileName = "runwisp.toml"

func xdgDataDir(home, xdg string) string {
	if xdg != "" {
		return filepath.Join(xdg, "runwisp")
	}
	if home != "" {
		return filepath.Join(home, ".local", "share", "runwisp")
	}
	return ""
}

// ResolveDataDir decides which data dir the unit uses. Pure: callers do the
// filesystem checks.
func ResolveDataDir(opts ResolveDataDirOptions) (ResolveDataDirResult, error) {
	xdg := xdgDataDir(opts.HomeDir, opts.XDGDataHome)

	if opts.ExplicitSet && opts.Explicit != "" && opts.Explicit != defaultDataDirFlag {
		// The unit runs with cwd=/, so a relative --data must be made absolute.
		abs := opts.Explicit
		relative := !filepath.IsAbs(abs)
		if relative {
			resolved, err := filepath.Abs(abs)
			if err != nil {
				return ResolveDataDirResult{}, fmt.Errorf("resolve data dir: %w", err)
			}
			abs = resolved
		}
		if reason := transientDataDirReason(abs); reason != "" {
			return ResolveDataDirResult{
				Action: ResolveActionReject,
				Detail: fmt.Sprintf("--data %q is not a durable location: %s.", opts.Explicit, reason),
			}, nil
		}
		res := ResolveDataDirResult{Path: abs, Action: ResolveActionAccept}
		switch {
		case strings.Contains(abs, " "):
			res.Action = ResolveActionWarn
			res.Detail = "data dir path contains spaces; this can confuse systemd Environment= parsing."
		case relative:
			res.Action = ResolveActionNotice
			res.Detail = fmt.Sprintf("Using data dir %s (resolved from %q).", abs, opts.Explicit)
		}
		return res, nil
	}

	if opts.BareDefaultHasDB {
		abs, err := filepath.Abs(defaultDataDirFlag)
		if err != nil {
			return ResolveDataDirResult{}, fmt.Errorf("resolve data dir: %w", err)
		}
		return ResolveDataDirResult{
			Path:   abs,
			Action: ResolveActionPrompt,
			Detail: fmt.Sprintf("Use existing data at %s?", abs),
		}, nil
	}

	if xdg == "" {
		return ResolveDataDirResult{}, errors.New("resolve data dir: HOME is unset and XDG_DATA_HOME is unset")
	}
	return ResolveDataDirResult{
		Path:   xdg,
		Action: ResolveActionPrompt,
		Detail: fmt.Sprintf("Use default data location %s?", xdg),
	}, nil
}

func transientDataDirReason(p string) string {
	return transientPathReason(p, "/var/tmp may be cleaned by tmpwatch")
}

type ResolveConfigOptions struct {
	Explicit    string
	ExplicitSet bool
	HomeDir     string
	XDGConfHome string
	XDGExists   bool
	BareExists  bool
}

// ResolveConfigPath returns the runwisp.toml path baked into the unit. The
// caller must check that the file exists.
func ResolveConfigPath(opts ResolveConfigOptions) (string, error) {
	xdg := XDGConfigPath(opts.HomeDir, opts.XDGConfHome)

	path := configFileName
	switch {
	case opts.ExplicitSet && opts.Explicit != "" && opts.Explicit != configFileName:
		path = opts.Explicit
	case opts.XDGExists, !opts.BareExists && xdg != "":
		// Neither exists: name the XDG path so the error suggests a good default.
		return xdg, nil
	}
	if filepath.IsAbs(path) {
		return path, nil
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve config: %w", err)
	}
	return abs, nil
}

// XDGConfigPath is empty when both arguments are.
func XDGConfigPath(home, xdg string) string {
	if xdg != "" {
		return filepath.Join(xdg, "runwisp", configFileName)
	}
	if home != "" {
		return filepath.Join(home, ".config", "runwisp", configFileName)
	}
	return ""
}

type WSLDetectInput struct {
	WSLDistroName string
	OSRelease     string
}

func DetectWSL(in WSLDetectInput) bool {
	if in.WSLDistroName != "" {
		return true
	}
	lower := strings.ToLower(in.OSRelease)
	return strings.Contains(lower, "microsoft") || strings.Contains(lower, "wsl")
}

func DetectWSLFromEnv() bool {
	data, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	return DetectWSL(WSLDetectInput{
		WSLDistroName: os.Getenv("WSL_DISTRO_NAME"),
		OSRelease:     string(data),
	})
}

// envPathOrDefault returns $PATH, or fallback when it is unset, as it may be
// under a non-interactive service manager.
func envPathOrDefault(fallback string) string {
	if p := os.Getenv("PATH"); p != "" {
		return p
	}
	return fallback
}
