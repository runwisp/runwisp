// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// schedulerTZHeader prefixes a `[daemon] timezone = "UTC"` block so cron
// tasks in test fixtures satisfy the post-#4 fail-closed timezone validation.
const schedulerTZHeader = `
[daemon]
timezone = "UTC"
`

// coalesce_window is a pointer so an explicit "0s" (disable outbound coalescing)
// is distinguishable from an omitted key (nil, default 1h window applied by the
// coalescers).
func TestDecode_CoalesceWindowPointer(t *testing.T) {
	t.Run("omitted stays nil", func(t *testing.T) {
		cfg, err := decode([]byte(schedulerTZHeader+"\n[notify]\nglobal_notifiers = [\"inapp\"]\n"), "")
		require.NoError(t, err)
		assert.Nil(t, cfg.Notify.CoalesceWindow)
	})
	t.Run("explicit 0s is a non-nil zero", func(t *testing.T) {
		cfg, err := decode([]byte(schedulerTZHeader+"\n[notify]\ncoalesce_window = \"0s\"\n"), "")
		require.NoError(t, err)
		require.NotNil(t, cfg.Notify.CoalesceWindow)
		assert.Equal(t, time.Duration(0), *cfg.Notify.CoalesceWindow)
	})
	t.Run("explicit value is preserved", func(t *testing.T) {
		cfg, err := decode([]byte(schedulerTZHeader+"\n[notify]\ncoalesce_window = \"30m\"\n"), "")
		require.NoError(t, err)
		require.NotNil(t, cfg.Notify.CoalesceWindow)
		assert.Equal(t, 30*time.Minute, *cfg.Notify.CoalesceWindow)
	})
}

func TestDecode_NotifierRejectsWrongTypeField(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.ops]
type = "slack"
webhook_url = "https://hooks.slack.test/ops"
host = "smtp.example.com"
port = 587
`
	_, err := decode([]byte(src), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "host is not valid for type=slack")
}

func TestDecode_NotifierAndRoutes(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.ops]
type = "slack"
webhook_url = "https://hooks.slack.test/ops"

[notifiers.oncall]
type = "telegram"
bot_token = "tok"
chat_id = "-1001"

[[route]]
match = { kinds = ["failed"], task = "backup-*" }
notifiers = ["ops", "oncall", "inapp"]

[notify]
global_notifiers = ["inapp"]
coalesce_window = "30m"

[tasks.backup-db]
cron = "0 3 * * *"
max_concurrent = 1
on_overlap = "queue"
run = "backup.sh"
notify = ["ops"]
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	require.NoError(t, Validate(cfg))

	assert.Len(t, cfg.Notify.Notifiers, 2)
	assert.Equal(t, "oncall", cfg.Notify.Notifiers[0].ID)
	assert.Equal(t, "slack", cfg.Notify.Notifiers[1].Type)
	assert.Equal(t, []string{"inapp"}, cfg.Notify.GlobalNotifiers)

	require.Len(t, cfg.Notify.Routes, 5, "explicit route + per-task sugar + default inapp catch-all, the last two each with a long_running sibling")
	explicit := cfg.Notify.Routes[0]
	assert.Equal(t, []string{"failed"}, explicit.Kinds)
	assert.Equal(t, "backup-*", explicit.TaskGlob)
	assert.Equal(t, []string{"ops", "oncall", "inapp"}, explicit.NotifierID)

	synth := cfg.Notify.Routes[1]
	assert.Empty(t, synth.Kinds, "the failure route matches on the classified is_failure bit, not a fixed Kind list")
	assert.True(t, synth.MatchFailure)
	assert.Equal(t, "backup-db", synth.TaskGlob)
	assert.Contains(t, synth.NotifierID, "ops")
	assert.Contains(t, synth.NotifierID, "inapp", "per-task sugar must imply inapp by default")

	synthLong := cfg.Notify.Routes[2]
	assert.Equal(t, []string{"long_running", "needs_input", "recovered"}, synthLong.Kinds)
	assert.False(t, synthLong.MatchFailure, "none of these is a failure")
	assert.Equal(t, synth.TaskGlob, synthLong.TaskGlob)
	assert.Equal(t, synth.NotifierID, synthLong.NotifierID)

	defaultRoute := cfg.Notify.Routes[3]
	assert.Empty(t, defaultRoute.Kinds, "the default catch-all matches on the classified is_failure bit")
	assert.True(t, defaultRoute.MatchFailure)
	assert.Empty(t, defaultRoute.TaskGlob, "default catch-all matches every task")
	assert.Equal(t, []string{"inapp"}, defaultRoute.NotifierID)

	defaultLong := cfg.Notify.Routes[4]
	assert.Equal(t, []string{"long_running", "needs_input", "recovered"}, defaultLong.Kinds, "the catch-all also sends recoveries")
	assert.False(t, defaultLong.MatchFailure)
	assert.Empty(t, defaultLong.TaskGlob)
	assert.Equal(t, []string{"inapp"}, defaultLong.NotifierID)
}

func TestNotifyConfig_DefaultInappRouteWithZeroConfig(t *testing.T) {
	src := schedulerTZHeader + `
