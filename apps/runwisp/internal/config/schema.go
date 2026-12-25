// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/cronprobe"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// Config is runwisp.toml after load and defaults.
type Config struct {
	Tasks     []model.Task
	Defaults  Defaults
	Storage   Storage
	Daemon    Daemon
	Notify    NotifyConfig
	Scheduler Scheduler

	// pendingComposeBlocks holds raw [compose.<alias>] tables until
	// expandComposeBlocks consumes them and sets this to nil.
	pendingComposeBlocks map[string]map[string]any

	// composeWarnings are advisory findings from expanding [compose.*] blocks.
	composeWarnings []string

	// scheduleWarnings are computed at load: Warnings is answered on every
	// /api/daemon request and must not walk every schedule each time.
	scheduleWarnings []string

	// routeWarnings come from staleRouteWarnings, also computed at load.
	routeWarnings []string

	// includeFiles are the TOML files merged via [daemon].include, includeGlobs
	// those patterns resolved, and watchFiles every extra file Snapshot hashes.
	includeFiles []string
	includeGlobs []string
	watchFiles   []string
	// fromDocument marks a config an app supplied: its root path only anchors
	// relative paths and is never read.
	fromDocument bool

	cronMerge

	// cronDaemon is whether, and in what sense, a system cron looked live when
	// this config was resolved. Probed once, because it costs a systemctl exec.
	// The daemon re-probes on a timer and swaps in a config from WithCronHold.
	cronDaemon cronprobe.State

	// origins maps each task/service/compose-alias name to the config file that
	// defined it.
	origins map[string]string
}

// CronFiles returns the crontabs this config read.
func (c *Config) CronFiles() []string { return c.cronFiles }

// CronBlockTOML returns the TOML behind a cron-sourced task, false for any
// other name.
func (c *Config) CronBlockTOML(name string) (string, bool) {
	block, ok := c.cronBlocks[name]
	return block, ok
}

// CronSourceLine returns the crontab, 1-based line and exact text a cron-sourced
// task came from. ok is false for any other name, or when the line couldn't be
// captured. `runwisp promote` refuses the move if the line has changed since.
func (c *Config) CronSourceLine(name string) (file string, line int, text string, ok bool) {
	o, ok := c.cronLines[name]
	if !ok {
		return "", 0, "", false
	}
	return o.File, o.Line, o.Text, true
}

// OriginFile returns the config file or crontab that defined the entry, or ""
// for an unknown name and for compose-generated tasks.
func (c *Config) OriginFile(name string) string {
	return c.origins[name]
}

// Scheduler holds the resolved zone for cron expressions without their own. An
// omitted [daemon] timezone gets the host's zone and Source "system".
type Scheduler struct {
	Timezone string
	Source   string
}

// Timezone source tags, shown in the TUI banner and the Web UI header.
const (
	TimezoneSourceConfig = "config"
	TimezoneSourceSystem = "system"
)

// NotifyConfig is the resolved notification configuration. It uses plain types
// so config doesn't import notify; internal/notify/configload builds the
// service from it.
//
// GlobalNotifiers has its default applied: ["inapp"] when omitted, empty when
// the operator turned the global channels off.
type NotifyConfig struct {
	Notifiers         []NotifierSpec
	Routes            []NotificationRoute
	GlobalNotifiers   []string
	RetryBudget       time.Duration
	KeepNotifications int
	KeepFor           time.Duration
	// CoalesceWindow is a pointer so "0s" (no outbound coalescing) differs from
	// an omitted key (nil, 1h). The in-app coalescer reads both as its default.
	CoalesceWindow *time.Duration
	CoalesceLimit  int
}

