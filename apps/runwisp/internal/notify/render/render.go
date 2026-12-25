// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package render produces provider-specific message bodies from notify.Event
// through text/template. Defaults are embedded; a channel may override its
// template with a file.
package render

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"strings"
	"text/template"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
)

type RenderedMessage struct {
	Body  []byte
	Title string
}

type Renderer interface {
	Render(*notify.Event) (RenderedMessage, error)
}

// TemplateContext holds the per-daemon values templates can use. All are
// optional, and what depends on a missing one is left out of the message.
// ExternalURL is read at render time, so a URL detected after startup applies.
type TemplateContext struct {
	ExternalURL func() string
	// Name is [daemon] name; instanceName prefers it over Fingerprint.
	Name        string
	Fingerprint string
	OutputTail  func(logPath string, maxLines, maxBytes int) string
}

func (c TemplateContext) externalURL() string {
	if c.ExternalURL == nil {
		return ""
	}
	return c.ExternalURL()
}

type TemplateRenderer struct {
	tmpl    *template.Template
	titleFn func(*notify.Event) string
}

// NewTemplateRenderer parses src with the shared FuncMap bound to ctx. titleFn
// produces the title.
func NewTemplateRenderer(name, src string, titleFn func(*notify.Event) string, ctx TemplateContext) (*TemplateRenderer, error) {
	t, err := template.New(name).Funcs(funcMap(ctx)).Parse(src)
	if err != nil {
		return nil, fmt.Errorf("parse template %q: %w", name, err)
	}
	return &TemplateRenderer{tmpl: t, titleFn: titleFn}, nil
}

func (r *TemplateRenderer) Render(ev *notify.Event) (RenderedMessage, error) {
	var buf bytes.Buffer
	if err := r.tmpl.Execute(&buf, ev); err != nil {
		return RenderedMessage{}, fmt.Errorf("render: %w", err)
	}
	title := ""
	if r.titleFn != nil {
		title = r.titleFn(ev)
	}
	return RenderedMessage{
		Body:  buf.Bytes(),
		Title: title,
	}, nil
}

func funcMap(ctx TemplateContext) template.FuncMap {
	return template.FuncMap{
		"upper":         strings.ToUpper,
		"lower":         strings.ToLower,
		"trim":          strings.TrimSpace,
		"htmlEsc":       html.EscapeString,
		"jsonStr":       jsonEscape,
		"tgEscape":      tgEscape,
		"slackEsc":      slackEscape,
		"slackCode":     slackCode,
		"discordEsc":    discordEscape,
		"discordCode":   breakFences,
		"timeRFC":       func(t time.Time) string { return t.Format(time.RFC3339) },
		"emoji":         severityEmoji,
		"statusEmoji":   statusEmoji,
		"statusVerb":    statusVerb,
		"humanTime":     humanTime,
		"humanDuration": textutil.FormatDuration,
		"runDuration":   runDuration,
		"triggerPhrase": triggerPhrase,
		"eventSentence": eventSentence,
		"eventTrigger":  eventTrigger,
		"linkLabel":     linkLabel,
		"runURL":        func(r *model.Run) string { return runURL(ctx.externalURL(), r) },
		"taskURL":       func(name string) string { return taskURL(ctx.externalURL(), name) },
		"outputTail": func(ev *notify.Event) string {
			if ctx.OutputTail == nil || ev == nil {
				return ""
			}
			if ranAgent(ev) {
				if answer := agentAnswer(ev.LogPath); answer != "" {
					return answer
				}
			}
			return ctx.OutputTail(ev.LogPath, 3, 300)
		},
		"showsOutput":  showsOutput,
		"fingerprint":  func() string { return ctx.Fingerprint },
		"instanceName": func() string { return cmp.Or(ctx.Name, ctx.Fingerprint) },
	}
}

// showsOutput reports whether the built-in messages quote what the run printed:
// when it failed, and when it was an agent's, whose answer is the point of it.
func showsOutput(ev *notify.Event) bool {
	switch ev.Kind {
	case notify.KindRunFailed, notify.KindRunTimeout:
		return true
	case notify.KindRunSucceeded:
		return ranAgent(ev)
	default:
		return false
	}
}

func ranAgent(ev *notify.Event) bool { return ev.Run != nil && ev.Run.ChatID != nil }

func jsonEscape(s string) string {
	b, _ := json.Marshal(s)
	return string(b[1 : len(b)-1])
}

// tgEscape escapes what Telegram's HTML mode treats as markup.
func tgEscape(s string) string {
	r := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&quot;",
	)
	return r.Replace(s)
}