[tasks.process-event-queue]
cron        = "*/10 * * * *"
max_concurrent = 1
on_overlap  = "queue"
run         = "exit 1"
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	require.NoError(t, Validate(cfg))

	require.Len(t, cfg.Notify.Routes, 2,
		"zero-config TOML must still produce the default in-app catch-all routes (failure + long_running)")
	r := cfg.Notify.Routes[0]
	assert.Empty(t, r.Kinds, "the default catch-all matches on the classified is_failure bit")
	assert.True(t, r.MatchFailure)
	assert.Empty(t, r.TaskGlob)
	assert.Equal(t, []string{"inapp"}, r.NotifierID)
}

// TestDecode_RejectsDuplicateNotifierID: [notifiers.<id>] is a map table, so
// TOML itself rejects a redeclared id within one file — the duplicate is
// caught at decode, before Validate ever sees the config.
func TestDecode_RejectsDuplicateNotifierID(t *testing.T) {
	src := `
[notifiers.x]
type = "slack"
webhook_url = "https://example/x"

[notifiers.x]
type = "telegram"
bot_token = "t"
chat_id = "-1"
`
	_, err := decode([]byte(src), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "x")
	assert.Contains(t, err.Error(), "already exists")
}

// TestDecode_RejectsRemovedSecretSourceKeys pins the breaking change: the
// per-key _env/_file triplets are gone; ${VAR} / ${file:...} substitution
// replaced them. DisallowUnknownFields turns each removed key into a hard
// decode error naming the key.
func TestDecode_RejectsRemovedSecretSourceKeys(t *testing.T) {
	for _, key := range []string{
		"webhook_url_env", "webhook_url_file",
		"bot_token_env", "bot_token_file",
		"password_env", "password_file",
	} {
		t.Run(key, func(t *testing.T) {
			src := `
[notifiers.x]
type = "slack"
` + key + ` = "whatever"
`
			_, err := decode([]byte(src), "")
			require.Error(t, err)
			assert.Contains(t, err.Error(), key)
		})
	}
}

func TestValidate_RejectsReservedInappID(t *testing.T) {
	src := `
[notifiers.inapp]
type = "slack"
webhook_url = "https://example/x"
`
	_, err := decode([]byte(src), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reserved")
}

func TestValidate_RejectsRouteWithUnknownNotifier(t *testing.T) {
	src := `
[[route]]
match = { kinds = ["failed"] }
notifiers = ["does-not-exist"]
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	err = Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown notifier id")
}

func TestValidate_RejectsBadKind(t *testing.T) {
	src := `
[[route]]
match = { kinds = ["run.bogus"] }
notifiers = ["inapp"]
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	err = Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "match.kinds")
}

