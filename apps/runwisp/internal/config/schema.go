// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/cronprobe"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// Config is the in-memory representation of runwisp.toml after load + defaults.
type Config struct {
	Tasks     []model.Task
	Defaults  Defaults
	Storage   Storage
	Daemon    Daemon
	Notify    NotifyConfig
	Scheduler Scheduler

	// pendingComposeBlocks holds raw [compose.<alias>] tables captured by
	// decode(), to be consumed by expandComposeBlocks() during Load. Once
	// expansion has run this field is set to nil so it never leaks into
	// downstream consumers. Tests that call decode() directly will see the
	// raw blocks here.
	pendingComposeBlocks map[string]map[string]any

	// composeWarnings are advisory findings collected while expanding
	// [compose.*] blocks (self-import, a bind-mount source missing from
	// RunWisp's own filesystem view). Rendered by Warnings alongside every
	// other advisory check; never fatal to Load.
	composeWarnings []string

	// scheduleWarnings are the schedule pile-up findings (see
	// scheduleCollisionWarnings), computed once at load: Warnings is answered
	// on every /api/daemon request and must not walk every schedule each time.
	scheduleWarnings []string

	// routeWarnings are the [[route]] findings from staleRouteWarnings, computed
	// once at load for the same reason scheduleWarnings is.
	routeWarnings []string

	// includeFiles are the absolute paths of the TOML files merged in via
	// [daemon].include at this load. includeGlobs are those patterns resolved
	// against the root config dir. watchFiles is every additional on-disk input
	// Snapshot should hash (included TOMLs + env_files, each resolved against
	// its declaring file's dir). All three are load-time bookkeeping for
	// Snapshot and never reach the API/UI; empty for a single-file config with
	// no env_file.
	includeFiles []string
	includeGlobs []string
	watchFiles   []string
	// fromDocument marks a config an app supplied (LoadDocument): its root
	// path only anchors relative paths and is never read, so Snapshot doesn't
	// hash it.
	fromDocument bool

	// cronFiles are the absolute paths of the crontabs read as live task sources
	// via [daemon].include_cron at this load, in the order they were merged.
	// cronGlobs are those patterns resolved against the root config dir, and
	// cronMatched every path they matched — including a crontab that then failed
	// to load, since staleness asks what the globs match, not what parsed. Kept
	// apart from includeGlobs/includeFiles because the two are expanded by
	// different rules; see snapshotPins.
	cronFiles   []string
	cronGlobs   []string
	cronMatched []string

	// cronDaemon records whether a system cron daemon looked live when this config
	// was resolved, and in what sense ("is running", "is enabled and will start on
	// the next boot", …). Probed once rather than per question: it costs a
	// systemctl exec, and Warnings is answered on every /api/daemon request.
	//
	// Not fixed for the life of the config: the daemon re-probes on a timer and
	// swaps in a re-derived config via WithCronHold, so an operator who retires
	// cron without reloading isn't left with jobs neither scheduler runs.
	// Scheduling is still a pure function of the config the scheduler holds.
	cronDaemon cronprobe.State

	// cronBlocks maps a cron-sourced task name to the TOML that produced it, so
	// `runwisp promote` can move the definition the daemon is actually running
	// rather than re-deriving one that might differ.
	cronBlocks map[string]string

	// cronLines maps a cron-sourced task name to where its definition physically
	// lives in the crontab it came from, so `runwisp promote` can verify the exact
	// line before commenting it out — see cronLineOrigin and CronSourceLine.
	cronLines map[string]cronLineOrigin

	// CronFindings lists what an operator should know about those crontabs: the
	// jobs RunWisp declined to schedule, and the ones running under a name the
	// crontab doesn't mention. Exported, unlike the bookkeeping above, because a
	// skipped job is a failure with no run record to make it visible — Warnings and
	// /api/daemon are the only places it can surface. See CronFinding.
	CronFindings []CronFinding

	// origins maps each task/service/compose-alias name to the absolute path of
	// the config file that defined it. Load-time bookkeeping behind OriginFile;
	// never reaches the API/UI, which sees the derived Task.Source instead.
	origins map[string]string
}