// slackEscape escapes Slack's control characters, so user text can't form a
// <!channel> mention or a link.
func slackEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

func slackCode(s string) string {
	return breakFences(slackEscape(s))
}

// breakFences keeps s from closing the ``` block it is put in. Slack and Discord
// have no escape for a backtick there, so a zero-width space follows each.
func breakFences(s string) string {
	return strings.ReplaceAll(s, "`", "`\u200b")
}

// discordEscape shows s as it is, so a command an agent asks to run doesn't lose
// its * and _ to Markdown.
func discordEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, "*", `\*`, "_", `\_`, "~", `\~`, "`", "\\`", "|", `\|`, "[", `\[`, "<", `\<`, ">", `\>`, "#", `\#`).Replace(s)
}

func severityEmoji(s notify.Severity) string {
	switch s {
	case notify.SevError:
		return ":rotating_light:"
	case notify.SevWarn:
		return ":warning:"
	default:
		return ":information_source:"
	}
}

// kindStatus holds each kind's emoji and the verb completing "<task> <verb>".
// Keep the phrasing in step with notify.Kind.Title.
var kindStatus = map[notify.Kind]struct{ emoji, verb string }{
	notify.KindRunFailed:            {"❌", "failed"},
	notify.KindRunSucceeded:         {"✅", "succeeded"},
	notify.KindRunRecovered:         {"💚", "recovered"},
	notify.KindRunTimeout:           {"⏱️", "timed out"},
	notify.KindRunStopped:           {"⏹️", "was stopped"},
	notify.KindRunCrashed:           {"💥", "crashed"},
	notify.KindRunMissed:            {"🕳️", "missed a scheduled run"},
	notify.KindServiceFatal:         {"🛑", "gave up restarting"},
	notify.KindRunStarted:           {"▶️", "started"},
	notify.KindRunLongRunning:       {"⏳", "is still running"},
	notify.KindRunNeedsInput:        {"🙋", "needs your approval"},
	notify.KindLogDiskPressure:      {"💾", "log output paused"},
	notify.KindNotifyDeliveryFailed: {"⚠️", "delivery failed"},
}

func statusEmoji(k notify.Kind) string { return kindStatus[k].emoji }

func statusVerb(k notify.Kind) string {
	return cmp.Or(kindStatus[k].verb, string(k))
}

// humanTime uses the time's own location, which is the scheduler's zone for
// events from the bridge.
func humanTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format("2 Jan, 15:04")
}

func runDuration(r *model.Run) string {
	if r == nil {
		return ""
	}
	d, ok := r.Duration()
	if !ok {
		return ""
	}
	return textutil.FormatDuration(d)
}

func triggerPhrase(t model.TriggeredBy) string {
	switch t {
	case model.TriggeredByCron:
		return "Scheduled run"
	case model.TriggeredByAPI:
		return "Triggered via the REST API"
	case model.TriggeredByUI:
		return "Triggered from the UI"
	case model.TriggeredByCLI:
		return "Triggered from the CLI"
	case model.TriggeredByStation:
		return "Triggered from the control plane"
	case model.TriggeredByService:
		return "Service auto-started"
	case model.TriggeredByStartup:
		return "Ran on daemon startup"
	case model.TriggeredByHook:
		return "Triggered by a hook"
	default:
		if t == "" {
			return "Run"
		}
		return string(t)
	}
}

// eventSentence is the one source of the per-kind phrasing. It returns plain
// text; callers apply the provider's escaping.
func eventSentence(e *notify.Event) string {
	return kindSentence(e) + coalescedSuffix(e)
}

// coalescedSuffix says that this message stands in for several held repeats,
// which would otherwise read like a single occurrence.
func coalescedSuffix(e *notify.Event) string {
	if e == nil || e.Extra == nil {
		return ""
	}
	n, ok := e.Extra["coalesced_count"].(int)
	if !ok || n < 2 {
		return ""
	}
	return fmt.Sprintf(" (×%d — earlier repeats coalesced into this alert)", n)
}

func kindSentence(e *notify.Event) string {
	switch e.Kind {
	case notify.KindRunFailed:
		return failedSentence(e)
	case notify.KindRunSucceeded:
		return succeededSentence(e)
	case notify.KindRunRecovered:
		return "Run succeeded after a failed run."
	case notify.KindRunTimeout:
		return timeoutSentence(e)
	case notify.KindRunStopped:
		return stoppedSentence(e)
	case notify.KindRunCrashed:
		return crashedSentence(e)
	case notify.KindRunMissed:
		return missedSentence(e)
	case notify.KindRunStarted:
		return "Run started."
	case notify.KindRunLongRunning:
		return longRunningSentence(e)
	case notify.KindRunNeedsInput:
		return "The agent asks to use " + e.Reason
	case notify.KindLogDiskPressure:
		return "Disk pressure is high; log capture is paused for this task until disk space is recovered."
	case notify.KindNotifyDeliveryFailed:
		return deliveryFailedSentence(e)
	default:
		return defaultSentence(e)
	}
}