// TestValidate_RejectsDeliveryFailedInRouteKinds is the bug-first regression
// for notify.delivery_failed silently accepted in match.kinds: the event
// bypasses the route engine entirely (delivered straight to the in-app bell,
// the cycle guard against a delivery-failure route triggering more delivery
// failures — see notify.Router.Route and the docs at
// notifications/routes.mdx), so a route matching on it validates but can
// never fire. It must be rejected at config load, not silently accepted as
// dead configuration.
func TestValidate_RejectsDeliveryFailedInRouteKinds(t *testing.T) {
	src := `
[[route]]
match = { kinds = ["notify.delivery_failed"] }
notifiers = ["inapp"]
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	err = Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "match.kinds")
	assert.Contains(t, err.Error(), "notify.delivery_failed")
}

// TestValidate_RejectsFailureWithNeverFailureKind is the bug-first regression
// for match.failure = true combined with a match.kinds token whose event can
// never carry the classified-failure bit ("succeeded", "started", "long_running",
// "recovered"): the AND
// of the two predicates can never be true, so the route validates but can
// never fire — the same class of dead-route bug as
// TestValidate_RejectsDeliveryFailedInRouteKinds, just reached through the
// cross-field combination rather than a single token.
func TestValidate_RejectsFailureWithNeverFailureKind(t *testing.T) {
	for _, kind := range []string{"succeeded", "started", "long_running", "recovered"} {
		src := `
[[route]]
match = { kinds = ["` + kind + `"], failure = true }
notifiers = ["inapp"]
`
		cfg, err := decode([]byte(src), "")
		require.NoError(t, err)
		err = Validate(cfg)
		require.Error(t, err, "kind %q", kind)
		assert.Contains(t, err.Error(), "match.failure")
	}
}

// TestValidate_RejectsFailureWithLogDiskPressureKind is a regression test for
// a route matching on match.kinds = ["log.disk_pressure"] with match.failure =
// true: bridge.go's MapEvent hardcodes IsFailure: false for every
// events.LogDiskPressureEvent (no task `failures` policy can override it,
// unlike a run outcome), so the AND of MatchFailure() and
// MatchOutcomes("log.disk_pressure") can never be true — the same class of
// dead-route bug as TestValidate_RejectsFailureWithNeverFailureKind, just for
// a kind that isn't listed in kinds.NeverFailureKinds.
func TestValidate_RejectsFailureWithLogDiskPressureKind(t *testing.T) {
	src := `
[[route]]
match = { kinds = ["log.disk_pressure"], failure = true }
notifiers = ["inapp"]
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	err = Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "match.failure")
}

