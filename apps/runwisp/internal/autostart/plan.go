// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package autostart

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/pmezard/go-difflib/difflib"
)

// hashContent returns a short SHA-256. Twelve hex chars are enough for a drift
// check; this isn't a security boundary.
func hashContent(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:12]
}

// stripGeneratedHashes drops our own markers from a unit body before it is
// hashed: the hash can't depend on itself, and the cron marker records live
// state, not a setting. The binary's hash stays, so a reinstall from another
// build is an update.
func stripGeneratedHashes(body []byte) []byte {
	lines := slices.DeleteFunc(strings.Split(string(body), "\n"), func(l string) bool {
		key, _ := parseMarker(l)
		return key == markerConfigHash || key == markerMaskedCron
	})
	return []byte(strings.Join(lines, "\n"))
}

// SettingsHash hashes the settings rather than the rendered file, so a template
// comment change doesn't flip it.
func SettingsHash(opts InstallOptions) string {
	repr := fmt.Sprintf("bin=%s\nconfig=%s\ndata=%s\nhost=%s\nport=%d\nstop=%d\n",
		opts.Binary, opts.Config, opts.DataDir, opts.Host, opts.Port, stopSeconds(opts.StopTimeout))
	return hashContent([]byte(repr))
}

// stopSeconds rounds up to whole seconds. Unset falls back to 30s, because
// systemd reads TimeoutStopSec=0 as "wait forever".
func stopSeconds(d time.Duration) int {
	if d <= 0 {
		return 30
	}
	return int((d + time.Second - 1) / time.Second)
}

type parsedUnit struct {
	managed    bool
	configHash string
	binarySHA  string
	// maskedCron is the cron unit this file's marker names, empty if none. It
	// is what a later plain install carries forward and what lets uninstall
	// unmask that unit.
	maskedCron string
	// cronPrior is the state maskedCron was in before the take-over. Empty on
	// units written before that marker existed.
	cronPrior string
}

// managedMarkerBare is the marker without its comment leader, which differs
// between systemd ("#") and launchd ("<!--").
const managedMarkerBare = "Managed by runwisp service install — DO NOT EDIT"

const (
	markerConfigHash = "runwisp-config-hash"
	markerBinarySHA  = "runwisp-binary-sha256"
	markerMaskedCron = "runwisp-masked-cron"
	markerCronPrior  = "runwisp-cron-prior-state"
)

// parseMarker reads one "key: value" comment line, in the systemd "#" or the
// launchd "<!-- … -->" form. Any other line has an empty key.
func parseMarker(line string) (key, value string) {
	line = strings.TrimSpace(line)
	text, ok := strings.CutPrefix(line, "# ")
	if !ok {
		if text, ok = strings.CutPrefix(line, "<!--"); !ok {
			return "", ""
		}
		text = strings.TrimSuffix(text, "-->")
	}
	key, value, _ = strings.Cut(strings.TrimSpace(text), ":")
	return key, strings.TrimSpace(value)
}

func extractMarkers(body []byte) parsedUnit {
	out := parsedUnit{}
	for i, l := range strings.Split(string(body), "\n") {
		if i > 12 { // markers live in the first ~6 lines, allow some slack
			break
		}
		switch key, value := parseMarker(l); key {
		case managedMarkerBare:
			out.managed = true
		case markerConfigHash:
			out.configHash = value
		case markerBinarySHA:
			out.binarySHA = value
		case markerMaskedCron:
			out.maskedCron = value
		case markerCronPrior:
			out.cronPrior = value
		}
	}
	return out
}

// ClassifyExisting compares the on-disk unit with the desired content. The
// caller adds steps and resolved settings to the returned Plan.
func ClassifyExisting(fsys FileSystem, unitPath string, desired []byte, force bool) (Plan, error) {
	existing, err := fsys.ReadFile(unitPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Plan{
				Kind:        PlanInstall,
				Reason:      "no unit file at " + unitPath,
				UnitContent: string(desired),
			}, nil
		}
		return Plan{}, fmt.Errorf("read existing unit: %w", err)
	}

	parsed := extractMarkers(existing)
	if !parsed.managed {
		p := Plan{
			Kind:        PlanConflict,
			Reason:      "unit file is not managed by runwisp",
			UnitContent: string(desired),
		}
		if force {
			p.Kind = PlanUpdate
			p.Reason = "unit file is not managed by runwisp — proceeding because --force was passed"
			p.Diff = unifiedDiff(existing, desired, unitPath)
		}
		return p, nil
	}

	desiredHash := hashContent(stripGeneratedHashes(desired))
	existingHash := hashContent(stripGeneratedHashes(existing))
	if desiredHash == existingHash {
		return Plan{
			Kind:        PlanNoop,
			Reason:      "unit content is up to date",
			UnitContent: string(desired),
		}, nil
	}
	return Plan{
		Kind:        PlanUpdate,
		Reason:      "unit content has drifted",
		UnitContent: string(desired),
		Diff:        unifiedDiff(existing, desired, unitPath),
	}, nil
}

func ClassifyUninstall(fsys FileSystem, unitPath string, force bool) (Plan, error) {
	existing, err := fsys.ReadFile(unitPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Plan{
				Kind:   PlanNoop,
				Reason: "no unit file at " + unitPath,
			}, nil
		}
		return Plan{}, fmt.Errorf("read existing unit: %w", err)
	}
	parsed := extractMarkers(existing)
	if !parsed.managed && !force {
		return Plan{
			Kind:   PlanConflict,
			Reason: "unit file is not managed by runwisp — uninstall would remove a hand-written file; use --force to proceed",
		}, nil
	}
	return Plan{
		Kind:   PlanUninstall,
		Reason: "unit file is present and managed",
	}, nil
}

func unifiedDiff(oldB, newB []byte, label string) string {
	d := difflib.UnifiedDiff{
		A:        difflib.SplitLines(string(oldB)),
		B:        difflib.SplitLines(string(newB)),
		FromFile: label + " (on disk)",
		ToFile:   label + " (would write)",
		Context:  3,
	}
	out, _ := difflib.GetUnifiedDiffString(d)
	return out
}
