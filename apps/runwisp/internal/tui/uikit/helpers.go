// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package uikit

import (
	"fmt"
	"image/color"
	"math"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
)

// SidebarWidth is the fixed width of the left sidebar panel in cells.
const SidebarWidth = 28

// MaxContentWidth bounds the list and table pages on wide terminals so a
// table doesn't stretch edge-to-edge. Any extra width is filled with the app
// background (pages center in it). It leaves room for Home's widest table
// (CPU, RAM and OUTPUT included) plus its scrollbar. The dashboard, a grid of
// panels, takes the whole main pane instead.
const MaxContentWidth = 125

// TitleBandHeight is how many rows TitleBand takes.
const TitleBandHeight = 3

// TitleBand is a page's title band, w cells wide: the title in bold and the
// detail muted after it, between two empty band rows. No trailing newline.
func TitleBand(w int, title, detail string) string {
	band := FillBg(w, ColorBgLight)
	line := OnBg(ColorBgLight, ColorTextBright).Bold(true).Render("  " + title)
	if detail != "" {
		line += OnBg(ColorBgLight, ColorTextMuted).Render("  ·  " + detail)
	}
	return band + "\n" + PadLine(line, w, ColorBgLight) + "\n" + band
}

// OnBg is an ink that draws fg text on a bg fill.
func OnBg(bg, fg color.Color) Ink { return Ink{bg: bg, fg: fg} }

// Ink colours runs of text. A page draws hundreds per frame, so it writes the
// colour codes straight out: the same bytes as lipgloss without its layout
// passes. Style is the way to padding, width and the rest of the box model.
type Ink struct {
	bg, fg       color.Color
	bold, italic bool
}

func (k Ink) Foreground(fg color.Color) Ink { k.fg = fg; return k }
func (k Ink) Bold(on bool) Ink              { k.bold = on; return k }
func (k Ink) Italic(on bool) Ink            { k.italic = on; return k }

// Style is the ink as a lipgloss style.
func (k Ink) Style() lipgloss.Style {
	return lipgloss.NewStyle().Background(k.bg).Foreground(k.fg).Bold(k.bold).Italic(k.italic)
}

// Render returns text in the ink's colours.
func (k Ink) Render(text string) string {
	if strings.ContainsAny(text, "\t\n") {
		return k.Style().Render(text) // tabs expand, lines pad to one width
	}
	return k.sgr().Styled(text)
}

// sgr is the ink's opening colour codes.
func (k Ink) sgr() ansi.Style {
	s := make(ansi.Style, 0, 4)
	if k.bold {
		s = s.Bold()
	}
	if k.italic {
		s = s.Italic(true)
	}
	if k.fg != nil {
		s = s.ForegroundColor(k.fg)
	}
	if k.bg != nil {
		s = s.BackgroundColor(k.bg)
	}
	return s
}

// InputStyles dresses a text input in the palette on a bg surface. Left at
// bubbles' defaults it paints ANSI greys outside the palette, the focused
// cursor reverses against the terminal default into a white block, and the
// prompt, text and padding fall back to the terminal background.
func InputStyles(bg color.Color) textinput.Styles {
	state := textinput.StyleState{
		Prompt:      OnBg(bg, ColorTextMuted).Style(),
		Text:        OnBg(bg, ColorText).Style(),
		Placeholder: OnBg(bg, ColorTextMuted).Style(),
		Suggestion:  OnBg(bg, ColorTextMuted).Style(),
	}
	styles := textinput.DefaultStyles(true)
	styles.Focused = state
	styles.Blurred = state
	styles.Cursor.Color = ColorPrimary
	return styles
}

// PadLine right-pads content with a styled-background space run so the row
// fills `width` cells without losing the background colour when terminals
// trim trailing whitespace.
func PadLine(content string, width int, bg color.Color) string {
	contentWidth := VisibleWidth(content)
	if contentWidth >= width {
		return content
	}
	return content + FillBg(width-contentWidth, bg)
}

// WriteLine writes content as one full-width row on a bg fill.
func WriteLine(b *strings.Builder, content string, width int, bg color.Color) {
	b.WriteString(PadLine(content, width, bg))
	b.WriteString("\n")
}

// FormatDuration renders a run's elapsed time. When EndedAt is nil the duration
// is measured against time.Now() so live cells tick forward.
func FormatDuration(run model.Run) string {
	d, ok := run.Duration()
	if !ok {
		if run.StartedAt == nil {
			return "—"
		}
		d = time.Since(*run.StartedAt)
	}
	return FormatElapsed(d)
}