// TestValidate_KeepsRouteAliveWhenOnlyOneKindIsNeverFailure is a regression
// test for validateRoute over-rejecting an entire route the moment ANY ONE
// match.kinds token is a never-failure kind. compileRoute ANDs MatchFailure()
// with MatchOutcomes(kind1, kind2, ...), and MatchOutcomes matches when the
// event's outcome is any one of the listed kinds (OR semantics across kinds).
// So kinds = ["succeeded", "failed"] with failure = true is still a live
// route: it just never fires on the "succeeded" branch, exactly like it never
// fires on "failed" events that a task's `failures` policy demoted. Only a
// route whose kinds are *all* never-failure kinds is truly dead.
func TestValidate_KeepsRouteAliveWhenOnlyOneKindIsNeverFailure(t *testing.T) {
	src := `
[[route]]
match = { kinds = ["succeeded", "failed"], failure = true }
notifiers = ["inapp"]
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	assert.NoError(t, Validate(cfg), "route can still fire on the failed branch")
}

func TestParseNotifyToken(t *testing.T) {
	cases := []struct {
		in              string
		wantParent      string
		wantOverride    string
		wantHasOverride bool
	}{
		{"slack-ops", "slack-ops", "", false},
		{"inapp", "inapp", "", false},
		{"slack:#ops", "slack", "#ops", true},
		{"slack-ops:#alerts", "slack-ops", "#alerts", true},
		{"tg:-1001234", "tg", "-1001234", true},
		{"  slack  :  #ops  ", "slack", "#ops", true},
		{":#ops", "", "#ops", true},
		{"slack:", "slack", "", true},
	}
	for _, c := range cases {
		gotParent, gotOverride, gotHas := parseNotifyToken(c.in)
		assert.Equal(t, c.wantParent, gotParent, "parent for %q", c.in)
		assert.Equal(t, c.wantOverride, gotOverride, "override for %q", c.in)
		assert.Equal(t, c.wantHasOverride, gotHas, "hasOverride for %q", c.in)
	}
}

func TestInlineToken_SlackChannelOverride(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.slack]
type        = "slack"
webhook_url = "https://hooks.slack.test/T/B/Z"
channel     = "#default"

[tasks.audit]
cron              = "0 4 * * *"
max_concurrent    = 1
on_overlap        = "queue"
run               = "audit.sh"
notify = ["slack:#ops"]
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	require.NoError(t, Validate(cfg))

	require.Len(t, cfg.Notify.Notifiers, 2, "parent + synthesised override")
	parent := cfg.Notify.Notifiers[0]
	synth := cfg.Notify.Notifiers[1]
	assert.Equal(t, "slack", parent.ID)
	assert.Equal(t, "#default", parent.SlackChannel)
	assert.Equal(t, "slack:#ops", synth.ID)
	assert.Equal(t, "slack", synth.Type)
	assert.Equal(t, "#ops", synth.SlackChannel, "override replaces parent channel")
	assert.Equal(t, parent.WebhookURL, synth.WebhookURL, "creds cloned from parent")

	var taskRoute NotificationRoute
	for _, r := range cfg.Notify.Routes {
		if r.TaskGlob == "audit" {
			taskRoute = r
			break
		}
	}
	assert.Contains(t, taskRoute.NotifierID, "slack:#ops")
}

func TestInlineToken_TelegramChatIDOverride(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.tg]
type      = "telegram"
bot_token = "tok"
chat_id   = "-1001"

[tasks.deploy]
cron              = "0 9 * * 1"
max_concurrent    = 1
on_overlap        = "queue"
run               = "deploy.sh"
notify = ["tg:-2002"]

[[route]]
match     = { task = "deploy", kinds = ["succeeded"] }
notifiers = ["tg:-3003"]
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	require.NoError(t, Validate(cfg))

	ids := make(map[string]string, len(cfg.Notify.Notifiers))
	for _, n := range cfg.Notify.Notifiers {
		ids[n.ID] = n.ChatID
	}
	assert.Equal(t, "-1001", ids["tg"])
	assert.Equal(t, "-2002", ids["tg:-2002"])
	assert.Equal(t, "-3003", ids["tg:-3003"])
}

func TestInlineToken_DedupAcrossTasks(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.slack]
type            = "slack"
webhook_url     = "https://example/hook"

[tasks.a]
cron              = "* * * * *"
max_concurrent    = 1
on_overlap        = "queue"
run               = "x"
notify = ["slack:#ops"]

[tasks.b]
cron              = "* * * * *"
max_concurrent    = 1
on_overlap        = "queue"
run               = "y"
notify = ["slack:#ops"]

[tasks.c]
cron              = "* * * * *"
max_concurrent    = 1
on_overlap        = "queue"
run               = "z"
notify = ["slack:#ops", "slack:#fyi"]
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	require.NoError(t, Validate(cfg))

	count := 0
	for _, n := range cfg.Notify.Notifiers {
		if n.ID == "slack:#ops" || n.ID == "slack:#fyi" {
			count++
		}
	}
	assert.Equal(t, 2, count, "each unique token produces one synthetic notifier")
}

func TestInlineToken_InRouteNotifyList(t *testing.T) {
	src := `
[notifiers.slack]
type            = "slack"
webhook_url     = "https://example/hook"

[[route]]
match  = { kinds = ["failed"], task = "backup-*" }
notifiers = ["slack:#ops"]
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	require.NoError(t, Validate(cfg))

	found := false
	for _, n := range cfg.Notify.Notifiers {
		if n.ID == "slack:#ops" {
			found = true
			assert.Equal(t, "#ops", n.SlackChannel)
		}
	}
	assert.True(t, found, "explicit-route token must also synthesise a spec")
}

