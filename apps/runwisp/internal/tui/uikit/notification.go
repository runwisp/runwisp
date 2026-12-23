// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package uikit

import (
	"fmt"
	"image/color"

	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
)

// NotificationTitle falls back to the kind, and adds "×N" when several
// occurrences were coalesced.
func NotificationTitle(n server.NotificationDTO) string {
	title := n.Title
	if title == "" {
		title = n.Kind
	}
	if n.Count > 1 {
		title = fmt.Sprintf("%s ×%d", title, n.Count)
	}
	return title
}

func SeverityColor(severity string) color.Color {
	switch severity {
	case "error":
		return ColorError
	case "warn":
		return ColorWarning
	default:
		return ColorSuccess
	}
}