// FormatElapsed is textutil.FormatDuration with whole milliseconds below one
// second ("22ms" rather than "0.0s"), matching the web UI's run tables. Most
// cron runs finish in well under a second, so the tenths would all read 0.0s.
func FormatElapsed(d time.Duration) string {
	if d > 0 && d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	return textutil.FormatDuration(d)
}

// ShortRunID is the "#XXXXXXXX" tag a run goes by in headers and lists: the
// last 8 characters of its ULID, the random part, so siblings differ.
func ShortRunID(id string) string {
	return "#" + id[max(len(id)-8, 0):]
}

// FormatUsage renders live usage as "CPU 12% · 48 MB" (100% is the whole machine).
func FormatUsage(u model.ResourceUsage) string {
	return "CPU " + FormatCPU(u.CPUPercent) + " · " + config.FormatByteSize(u.MemoryBytes)
}

// FormatCPU renders a CPU share like the web UI: "0%", "<0.1%", "0.3%", "42%".
// One decimal only below 10%, and light use never reads as idle.
func FormatCPU(percent float64) string {
	switch {
	case percent <= 0:
		return "0%"
	case percent < 0.05:
		return "<0.1%"
	case percent < 10:
		return strconv.FormatFloat(math.Round(percent*10)/10, 'f', -1, 64) + "%"
	}
	return fmt.Sprintf("%.0f%%", percent)
}

// ResolveLocation returns the zone for an IANA name (the daemon's resolved
// timezone), falling back to the process zone when the name is empty or unknown.
func ResolveLocation(name string) *time.Location {
	if name == "" {
		return time.Local
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return time.Local
	}
	return loc
}

// ScheduleLabel is how a task's trigger reads in lists and headers: "service ·
// 2 instances", its cron expression, or "manual".
func ScheduleLabel(t *model.Task) string {
	switch {
	case t.Kind.IsService():
		return "service · " + InstancesLabel(t.Instances)
	case t.Cron != "":
		return t.Cron
	}
	return "manual"
}

// InstancesLabel reads "1 instance" or "3 instances"; a service always runs
// at least one.
func InstancesLabel(n int) string {
	n = max(n, 1)
	if n == 1 {
		return "1 instance"
	}
	return fmt.Sprintf("%d instances", n)
}

// FormatTimestamp renders a timestamp as "2006-01-02 15:04:05" in loc. A nil loc
// means the process zone.
func FormatTimestamp(t time.Time, loc *time.Location) string {
	if loc == nil {
		loc = time.Local
	}
	return t.In(loc).Format("2006-01-02 15:04:05")
}

// RelativeTime returns a short human string ("just now", "5m ago",
// "1d ago"). Keep parity with
// formatAge in packages/ui/src/lib/utils/format.ts. An unknown (zero) time is "".
func RelativeTime(t, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := now.Sub(t)
	switch {
	case d < 30*time.Second:
		return "just now"
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 30*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	case d < 365*24*time.Hour:
		months := int(d.Hours() / 24 / 30)
		if months <= 1 {
			return "1mo ago"
		}
		return fmt.Sprintf("%dmo ago", months)
	default:
		years := int(d.Hours() / 24 / 365)
		if years <= 1 {
			return "1y ago"
		}
		return fmt.Sprintf("%dy ago", years)
	}
}

// StampParts splits when t happened, as now sees it in loc (nil means the
// process zone), into the date ("" when it's today), the clock and how long
// ago: "", "14:32", "5m ago" or "Dec 12", "23:10", "1d ago". The clock is
// what lines up with other logs, the age is what tells a fresh run apart.
func StampParts(t, now time.Time, loc *time.Location) (date, clock, age string) {
	if loc == nil {
		loc = time.Local
	}
	lt, ln := t.In(loc), now.In(loc)
	if y, m, d := lt.Date(); y != ln.Year() || m != ln.Month() || d != ln.Day() {
		date = lt.Format("Jan _2")
	}
	return date, lt.Format("15:04"), RelativeTime(t, now)
}

// FormatWhen is StampParts on one line: "14:32 · 5m ago",
// "Dec 12 23:10 · 1d ago".
func FormatWhen(t, now time.Time, loc *time.Location) string {
	date, clock, age := StampParts(t, now, loc)
	return strings.TrimPrefix(date+" "+clock, " ") + " · " + age
}