func TestInlineToken_UnknownParent(t *testing.T) {
	src := `
[tasks.x]
cron              = "* * * * *"
max_concurrent    = 1
on_overlap        = "queue"
run               = "x"
notify = ["slack:#ops"]
`
	_, err := decode([]byte(src), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown parent notifier id")
}

func TestInlineToken_InappCannotBeOverridden(t *testing.T) {
	src := `
[tasks.x]
cron              = "* * * * *"
max_concurrent    = 1
on_overlap        = "queue"
run               = "x"
notify = ["inapp:foo"]
`
	_, err := decode([]byte(src), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no target to override")
}

func TestInlineToken_EmptyOverride(t *testing.T) {
	src := `
[notifiers.slack]
type            = "slack"
webhook_url     = "https://example/hook"

[tasks.x]
cron              = "* * * * *"
max_concurrent    = 1
on_overlap        = "queue"
run               = "x"
notify = ["slack:"]
`
	_, err := decode([]byte(src), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "target override is empty")
}

func TestInlineToken_SlackOverrideMustStartWithHashOrAt(t *testing.T) {
	src := `
[notifiers.slack]
type            = "slack"
webhook_url     = "https://example/hook"

[tasks.x]
cron              = "* * * * *"
max_concurrent    = 1
on_overlap        = "queue"
run               = "x"
notify = ["slack:ops"]
`
	_, err := decode([]byte(src), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must start with # or @")
}

func TestValidate_RejectsColonInNotifierID(t *testing.T) {
	src := `
[notifiers."slack:foo"]
type            = "slack"
webhook_url     = "https://example/hook"
`
	_, err := decode([]byte(src), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must not contain")
}

func TestNotifyConfig_EmptyGlobalNotifiersDropsImplicitInappFromSugar(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.ops]
type = "slack"
webhook_url = "https://example/x"

[notify]
global_notifiers = []

[tasks.backup-db]
cron = "0 3 * * *"
max_concurrent = 1
on_overlap = "queue"
run = "backup.sh"
notify = ["ops"]
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	require.NoError(t, Validate(cfg))

	require.Len(t, cfg.Notify.Routes, 2, "no default catch-all when global_notifiers = []; only the per-task failure + long_running pair")
	for _, r := range cfg.Notify.Routes {
		assert.NotContains(t, r.NotifierID, "inapp",
			"per-task sugar must not implicitly add inapp once the operator has cleared global_notifiers")
	}
}

func TestNotifyConfig_GlobalNotifiersWithCustomChannel(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.slack-ops]
type = "slack"
webhook_url = "https://example/x"

[notify]
global_notifiers = ["slack-ops"]

[tasks.backup-db]
cron = "0 3 * * *"
max_concurrent = 1
on_overlap = "queue"
run = "backup.sh"
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	require.NoError(t, Validate(cfg))

	require.Len(t, cfg.Notify.Routes, 2, "default catch-all (failure + long_running) uses operator-chosen channels, not inapp")
	for _, r := range cfg.Notify.Routes {
		assert.Equal(t, []string{"slack-ops"}, r.NotifierID)
		assert.NotContains(t, r.NotifierID, "inapp")
	}
}

func TestValidate_RejectsUnknownAppendNotifier(t *testing.T) {
	src := `
[notify]
global_notifiers = ["does-not-exist"]
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	err = Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "global_notifiers")
}

func TestDecode_NotifyRetryBudget(t *testing.T) {
	src := schedulerTZHeader + `
[notify]
retry_budget = "5m"
keep_for = "720h"
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	require.NoError(t, Validate(cfg))
	assert.NotZero(t, cfg.Notify.RetryBudget)
	assert.NotZero(t, cfg.Notify.KeepFor)
}

func TestDecode_NotifyCoalesceLimitDefault(t *testing.T) {
	// Omitted coalesce_limit must resolve to the documented default (10), not
	// 0. The outbound coalescer treats 0 as "never force-forward", so a
	// missing default silently disables the periodic check-in cadence.
	cfg, err := decode([]byte(schedulerTZHeader+"\n[notify]\n"), "")
	require.NoError(t, err)
	assert.Equal(t, defaultCoalesceLimit, cfg.Notify.CoalesceLimit)
}

func TestDecode_NotifyRetryBudget_Invalid(t *testing.T) {
	src := schedulerTZHeader + `
[notify]
retry_budget = "not-a-duration"
`
	_, err := decode([]byte(src), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "retry_budget")
}

func TestDecode_NotifyKeepFor_Invalid(t *testing.T) {
	src := schedulerTZHeader + `
[notify]
keep_for = "bad-value"
`
	_, err := decode([]byte(src), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "keep_for")
}

func TestValidate_RejectsTelegramMissingChatID(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.tg]
type = "telegram"
bot_token = "tok"
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	err = Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "chat_id")
}