// NotifierSpec is one [notifiers.<id>] block. Secret-bearing fields already hold
// their final values: ${...} was substituted at decode time.
type NotifierSpec struct {
	ID   string `toml:"-"`
	Type string `toml:"type"`

	WebhookURL   string `toml:"webhook_url,omitempty"`
	SlackChannel string `toml:"channel,omitempty"`

	BotToken  string `toml:"bot_token,omitempty"`
	ChatID    string `toml:"chat_id,omitempty"`
	ParseMode string `toml:"parse_mode,omitempty"`

	Host          string   `toml:"host,omitempty"`
	Port          int      `toml:"port,omitempty"`
	TLSMode       string   `toml:"tls_mode,omitempty"` // "starttls" | "implicit" | "off" | "" (port-derived)
	TLSSkipVerify bool     `toml:"tls_skip_verify,omitempty"`
	Username      string   `toml:"username,omitempty"`
	Password      string   `toml:"password,omitempty"`
	From          string   `toml:"from,omitempty"`
	ReplyTo       string   `toml:"reply_to,omitempty"`
	Recipients    []string `toml:"to,omitempty"`
	CC            []string `toml:"cc,omitempty"`
	BCC           []string `toml:"bcc,omitempty"`

	// Empty means find the system MTA.
	SendmailPath string `toml:"sendmail_path,omitempty"`

	// Also the ntfy/gotify server base.
	URL     string            `toml:"url,omitempty"`
	Headers map[string]string `toml:"headers,omitempty"`

	Topic string `toml:"topic,omitempty"` // ntfy
	Token string `toml:"token,omitempty"` // ntfy access token, gotify/pushover application token
	User  string `toml:"user,omitempty"`  // pushover user or group key

	TemplatePath string `toml:"template_path,omitempty"`
}

// NotificationRoute pairs a predicate with the notifiers it pages. MatchFailure
// fires on the classified failure bit (the task's `failures` policy) rather
// than on fixed kinds.
type NotificationRoute struct {
	Kinds        []string
	TaskGlob     string
	MatchFailure bool
	NotifierID   []string
}

// Daemon holds daemon-wide settings.
//
// Name only replaces the fingerprint on screen, never as an identity. An empty
// ExternalURL leaves links out of notifications. MetricsEnabled is off by
// default because task and version labels disclose information on an exposed
// daemon. TLSCert and TLSKey, when set, win over self-signing on any bind.
type Daemon struct {
	Name string
	// These two come from RUNWISP_ALLOW only (ApplyDaemonEnv): ad-hoc work sent
	// by the station, and upgrades it asks for.
	AllowStationDispatch bool
	AllowStationUpgrade  bool
	// AllowAgentReplies opens agent chats to the network under
	// RUNWISP_AUTH=off, where anyone who can reach the port could steer an
	// agent. From RUNWISP_ALLOW only; not needed with auth on.
	AllowAgentReplies bool
	ShutdownTimeout   time.Duration
	ExternalURL       string
	// CheckUpdates gates the daemon's outbound poll for newer releases. False
	// keeps the daemon fully offline.
	CheckUpdates bool
	// MaxAgents caps how many task-started agents work at once. Replies to a
	// chat don't wait for a slot.
	MaxAgents int
	// HeartbeatURL is a dead man's switch the daemon GETs every minute. It often
	// embeds a token, so it is never logged or served over the API.
	HeartbeatURL string
	// LogOutput copies every run's output to the daemon's own stdout and
	// stderr, for `docker logs`.
	LogOutput      bool
	MetricsEnabled bool
	MetricsListen  string
	TLS            string
	TLSCert        string
	TLSKey         string
	// TrustedProxies is the CIDR allowlist for X-Forwarded-For.
	// RUNWISP_TRUSTED_PROXIES replaces it.
	TrustedProxies []string
	// APITokens (operator) and ViewerAPITokens (read-only) are secrets: never
	// log them or serve them over the API.
	APITokens       []string
	ViewerAPITokens []string
}

// Defaults is the fallback for every unit. Pointers keep an explicit zero apart
// from an omitted key (nil).
//
// HealthyAfter is how long an instance must run to count as healthy, which
// resets its restart counter and failed-start streak.
type Defaults struct {
	Timeout time.Duration
	// Tasks only: a service starts at boot and has no end to run long past.
	Jitter       time.Duration
	WarnAfter    time.Duration
	Shell        string
	StopSignal   string
	LogMaxSize   int64
	LogOnFull    string
	KeepRuns     *int
	KeepSkips    *int
	KeepFor      time.Duration
	HealthyAfter *time.Duration
	// RestartAttempts is how many consecutive fast failures an instance may
	// have before the unit gives up.
	RestartAttempts *int
	RestartDelay    *time.Duration
	RestartBackoff  model.BackoffCurve

	// CatchUp only applies to cron tasks.
	CatchUp      *int
	GracefulStop *time.Duration

	MaxMemory *int64
	MaxCPUs   *float64

	// Failures is always resolved, to the operator's list or the built-in one.
	Failures model.FailureMatcher

	// Env is visible in the API/UI.
	Env     map[string]string
	EnvFile string
	// Secrets includes the pairs from secrets_file. Never serialized.
	Secrets     map[string]string
	SecretsFile string
}

type Storage struct {
	MaxSize      int64
	MinFreeSpace int64
}

const MaxServiceInstances = 64