// CronFiles returns the crontabs this config read live task definitions from.
func (c *Config) CronFiles() []string { return c.cronFiles }

// CronBlockTOML returns the TOML block behind a cron-sourced task, and false for
// any other name. `runwisp promote` appends it to the operator's root config.
func (c *Config) CronBlockTOML(name string) (string, bool) {
	block, ok := c.cronBlocks[name]
	return block, ok
}

// CronSourceLine returns where a cron-sourced task's definition physically
// lives — the crontab file, its 1-based line, and the exact text that line held
// at load time — and false for any other name, including a cron-sourced one
// whose line couldn't be captured. `runwisp promote` re-reads the file at that
// line and refuses the whole move on any mismatch, rather than touching a line
// that has since changed underneath it.
func (c *Config) CronSourceLine(name string) (file string, line int, text string, ok bool) {
	o, ok := c.cronLines[name]
	if !ok {
		return "", 0, "", false
	}
	return o.File, o.Line, o.Text, true
}

// OriginFile returns the absolute path of the config file that defined the
// named task, service, or compose alias. It returns "" for a name the config
// doesn't define and for compose-generated tasks, whose definition comes from
// the compose file's alias rather than a TOML table of their own.
//
// This is how a caller tells a hand-authored entry from one that lives in the
// machine-owned staging file (compare against StagingFilePath) or a crontab read
// via include_cron — the loader derives Task.Source from it, and `promote` uses it
// to decide which file to move a task out of.
func (c *Config) OriginFile(name string) string {
	return c.origins[name]
}

// Scheduler holds scheduler-wide settings. Timezone is the IANA name used to
// evaluate cron expressions for any task that doesn't pin its own. When the
// operator omits [daemon] timezone, ApplyDefaults fills it in from the
// host's system timezone (Source = "system"); when the operator sets it
// explicitly, Source = "config".
type Scheduler struct {
	Timezone string
	Source   string
}

// Timezone source tags, surfaced in the TUI startup banner and the Web UI
// header so operators can confirm at a glance which clock the daemon picked.
const (
	TimezoneSourceConfig = "config"
	TimezoneSourceSystem = "system"
)

// NotifyConfig is the resolved notification configuration. Secrets are not
// resolved at this stage — the configload helper in internal/notify/configload
// reads NotifierSpecs and produces a runnable notify.Service. Values stored
// here are plain types so the config package does not need to import notify.
//
// GlobalNotifiers always reflects the operator's intent post-defaults:
// missing/omitted resolves to ["inapp"], an explicit empty list disables the
// zero-config safety net, and any list (e.g. ["slack-ops"]) becomes the
// channels that fire on every failure plus get appended to per-task
// notify_* sugar.
type NotifyConfig struct {
	Notifiers         []NotifierSpec
	Routes            []NotificationRoute
	GlobalNotifiers   []string
	RetryBudget       time.Duration
	KeepNotifications int
	KeepFor           time.Duration
	// CoalesceWindow is a pointer so an explicit `coalesce_window = "0s"` (disable
	// outbound coalescing) is distinguishable from an omitted key (nil, default 1h
	// window). The in-app coalescer always applies a window regardless, treating
	// nil/zero as its built-in default.
	CoalesceWindow *time.Duration
	CoalesceLimit  int
}