func TestValidate_RejectsTelegramMissingBotToken(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.tg]
type = "telegram"
chat_id = "-1001"
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	err = Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bot_token")
}

func TestValidate_RejectsTelegramMarkdownV2WithoutTemplatePath(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.tg]
type = "telegram"
bot_token = "tok"
chat_id = "-1001"
parse_mode = "MarkdownV2"
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	err = Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "parse_mode=MarkdownV2")
}

func TestValidate_AcceptsTelegramMarkdownV2WithTemplatePath(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.tg]
type = "telegram"
bot_token = "tok"
chat_id = "-1001"
parse_mode = "MarkdownV2"
template_path = "/etc/runwisp/tg.html"
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	require.NoError(t, Validate(cfg))
}

func TestValidate_SlackChannelBadPrefix(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.s]
type = "slack"
webhook_url = "https://example.com/hook"
channel = "ops"
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	err = Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "# or @")
}

func TestValidate_SlackChannelWithAtPrefix(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.s]
type = "slack"
webhook_url = "https://example.com/hook"
channel = "@user"
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	require.NoError(t, Validate(cfg))
}

func TestValidate_UnknownNotifierType(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.x]
type = "pagerduty"
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	err = Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "pagerduty")
}

func TestValidate_RejectsSlackMissingWebhookURL(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.s]
type = "slack"
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	err = Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "webhook_url is required")
}

func TestDesugarServiceNotify(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.ops]
type = "slack"
webhook_url = "https://example/x"

[services.svc]
run = "svc-process"
instances = 1
notify = ["ops"]
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	ApplyDefaults(cfg)
	require.NoError(t, Validate(cfg))
	// Service task must still produce a route
	found := false
	for _, r := range cfg.Notify.Routes {
		if r.TaskGlob == "svc" {
			found = true
			break
		}
	}
	assert.True(t, found, "service task with notify must produce a route")
}

