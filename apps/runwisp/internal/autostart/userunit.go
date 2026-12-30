// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package autostart

import (
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// UserUnit is an installed per-user unit and the settings it runs with.
type UserUnit struct {
	InstallOptions
	Fingerprint string
}

// FindUserUnit finds the per-user unit under home. Its name depends on the folder
// it was installed from, so from elsewhere only a sole unit counts: of several,
// nothing says which one is meant.
func FindUserUnit(home, fingerprint string) (UserUnit, bool) {
	_, path := ScopeCandidates(Deps{Home: home, Fingerprint: fingerprint})
	if path == "" {
		return UserUnit{}, false
	}
	prefix, suffix, _ := strings.Cut(filepath.Base(path), fingerprint)
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		return UserUnit{}, false
	}
	var found []UserUnit
	for _, e := range entries {
		name, hasPrefix := strings.CutPrefix(e.Name(), prefix)
		name, hasSuffix := strings.CutSuffix(name, suffix)
		if !hasPrefix || !hasSuffix {
			continue
		}
		body, err := os.ReadFile(filepath.Join(filepath.Dir(path), e.Name()))
		if err != nil || !extractMarkers(body).managed {
			continue
		}
		opts, ok := ParseUnit(body)
		if !ok {
			continue
		}
		unit := UserUnit{InstallOptions: opts, Fingerprint: name}
		if name == fingerprint {
			return unit, true
		}
		found = append(found, unit)
	}
	if len(found) != 1 {
		return UserUnit{}, false
	}
	return found[0], true
}

// ParseUnit reads back the binary and flags of a unit or plist this package
// rendered. ok is false for anything else.
func ParseUnit(body []byte) (opts InstallOptions, ok bool) {
	if strings.HasPrefix(string(body), "<?xml") {
		return parseArgs(plistArguments(body))
	}
	return ParseExecStart(body)
}

// plistArguments returns the strings of the plist's only array.
func plistArguments(body []byte) []string {
	dec := xml.NewDecoder(strings.NewReader(string(body)))
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil
		}
		start, ok := tok.(xml.StartElement)
		if !ok || start.Name.Local != "array" {
			continue
		}
		var array struct {
			Strings []string `xml:"string"`
		}
		if err := dec.DecodeElement(&array, &start); err != nil && !errors.Is(err, io.EOF) {
			return nil
		}
		return array.Strings
	}
}
