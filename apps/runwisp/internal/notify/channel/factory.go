// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package channel builds notify channels from their specs. It is apart from
// notify because every provider sub-package imports notify.
package channel

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/channel/sendmail"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/channel/smtp"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/channel/telegram"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/channel/webhook"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/render"
)

// NotifierSpec is a config.NotifierSpec with secrets resolved, plus the runtime
// values the caller binds before Build.
type NotifierSpec struct {
	config.NotifierSpec

	// Template is the content of template_path; "" means the default for Type.
	Template string
	// Transport overrides the HTTP transport, for the retry_budget setting. Nil
	// means the defaults.
	Transport *notify.HTTPProvider
	// Backoff is the same for smtp and sendmail, which don't use Transport. Zero
	// means notify.DefaultBackoff().
	Backoff notify.BackoffConfig
	// RenderContext holds the daemon's values for the templates. Whatever is
	// missing collapses its block.
	RenderContext render.TemplateContext
}

var notifierTypes = []string{"slack", "discord", "ntfy", "gotify", "pushover", "webhook", "telegram", "smtp", "sendmail"}

// Build turns a NotifierSpec into a notify.Channel. The in-app channel is built
// elsewhere, since it needs the Coalescer and Hub.
func Build(spec NotifierSpec) (notify.Channel, error) {
	if !slices.Contains(notifierTypes, spec.Type) {
		return nil, fmt.Errorf("unknown notifier type %q (id=%s)", spec.Type, spec.ID)
	}
	body := spec.Template
	if body == "" {
		var err error
		if body, err = render.LoadDefaultTemplate(spec.Type); err != nil {
			return nil, err
		}
	}
	r, err := render.NewTemplateRenderer(spec.Type+":"+spec.ID, body, render.DefaultTitle, spec.RenderContext)
	if err != nil {
		return nil, err
	}
	switch spec.Type {
	case "telegram":
		return telegram.New(telegram.Config{
			ID:        spec.ID,
			BotToken:  spec.BotToken,
			ChatID:    spec.ChatID,
			ParseMode: spec.ParseMode,
			Renderer:  r,
			Transport: spec.Transport,
		})
	case "smtp":
		return smtp.New(smtp.Config{
			ID:            spec.ID,
			Host:          spec.Host,
			Port:          spec.Port,
			TLSMode:       spec.TLSMode,
			TLSSkipVerify: spec.TLSSkipVerify,
			Username:      spec.Username,
			Password:      spec.Password,
			From:          spec.From,
			ReplyTo:       spec.ReplyTo,
			Recipients:    spec.Recipients,
			CC:            spec.CC,
			BCC:           spec.BCC,
			Backoff:       spec.Backoff,
			Renderer:      r,
		})
	case "sendmail":
		return sendmail.New(sendmail.Config{
			ID:         spec.ID,
			Path:       spec.SendmailPath,
			From:       spec.From,
			ReplyTo:    spec.ReplyTo,
			Recipients: spec.Recipients,
			CC:         spec.CC,
			BCC:        spec.BCC,
			Backoff:    spec.Backoff,
			Renderer:   r,
		})
	}
	cfg := webhookConfig(spec)
	cfg.Renderer = r
	return webhook.New(cfg)
}

const ntfyDefaultURL = "https://ntfy.sh"

const pushoverEndpoint = "https://api.pushover.net/1/messages.json"

// webhookConfig maps the JSON-over-HTTP types onto the webhook channel. Body
// fields are injected after rendering, so a template_path override can't drop
// them.
func webhookConfig(spec NotifierSpec) webhook.Config {
	cfg := webhook.Config{Kind: spec.Type, ID: spec.ID, Transport: spec.Transport}
	switch spec.Type {
	case "slack":
		cfg.URL = spec.WebhookURL
		if spec.SlackChannel != "" {
			cfg.Fields = map[string]string{"channel": spec.SlackChannel}
		}
	case "discord":
		cfg.URL = spec.WebhookURL
		if cfg.Transport == nil {
			cfg.Transport = notify.NewHTTPProvider()
		}
		if cfg.Transport.Body429Fn == nil {
			cfg.Transport.Body429Fn = parseDiscordRetryAfter
		}
	case "ntfy":
		// JSON publishes go to the server root; the topic is in the body.
		cfg.URL = strings.TrimRight(cmp.Or(spec.URL, ntfyDefaultURL), "/")
		if spec.Token != "" {
			cfg.Headers = map[string]string{"Authorization": "Bearer " + spec.Token}
		}
		cfg.Fields = map[string]string{"topic": spec.Topic}
	case "gotify":
		if spec.URL != "" {
			cfg.URL = strings.TrimRight(spec.URL, "/") + "/message"
		}
		cfg.Headers = map[string]string{"X-Gotify-Key": spec.Token}
	case "pushover":
		cfg.URL = pushoverEndpoint
		cfg.Fields = map[string]string{"token": spec.Token, "user": spec.User}
	default: // "webhook"
		cfg.URL = spec.URL
		cfg.Headers = spec.Headers
	}
	return cfg
}

// parseDiscordRetryAfter reads retry_after (fractional seconds) from a Discord
// 429 body, 0 when there is none.
func parseDiscordRetryAfter(body []byte) time.Duration {
	var resp struct {
		RetryAfter float64 `json:"retry_after"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return 0
	}
	if resp.RetryAfter <= 0 {
		return 0
	}
	return time.Duration(math.Round(resp.RetryAfter*1000)) * time.Millisecond
}