// TestValidate_RouteSeverityRejected pins that match.severity is not a
// recognized key: it must be rejected at strict decode, not silently accepted
// as dead config.
func TestValidate_RouteSeverityRejected(t *testing.T) {
	src := `
[[route]]
match = { kinds = ["failed"], severity = "error" }
notifiers = ["inapp"]
`
	_, err := decode([]byte(src), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown key")
}

func TestValidate_RouteWithInvalidGlob(t *testing.T) {
	src := `
[[route]]
match = { kinds = ["failed"], task = "[invalid" }
notifiers = ["inapp"]
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	err = Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid task glob")
}

// --- SMTP notifier validation ---------------------------------------------

func TestValidate_SMTP_HappyPath(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.email-ops]
type         = "smtp"
host         = "smtp.example.com"
port         = 587
from         = "RunWisp <runwisp@example.com>"
to           = ["ops@example.com", "Alerts Team <alerts@example.com>"]
cc           = ["audit@example.com"]
username     = "apikey"
password     = "secret"
tls_mode     = "starttls"
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	require.NoError(t, Validate(cfg))
	require.Len(t, cfg.Notify.Notifiers, 1)
	n := cfg.Notify.Notifiers[0]
	assert.Equal(t, "smtp", n.Type)
	assert.Equal(t, 587, n.Port)
	assert.Equal(t, "smtp.example.com", n.Host)
	assert.Equal(t, []string{"ops@example.com", "Alerts Team <alerts@example.com>"}, n.Recipients)
	assert.Equal(t, []string{"audit@example.com"}, n.CC)
}

func TestValidate_SMTP_AuthlessLocalRelay(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.email-local]
type = "smtp"
host = "127.0.0.1"
port = 25
from = "RunWisp <runwisp@example.com>"
to   = ["ops@example.com"]
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	require.NoError(t, Validate(cfg), "auth-less local relay must be accepted")
}

func TestValidate_SMTP_MissingHost(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.email-ops]
type = "smtp"
from = "runwisp@example.com"
to   = ["ops@example.com"]
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	err = Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "host is required")
}

func TestValidate_SMTP_MissingFrom(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.email-ops]
type = "smtp"
host = "smtp.example.com"
to   = ["ops@example.com"]
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	err = Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "from is required")
}

func TestValidate_SMTP_InvalidFrom(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.email-ops]
type = "smtp"
host = "smtp.example.com"
from = "not-an-email"
to   = ["ops@example.com"]
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	err = Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "from")
}

func TestValidate_SMTP_EmptyTo(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.email-ops]
type = "smtp"
host = "smtp.example.com"
from = "runwisp@example.com"
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	err = Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "to is required")
}

func TestValidate_SMTP_TLSOffRejectedWithCreds(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.email-ops]
type     = "smtp"
host     = "smtp.example.com"
from     = "runwisp@example.com"
to       = ["ops@example.com"]
username = "u"
password = "p"
tls_mode = "off"
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	err = Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "PLAIN auth")
}

func TestValidate_SMTP_BadTLSValue(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.email-ops]
type = "smtp"
host = "smtp.example.com"
from = "runwisp@example.com"
to   = ["ops@example.com"]
tls_mode = "wat"
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	err = Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "tls")
}

func TestValidate_SMTP_BadRecipientAddress(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.email-ops]
type = "smtp"
host = "smtp.example.com"
from = "runwisp@example.com"
to   = ["not-an-email"]
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	err = Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not valid")
}

func TestValidate_SMTP_UsernameWithoutPasswordRejected(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.email-ops]
type     = "smtp"
host     = "smtp.example.com"
from     = "runwisp@example.com"
to       = ["ops@example.com"]
username = "u"
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	err = Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "username and password must be set together")
}

func TestInlineToken_SMTPRecipientOverride(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.email-ops]
type         = "smtp"
host         = "smtp.example.com"
from         = "RunWisp <runwisp@example.com>"
to           = ["ops@example.com"]
username     = "apikey"
password     = "secret"

[tasks.backup-db]
cron              = "0 3 * * *"
max_concurrent    = 1
on_overlap        = "queue"
run               = "backup.sh"
notify = ["email-ops:alerts@example.com"]
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	require.NoError(t, Validate(cfg))

	require.Len(t, cfg.Notify.Notifiers, 2, "parent + synthesised override")
	var synth NotifierSpec
	for _, n := range cfg.Notify.Notifiers {
		if n.ID == "email-ops:alerts@example.com" {
			synth = n
		}
	}
	require.Equal(t, "email-ops:alerts@example.com", synth.ID)
	assert.Equal(t, []string{"alerts@example.com"}, synth.Recipients)
	assert.Empty(t, synth.CC, "override clears CC from parent")
}

func TestInlineToken_SMTPRejectsBadEmail(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.email-ops]
type         = "smtp"
host         = "smtp.example.com"
from         = "runwisp@example.com"
to           = ["ops@example.com"]
username     = "u"
password     = "p"

[tasks.x]
cron              = "* * * * *"
max_concurrent    = 1
on_overlap        = "queue"
run               = "x"
notify = ["email-ops:bad@@@"]
`
	_, err := decode([]byte(src), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not a valid email")
}

func TestValidate_WebhookHappyPath(t *testing.T) {
	src := `
[notifiers.my-hook]
type = "webhook"
url  = "https://example.com/hook"

[notifiers.my-hook.headers]
Authorization = "Bearer tok"
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	require.NoError(t, Validate(cfg))
	require.Len(t, cfg.Notify.Notifiers, 1)
	assert.Equal(t, "https://example.com/hook", cfg.Notify.Notifiers[0].URL)
	assert.Equal(t, "Bearer tok", cfg.Notify.Notifiers[0].Headers["Authorization"])
}

func TestValidate_WebhookMissingURL(t *testing.T) {
	src := `
[notifiers.my-hook]
type = "webhook"
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	err = Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "url is required")
}

func TestValidate_WebhookInvalidScheme(t *testing.T) {
	src := `
[notifiers.my-hook]
type = "webhook"
url  = "ftp://example.com/hook"
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	err = Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "http or https")
}

func TestValidate_WebhookEmptyHeaderKey(t *testing.T) {
	spec := &NotifierSpec{
		ID:      "my-hook",
		Type:    "webhook",
		URL:     "https://example.com/hook",
		Headers: map[string]string{"": "val"},
	}
	err := validateWebhookNotifier(spec)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "header key must not be empty")
}

func TestInlineToken_WebhookRejectsOverride(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.my-hook]
type = "webhook"
url  = "https://example.com/hook"

[tasks.foo]
cron              = "* * * * *"
run               = "true"
notify = ["my-hook:override"]
`
	_, err := decode([]byte(src), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "do not support inline target overrides")
}

func TestValidate_DiscordHappyPath(t *testing.T) {
	src := `
[notifiers.discord-ops]
type        = "discord"
webhook_url = "https://discord.com/api/webhooks/123/token"
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	require.NoError(t, Validate(cfg))
	require.Len(t, cfg.Notify.Notifiers, 1)
	assert.Equal(t, "https://discord.com/api/webhooks/123/token", cfg.Notify.Notifiers[0].WebhookURL)
}

func TestValidate_DiscordMissingWebhookURL(t *testing.T) {
	src := `
[notifiers.discord-ops]
type = "discord"
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	err = Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "webhook_url is required for type=discord")
}