// NotifierSpec is one [notifiers.<id>] block, keyed by its id. Secret-bearing fields
// (webhook_url, bot_token, password) hold their final values already — the
// ${VAR} / ${file:...} substitution pass resolved any indirection at decode
// time.
type NotifierSpec struct {
	ID   string `toml:"-"`
	Type string `toml:"type"`

	// Slack-specific
	WebhookURL   string `toml:"webhook_url,omitempty"`
	SlackChannel string `toml:"channel,omitempty"`

	// Telegram-specific
	BotToken  string `toml:"bot_token,omitempty"`
	ChatID    string `toml:"chat_id,omitempty"`
	ParseMode string `toml:"parse_mode,omitempty"`

	// SMTP-specific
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

	// sendmail-specific: an explicit MTA binary, empty meaning "find the system
	// one". Addressing (From/Recipients/CC/BCC) is shared with SMTP.
	SendmailPath string `toml:"sendmail_path,omitempty"`

	// Webhook-specific (URL is also the ntfy/gotify server base)
	URL     string            `toml:"url,omitempty"`
	Headers map[string]string `toml:"headers,omitempty"`

	// Push-specific (ntfy, gotify, pushover)
	Topic string `toml:"topic,omitempty"` // ntfy
	Token string `toml:"token,omitempty"` // ntfy access token, gotify/pushover application token
	User  string `toml:"user,omitempty"`  // pushover user or group key

	TemplatePath string `toml:"template_path,omitempty"`
}

// NotificationRoute pairs a predicate description with target action IDs.
// Match values are stored as strings (outcome tokens + glob); the consumer
// in internal/notify/configload compiles them into notify.Predicate.
//
// MatchFailure is the `match.failure = true` bit. It compiles to
// notify.MatchFailure, so the route fires on the classified failure bit
// (per-task `failures` policy) rather than a fixed token list — this is what
// the zero-config catch-all and per-task `notify` sugar set, and hand-written
// [[route]] blocks can set it too.
type NotificationRoute struct {
	Kinds        []string
	TaskGlob     string
	MatchFailure bool
	NotifierID   []string
}

// Daemon holds daemon-wide toggles.
//
// Name is a display label for this instance, shown in place of the
// fingerprint in the TUI, Web UI and notification footers. Empty means show
// the fingerprint. It never replaces the fingerprint as an identity.
//
// ShutdownTimeout caps how long in-flight tasks may drain after SIGTERM. The
// default matches Docker's 10-second stop-grace.
//
// ExternalURL is the public base URL of the Web UI. When empty, notification
// link lines are omitted rather than rendered as broken URLs.
//
// MetricsEnabled gates /metrics. Default off: task and version labels are
// information disclosure on a publicly exposed daemon. MetricsListen, when
// set, binds metrics to a separate address (e.g. "127.0.0.1:9478").
//
// TLS is "off" (default, plain HTTP) or "auto" (plain HTTP on loopback,
// self-signed HTTPS on a non-loopback bind). TLSCert/TLSKey, when both set,
// take precedence over auto self-signing on any bind.
type Daemon struct {
	Name string
	// AllowStationDispatch lets the station run ad-hoc work here, and
	// AllowStationUpgrade lets it upgrade this daemon to a release
	// (agent:upgrade). Both come from RUNWISP_ALLOW only (ApplyDaemonEnv).
	AllowStationDispatch bool
	AllowStationUpgrade  bool
	// AllowAgentReplies lets a network client reply to an agent chat while
	// RUNWISP_AUTH=off, where anyone who can reach the port could steer an
	// agent. From RUNWISP_ALLOW only. With auth on it isn't needed.
	AllowAgentReplies bool
	ShutdownTimeout   time.Duration
	ExternalURL       string
	// CheckUpdates gates the daemon's outbound poll of concierge.runwisp.com for
	// a newer release (surfaced as a Web UI / TUI indicator, never auto-applied).
	// Default true; set false to keep the daemon fully offline.
	CheckUpdates bool
	// MaxAgents caps how many agents started by a task may work at once, across
	// all tasks. Replies to a chat don't wait for a slot.
	MaxAgents int
	// HeartbeatURL is a dead man's switch URL (healthchecks.io and the like)
	// the daemon GETs every minute while it runs, so its silence raises an
	// alert elsewhere. Empty turns it off. It often embeds a secret token, so
	// it is never logged or served over the API.
	HeartbeatURL string
	// LogOutput copies every run's output lines to the daemon's own stdout and
	// stderr, so `docker logs` shows what the jobs printed. Default false; the
	// RUNWISP_LOG_OUTPUT env var overrides it (the Docker image sets it).
	LogOutput      bool
	MetricsEnabled bool
	MetricsListen  string
	TLS            string
	TLSCert        string
	TLSKey         string
	// TrustedProxies is the CIDR allowlist for X-Forwarded-For. The daemon replaces it
	// with RUNWISP_TRUSTED_PROXIES when set (ApplyDaemonEnv).
	TrustedProxies []string
	// APITokens and ViewerAPITokens are static REST API bearer tokens: full
	// operator access and read-only access. Applied live on reload. They are
	// secrets: never logged or served over the API.
	APITokens       []string
	ViewerAPITokens []string
}

