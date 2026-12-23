// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package render

import (
	"embed"
	"fmt"
	"path/filepath"

	"github.com/runwisp/runwisp/apps/runwisp/internal/notify"
)

//go:embed defaults/*
var defaults embed.FS

func LoadDefaultTemplate(name string) (string, error) {
	for _, ext := range []string{".tmpl.json", ".tmpl.html", ".tmpl.txt"} {
		path := filepath.ToSlash(filepath.Join("defaults", name+ext))
		b, err := defaults.ReadFile(path)
		if err == nil {
			return string(b), nil
		}
	}
	return "", fmt.Errorf("no embedded template for %q", name)
}

func DefaultTitle(ev *notify.Event) string {
	if ev == nil {
		return ""
	}
	return ev.Kind.Title(ev)
}