func failedSentence(e *notify.Event) string {
	if e.Run != nil && e.Run.EndReason != nil {
		// A policy kill: the exit code is the kill signal's, not the task's.
		switch *e.Run.EndReason {
		case model.ReasonUnhealthy:
			return durationSentence("Stopped for failing its health check", e.Run)
		case model.ReasonContainerDown:
			return "Did not run: its container was not running."
		case model.ReasonLogOverflow:
			return durationSentence("Killed for exceeding log_max_size", e.Run)
		case model.ReasonOutOfMemory:
			return durationSentence("Killed for using more than max_memory", e.Run)
		case model.ReasonAgentFailed:
			return durationSentence("The agent failed", e.Run)
		}
	}
	code := "?"
	if e.Run != nil {
		code = fmt.Sprintf("%d", e.Run.ExitCode())
	}
	return durationSentence("Exited with code "+code, e.Run)
}

func durationSentence(verb string, run *model.Run) string {
	if d := runDuration(run); d != "" {
		return fmt.Sprintf("%s after %s.", verb, d)
	}
	return verb + "."
}

func succeededSentence(e *notify.Event) string {
	if d := runDuration(e.Run); d != "" {
		return fmt.Sprintf("Completed in %s.", d)
	}
	return "Completed."
}

func timeoutSentence(e *notify.Event) string {
	if d := runDuration(e.Run); d != "" {
		return fmt.Sprintf("The task was killed after the configured timeout (%s elapsed).", d)
	}
	return "The task was killed after the configured timeout."
}

func longRunningSentence(e *notify.Event) string {
	if ms, ok := e.Extra["elapsed_ms"].(int64); ok {
		return fmt.Sprintf("The run is still going after %s.", textutil.FormatDuration(time.Duration(ms)*time.Millisecond))
	}
	return "The run is still going."
}

func stoppedSentence(e *notify.Event) string {
	verb := "Stopped manually"
	if e.Run != nil && e.Run.EndReason != nil && *e.Run.EndReason == model.ReasonDaemonStopped {
		verb = "Stopped by daemon shutdown"
	}
	return durationSentence(verb, e.Run)
}

func crashedSentence(e *notify.Event) string {
	if e.Reason != "" {
		return fmt.Sprintf("The process couldn't start: %s.", e.Reason)
	}
	return "The process couldn't start."
}

// missedSentence prints the reason as it is: detection already wrote a full
// sentence.
func missedSentence(e *notify.Event) string {
	if e.Reason != "" {
		return e.Reason
	}
	return "A scheduled run was missed while the daemon was down."
}

func deliveryFailedSentence(e *notify.Event) string {
	if e.Reason != "" {
		return fmt.Sprintf("A notification could not be delivered: %s.", e.Reason)
	}
	return "A notification could not be delivered."
}

func defaultSentence(e *notify.Event) string {
	if e.Reason != "" {
		return e.Reason
	}
	return statusVerb(e.Kind) + "."
}

// eventTrigger returns the trigger phrase; the template adds the separator,
// time and period.
func eventTrigger(e *notify.Event) string {
	if e.Run == nil {
		return "Event"
	}
	return triggerPhrase(e.Run.TriggeredBy)
}

func linkLabel(k notify.Kind) string {
	switch k {
	case notify.KindRunFailed:
		return "View full run"
	case notify.KindLogDiskPressure:
		return "Open task"
	default:
		return "View run"
	}
}

// runURL links to a run in the dashboard, or "" without an external URL or run,
// so the template drops the line.
func runURL(externalURL string, r *model.Run) string {
	if externalURL == "" || r == nil || r.TaskName == "" || r.ID == "" {
		return ""
	}
	return fmt.Sprintf("%s/tasks/%s/%s", externalURL, url.PathEscape(r.TaskName), url.PathEscape(r.ID))
}

// taskURL links to a task's page, for log.disk_pressure, which has no run.
func taskURL(externalURL, taskName string) string {
	if externalURL == "" || taskName == "" {
		return ""
	}
	return fmt.Sprintf("%s/tasks/%s", externalURL, url.PathEscape(taskName))
}