// Defaults provides fallback values applied to every task.
//
// All durations / sizes are parsed from their TOML string form (e.g. "1h",
// "100mb") at config load time and stored as native Go types.
//
// HealthyAfter is the minimum service-instance run duration that marks an
// instance as healthy: reaching it resets the per-instance restart counter and
// the failed-start streak, so the next failure starts the backoff curve over.
type Defaults struct {
	Timeout time.Duration
	// Jitter is the [defaults] start-spread window inherited by cron tasks that
	// don't set their own. Tasks-only: services never inherit it (they start
	// every instance at boot). The deliberate exception to "don't default
	// cron-tied keys" — one line in [defaults] spreads the whole task set.
	Jitter time.Duration
	// WarnAfter is the [defaults] long-running warning threshold inherited by
	// tasks that don't set their own. Tasks-only, like Jitter.
	WarnAfter  time.Duration
	Shell      string
	StopSignal string
	LogMaxSize int64
	LogOnFull  string
	KeepRuns   *int
	KeepSkips  *int
	KeepFor    time.Duration
	// HealthyAfter is a pointer so an explicit `healthy_after = "0s"` in
	// [defaults] is distinguishable from an omitted key (nil, services fall
	// back to the built-in DefaultHealthyAfter).
	HealthyAfter *time.Duration
	// RestartAttempts is the default number of consecutive fast failures a
	// service (or restarting task) instance may accrue before going FATAL /
	// giving up. A pointer so an explicit `restart_attempts = 0` in [defaults]
	// is distinguishable from an omitted key (nil, falls back to
	// DefaultStartRetries).
	RestartAttempts *int
	// RestartDelay is the default base delay before a service restart. A pointer
	// so an explicit `restart_delay = "0s"` (restart instantly) is
	// distinguishable from an omitted key (nil, falls back to DefaultRestartDelay).
	RestartDelay *time.Duration
	// RestartBackoff is the default restart backoff curve for services (empty
	// falls back to BackoffExponential).
	RestartBackoff model.BackoffCurve

	// CatchUp / GracefulStop are the [defaults] values for the per-task keys of the
	// same name. GracefulStop applies to both tasks and services; CatchUp is
	// meaningful only for cron tasks. Both are pointers so an explicit zero
	// (`catch_up = 0` skip, `graceful_stop = "0s"` kill immediately) is
	// distinguishable from an omitted key (nil, falls back to the built-in default).
	CatchUp      *int
	GracefulStop *time.Duration

	// Failures is the [defaults] failure classification, always resolved (to
	// the operator's `failures` list or the built-in default) by toDefaults. A
	// task that leaves `failures` unset inherits this matcher; one that sets it
	// replaces or delta-adjusts it.
	Failures model.FailureMatcher

	// Env is the inline env block from [defaults.env]; env_file values merge
	// in beneath it at load time. Visible in API/UI.
	Env map[string]string
	// EnvFile is the path string from defaults.env_file as written by the
	// operator (relative paths resolve against the runwisp.toml directory at
	// load time).
	EnvFile string
	// Secrets is the inline [defaults.secrets] block plus secrets_file-derived
	// pairs. Never serialized — values stay inside the daemon.
	Secrets map[string]string
	// SecretsFile is the path string from defaults.secrets_file as written by
	// the operator.
	SecretsFile string
}

// Storage controls global disk-usage limits for log files.
type Storage struct {
	MaxSize      int64
	MinFreeSpace int64
}

// MaxServiceInstances caps the number of instances a single service can request.
const MaxServiceInstances = 64
