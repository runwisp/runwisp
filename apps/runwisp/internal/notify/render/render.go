// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package render produces provider-specific message bodies from notify.Event
// values via Go text/template. Defaults are embedded; per-channel overrides
// may supply a path on disk.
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

// RenderedMessage carries the output of a Renderer.
type RenderedMessage struct {
	Body  []byte
	Title string
}

// Renderer turns a notify.Event into a provider-specific message.
type Renderer interface {
	Render(*notify.Event) (RenderedMessage, error)
}

// TemplateContext carries per-daemon values that need to bind into the
// template's func map at construction time so individual channels don't
// have to know about base URLs, fingerprints, or how to read log files.
//
// All fields are optional. Zero values produce safe defaults: a nil or
// empty-returning ExternalURL suppresses run-link rendering (it is read at
// render time, so a URL detected after startup applies), empty Fingerprint omits the
// footer token (unless Name is set), nil OutputTail returns the empty string (the template branch
// that wraps it then collapses).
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

// TemplateRenderer is the workhorse: a parsed text/template plus a title
// function. Most providers wrap one of these.
type TemplateRenderer struct {
	tmpl    *template.Template
	titleFn func(*notify.Event) string
}

// NewTemplateRenderer parses src under name and returns a Renderer using the
// shared FuncMap. titleFn produces the notification title (used by inapp and
// surfaced as Telegram preview / Slack header in defaults). ctx is bound into
// the funcMap closures, exposing per-daemon helpers (runURL, taskURL,
// outputTail, fingerprint) to the template; the in-app renderer passes the
// zero TemplateContext.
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

// jsonEscape returns a JSON-quoted string body (without surrounding quotes)
// safe for embedding inside a JSON template.
func jsonEscape(s string) string {
	b, _ := json.Marshal(s)
	return string(b[1 : len(b)-1])
}

// tgEscape escapes the four characters Telegram HTML mode requires: <, >, &,
// and ". Used by Telegram templates to safely embed user-provided text
// (task names, error messages) into <b>/<code>/<i> spans.
func tgEscape(s string) string {
	r := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&quot;",
	)
	return r.Replace(s)
}

// slackEscape escapes the three characters Slack mrkdwn treats as control
// characters (&, <, >) so user-provided text cannot form <!channel>-style
// mentions or links. See https://api.slack.com/reference/surfaces/formatting.
func slackEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// slackCode escapes s for use inside a ``` block. Slack has no escape for a
// backtick, so each one is followed by a zero-width space: no run of three can
// close the block early.
func slackCode(s string) string {
	return strings.ReplaceAll(slackEscape(s), "`", "`\u200b")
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

// statusEmoji returns the per-kind emoji used in headlines.
func statusEmoji(k notify.Kind) string {
	switch k {
	case notify.KindRunFailed:
		return "❌"
	case notify.KindRunSucceeded:
		return "✅"
	case notify.KindRunRecovered:
		return "💚"
	case notify.KindRunTimeout:
		return "⏱️"
	case notify.KindRunStopped:
		return "⏹️"
	case notify.KindRunCrashed:
		return "💥"
	case notify.KindRunMissed:
		return "🕳️"
	case notify.KindServiceFatal:
		return "🛑"
	case notify.KindRunStarted:
		return "▶️"
	case notify.KindRunLongRunning:
		return "⏳"
	case notify.KindRunNeedsInput:
		return "🙋"
	case notify.KindLogDiskPressure:
		return "💾"
	case notify.KindNotifyDeliveryFailed:
		return "⚠️"
	default:
		return ""
	}
}

// statusVerb returns the past-tense verb that completes the headline
// "<task> <verb>". Phrasing mirrors notify.Kind.Title.
func statusVerb(k notify.Kind) string {
	switch k {
	case notify.KindRunFailed:
		return "failed"
	case notify.KindRunSucceeded:
		return "succeeded"
	case notify.KindRunRecovered:
		return "recovered"
	case notify.KindRunTimeout:
		return "timed out"
	case notify.KindRunStopped:
		return "was stopped"
	case notify.KindRunCrashed:
		return "crashed"
	case notify.KindRunMissed:
		return "missed a scheduled run"
	case notify.KindServiceFatal:
		return "gave up restarting"
	case notify.KindRunStarted:
		return "started"
	case notify.KindRunLongRunning:
		return "is still running"
	case notify.KindRunNeedsInput:
		return "needs your approval"
	case notify.KindLogDiskPressure:
		return "log output paused"
	case notify.KindNotifyDeliveryFailed:
		return "delivery failed"
	default:
		return string(k)
	}
}

// humanTime renders a timestamp in the operator-facing "2 Jan, 15:04" shape.
// Uses the time's own location, which is the daemon's scheduler TZ for
// events emitted via the bridge.
func humanTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format("2 Jan, 15:04")
}

// runDuration returns the run's formatted duration, or "" when it has none so
// the template omits the duration phrase.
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

// triggerPhrase maps a TriggeredBy to the operator-facing sentence prefix
// used in notification bodies. Unknown values fall through to the literal
// enum value so adding new triggers doesn't silently lose context.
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