func TestValidate_DiscordInvalidScheme(t *testing.T) {
	src := `
[notifiers.discord-ops]
type        = "discord"
webhook_url = "ftp://discord.com/api/webhooks/123/token"
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	err = Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "http or https")
}

func TestInlineToken_DiscordRejectsOverride(t *testing.T) {
	src := schedulerTZHeader + `
[notifiers.discord-ops]
type        = "discord"
webhook_url = "https://discord.com/api/webhooks/123/token"

[tasks.foo]
cron              = "* * * * *"
run               = "true"
notify = ["discord-ops:override"]
`
	_, err := decode([]byte(src), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "do not support inline target overrides")
}

func TestValidate_RouteEmptyNotifyList(t *testing.T) {
	src := `
[[route]]
match = { kinds = ["failed"] }
notifiers = []
`
	cfg, err := decode([]byte(src), "")
	require.NoError(t, err)
	err = Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "notifiers list is empty")
}

// A route whose match.task names a task that is gone (renamed by an import, or
// removed) is flagged on load. A route aimed at a task from an included file
// is not, because the check runs after every include is merged.
func TestStaleRouteWarnings_FlagsOnlyRoutesNoTaskMatches(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include = ["conf.d/*.toml"]

[[route]]
match = { task = "backup" }
notifiers = ["inapp"]

[[route]]
match = { task = "included-*" }
notifiers = ["inapp"]

[tasks.backup-db]
run = "backup.sh"
cron = "0 3 * * *"
`,
		"conf.d/svc.toml": `
[tasks.included-report]
run = "report.sh"
cron = "0 4 * * *"
`,
	})
	cfg, err := Load(filepath.Join(dir, "runwisp.toml"))
	require.NoError(t, err)

	warnings := strings.Join(Warnings(cfg), "\n")
	assert.Contains(t, warnings, `[[route]] match.task "backup" matches no task`)
	assert.NotContains(t, warnings, `"included-*"`)
}
