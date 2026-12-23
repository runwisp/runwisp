// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package uikit

import (
	"cmp"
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

const SidebarWidth = 28

// MaxContentWidth bounds the list and table pages on wide terminals. It leaves
// room for Home's widest table plus its scrollbar.
const MaxContentWidth = 125

const TitleBandHeight = 3

// TitleBand is a page's title band: bold title, muted detail, between two empty
// band rows. No trailing newline.
func TitleBand(w int, title, detail string) string {
	band := FillBg(w, ColorBgLight)
	line := OnBg(ColorBgLight, ColorTextBright).Bold(true).Render("  " + title)
	if detail != "" {
		line += OnBg(ColorBgLight, ColorTextMuted).Render("  ·  " + detail)
	}
	return band + "\n" + PadLine(line, w, ColorBgLight) + "\n" + band
}

func OnBg(bg, fg color.Color) Ink { return Ink{bg: bg, fg: fg} }

// Ink colours runs of text. A page draws hundreds per frame, so it writes the
// codes directly, the same bytes as lipgloss without its layout passes.
type Ink struct {
	bg, fg       color.Color
	bold, italic bool
}

func (k Ink) Foreground(fg color.Color) Ink { k.fg = fg; return k }
func (k Ink) Bold(on bool) Ink              { k.bold = on; return k }
func (k Ink) Italic(on bool) Ink            { k.italic = on; return k }

func (k Ink) Style() lipgloss.Style {
	return lipgloss.NewStyle().Background(k.bg).Foreground(k.fg).Bold(k.bold).Italic(k.italic)
}

func (k Ink) Render(text string) string {
	if strings.ContainsAny(text, "\t\n") {
		return k.Style().Render(text) // tabs expand, lines pad to one width
	}
	return k.sgr().Styled(text)
}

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

// InputStyles dresses a text input in the palette on a bg surface. Bubbles'
// defaults use greys outside it and the terminal's own background.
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

// PadLine pads content to width with painted spaces, as terminals trim trailing
// whitespace.
func PadLine(content string, width int, bg color.Color) string {
	contentWidth := VisibleWidth(content)
	if contentWidth >= width {
		return content
	}
	return content + FillBg(width-contentWidth, bg)
}

func WriteLine(b *strings.Builder, content string, width int, bg color.Color) {
	b.WriteString(PadLine(content, width, bg))
	b.WriteString("\n")
}

// FormatDuration measures a run without EndedAt against time.Now(), so live cells
// tick.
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
// second, where tenths would mostly read 0.0s. Matches the web UI's run tables.
func FormatElapsed(d time.Duration) string {
	if d > 0 && d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	return textutil.FormatDuration(d)
}

// ShortRunID is "#" plus the last 8 characters of the ULID, its random part, so
// siblings differ.
func ShortRunID(id string) string {
	return "#" + id[max(len(id)-8, 0):]
}

// FormatUsage renders live usage as "CPU 12% · 48 MB" (100% is the whole machine).
func FormatUsage(u model.ResourceUsage) string {
	return "CPU " + FormatCPU(u.CPUPercent) + " · " + config.FormatByteSize(u.MemoryBytes)
}

// FormatCPU matches the web UI: "0%", "<0.1%", "0.3%", "42%". Light use never
// reads as idle.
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

// ResolveLocation falls back to the process zone when the IANA name is empty or
// unknown.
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

// ScheduleLabel reads "service · 2 instances", the cron expression, or "manual".
func ScheduleLabel(t *model.Task) string {
	switch {
	case t.Kind.IsService():
		return "service · " + InstancesLabel(t.Instances)
	case t.Cron != "":
		return t.Cron
	}
	return "manual"
}

// InstancesLabel counts at least one, as a service always runs one.
func InstancesLabel(n int) string {
	n = max(n, 1)
	if n == 1 {
		return "1 instance"
	}
	return fmt.Sprintf("%d instances", n)
}

// FormatTimestamp uses the process zone when loc is nil.
func FormatTimestamp(t time.Time, loc *time.Location) string {
	return t.In(cmp.Or(loc, time.Local)).Format("2006-01-02 15:04:05")
}

// RelativeTime returns "just now", "5m ago" or "1d ago", and "" for a zero time.
// Keep parity with formatAge in packages/ui/src/lib/utils/format.ts.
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

// StampParts splits t in loc (nil means the process zone) into date, clock and
// age: "", "14:32", "5m ago" or "Dec 12", "23:10", "1d ago". date is "" for
// today.
func StampParts(t, now time.Time, loc *time.Location) (date, clock, age string) {
	loc = cmp.Or(loc, time.Local)
	lt, ln := t.In(loc), now.In(loc)
	if y, m, d := lt.Date(); y != ln.Year() || m != ln.Month() || d != ln.Day() {
		date = lt.Format("Jan _2")
	}
	return date, lt.Format("15:04"), RelativeTime(t, now)
}

// FormatWhen is StampParts on one line: "14:32 · 5m ago".
func FormatWhen(t, now time.Time, loc *time.Location) string {
	date, clock, age := StampParts(t, now, loc)
	return strings.TrimPrefix(date+" "+clock, " ") + " · " + age
}