// eventSentence renders the per-kind body sentence ending in a period, plus a
// coalesced-count suffix when this delivery folded several repeats. It is the
// single source of truth for the per-kind phrasing shared by the provider
// templates. Output is plain text; callers apply the provider-specific escape
// (tgEscape, jsonStr).
func eventSentence(e *notify.Event) string {
	return kindSentence(e) + coalescedSuffix(e)
}

// coalescedSuffix discloses that an outbound delivery stands in for several
// suppressed repeats. The outbound coalescer (internal/notify/coalesce) folds a
// flapping task's bursts into one delivery and records the fold count on the
// event's Extra map (see coalesce.summarize); without surfacing it here the
// folded delivery would read exactly like a single occurrence. A plain
// (uncoalesced) event has no such key and gets no suffix.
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

// kindSentence renders just the per-kind body sentence, ending in a period.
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

// failedSentence reports the exit code (and duration when known) for a failed run.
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
		case model.ReasonAgentFailed:
			return durationSentence("The agent failed", e.Run)
		}
	}
	code := "?"
	if e.Run != nil {
		code = fmt.Sprintf("%d", e.Run.ExitCode)
	}
	if d := runDuration(e.Run); d != "" {
		return fmt.Sprintf("Exited with code %s after %s.", code, d)
	}
	return fmt.Sprintf("Exited with code %s.", code)
}

// durationSentence ends verb with the run's duration, when known.
func durationSentence(verb string, run *model.Run) string {
	if d := runDuration(run); d != "" {
		return fmt.Sprintf("%s after %s.", verb, d)
	}
	return verb + "."
}

// succeededSentence reports a successful completion, including duration when known.
func succeededSentence(e *notify.Event) string {
	if d := runDuration(e.Run); d != "" {
		return fmt.Sprintf("Completed in %s.", d)
	}
	return "Completed."
}

// timeoutSentence reports a run killed by the configured timeout.
func timeoutSentence(e *notify.Event) string {
	if d := runDuration(e.Run); d != "" {
		return fmt.Sprintf("The task was killed after the configured timeout (%s elapsed).", d)
	}
	return "The task was killed after the configured timeout."
}

// longRunningSentence reports a run that is still going past its warn_after
// threshold, with the elapsed time when the event carries it.
func longRunningSentence(e *notify.Event) string {
	if ms, ok := e.Extra["elapsed_ms"].(int64); ok {
		return fmt.Sprintf("The run is still going after %s.", textutil.FormatDuration(time.Duration(ms)*time.Millisecond))
	}
	return "The run is still going."
}

// stoppedSentence reports a manually stopped run, including duration when known.
func stoppedSentence(e *notify.Event) string {
	verb := "Stopped manually"
	if e.Run != nil && e.Run.EndReason != nil && *e.Run.EndReason == model.ReasonDaemonStopped {
		verb = "Stopped by daemon shutdown"
	}
	return durationSentence(verb, e.Run)
}

// crashedSentence reports a process that couldn't start, including the reason when present.
func crashedSentence(e *notify.Event) string {
	if e.Reason != "" {
		return fmt.Sprintf("The process couldn't start: %s.", e.Reason)
	}
	return "The process couldn't start."
}

// missedSentence renders missed-run phrasing. The reason already reads as a full
// sentence built at detection time (count + window + optional cap note), so it is
// rendered verbatim.
func missedSentence(e *notify.Event) string {
	if e.Reason != "" {
		return e.Reason
	}
	return "A scheduled run was missed while the daemon was down."
}

// deliveryFailedSentence reports a failed notification delivery, including the reason when present.
func deliveryFailedSentence(e *notify.Event) string {
	if e.Reason != "" {
		return fmt.Sprintf("A notification could not be delivered: %s.", e.Reason)
	}
	return "A notification could not be delivered."
}

// defaultSentence is the fallback for kinds without bespoke phrasing: the reason
// verbatim when present, otherwise the kind's status verb as a sentence.
func defaultSentence(e *notify.Event) string {
	if e.Reason != "" {
		return e.Reason
	}
	return statusVerb(e.Kind) + "."
}

// eventTrigger returns just the trigger phrase ("Scheduled run", "Triggered
// via the REST API", or "Event" fallback when the event carries no Run).
// The template owns the separator, timestamp, and trailing period.
func eventTrigger(e *notify.Event) string {
	if e.Run == nil {
		return "Event"
	}
	return triggerPhrase(e.Run.TriggeredBy)
}

// linkLabel returns the call-to-action label for the run/task link rendered
// at the bottom of a notification.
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

// runURL builds the deep-link to a specific run in the embedded dashboard.
// Returns "" when there is no external URL (configured or detected) or when the
// run/task name is missing — callers wrap the result in a template
// conditional so the link line vanishes cleanly rather than rendering an
// orphan anchor.
func runURL(externalURL string, r *model.Run) string {
	if externalURL == "" || r == nil || r.TaskName == "" || r.ID == "" {
		return ""
	}
	return fmt.Sprintf("%s/tasks/%s/%s", externalURL, url.PathEscape(r.TaskName), url.PathEscape(r.ID))
}

// taskURL is the link to a task's dashboard page, used by log.disk_pressure
// where no run identifier exists.
func taskURL(externalURL, taskName string) string {
	if externalURL == "" || taskName == "" {
		return ""
	}
	return fmt.Sprintf("%s/tasks/%s", externalURL, url.PathEscape(taskName))
}
