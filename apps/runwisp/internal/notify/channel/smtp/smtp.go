// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package smtp sends notifications through an SMTP relay as
// multipart/alternative mail (HTML plus derived plain text). Every send opens a
// new connection, which is simple and survives relay restarts.
package smtp

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/textproto"
	"regexp"
	"slices"
	"strings"

	gomail "github.com/wneessen/go-mail"

	"github.com/runwisp/runwisp/apps/runwisp/internal/notify"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/render"
)

const (
	tlsModeSTARTTLS = "starttls"
	tlsModeImplicit = "implicit"
	tlsModeOff      = "off"
)

type Channel struct {
	cfg Config
}

type Config struct {
	ID            string
	Host          string
	Port          int
	TLSMode       string // "starttls" | "implicit" | "off" | "" (port-derived)
	TLSSkipVerify bool
	Username      string
	Password      string
	From          string
	ReplyTo       string
	Recipients    []string
	CC            []string
	BCC           []string
	Backoff       notify.BackoffConfig
	Renderer      render.Renderer
	// NewClient replaces the go-mail client; nil uses the real one.
	NewClient func(host string, port int, tlsMode string, tlsSkipVerify bool, username, password string) (sender, error)
}

type sender interface {
	DialAndSendWithContext(ctx context.Context, messages ...*gomail.Msg) error
}

// New only validates the config; the relay is first dialled in Execute.
func New(cfg Config) (*Channel, error) {
	if strings.TrimSpace(cfg.Host) == "" {
		return nil, fmt.Errorf("smtp channel %q: host is required", cfg.ID)
	}
	if strings.TrimSpace(cfg.From) == "" {
		return nil, fmt.Errorf("smtp channel %q: from is required", cfg.ID)
	}
	if len(cfg.Recipients) == 0 {
		return nil, fmt.Errorf("smtp channel %q: at least one recipient is required", cfg.ID)
	}
	if cfg.Renderer == nil {
		return nil, fmt.Errorf("smtp channel %q: renderer is required", cfg.ID)
	}
	cfg.Host = strings.TrimSpace(cfg.Host)
	cfg.TLSMode = normalizeTLSMode(cfg.TLSMode, cfg.Port)
	cfg.Recipients = slices.Clone(cfg.Recipients)
	cfg.CC = slices.Clone(cfg.CC)
	cfg.BCC = slices.Clone(cfg.BCC)
	if cfg.NewClient == nil {
		cfg.NewClient = defaultClient
	}
	if cfg.TLSSkipVerify {
		slog.Warn("smtp channel skipping TLS certificate verification — acceptable only in operator-controlled environments",
			"channel", cfg.ID, "host", cfg.Host, "port", cfg.Port)
	}
	return &Channel{cfg: cfg}, nil
}

func (c *Channel) ID() string                  { return c.cfg.ID }
func (c *Channel) Close(context.Context) error { return nil }
func (c *Channel) String() string              { return "smtp:" + c.cfg.ID }

func (c *Channel) Execute(ctx context.Context, ev *notify.Event) error {
	rendered, err := c.cfg.Renderer.Render(ev)
	if err != nil {
		return fmt.Errorf("%s: render: %w", c, err)
	}
	htmlBody := string(rendered.Body)
	textBody := htmlToText(htmlBody)
	subject := strings.TrimSpace(rendered.Title)
	if subject == "" {
		subject = "RunWisp notification"
	}

	msg, err := c.buildMsg(subject, htmlBody, textBody)
	if err != nil {
		return fmt.Errorf("%s: build message: %w", c, err)
	}

	op := func(ctx context.Context) error {
		client, err := c.dial()
		if err != nil {
			return err
		}
		if err := client.DialAndSendWithContext(ctx, msg); err != nil {
			return classify(err)
		}
		return nil
	}

	if err := notify.RetryWithBackoff(ctx, c.cfg.Backoff, op); err != nil {
		return fmt.Errorf("%s: %w", c, notify.RedactError(err, c.cfg.Password))
	}
	return nil
}

func (c *Channel) buildMsg(subject, htmlBody, textBody string) (*gomail.Msg, error) {
	if err := notify.RejectMailHeaderCRLF("smtp", subject, c.cfg.From, c.cfg.ReplyTo, c.cfg.Recipients, c.cfg.CC, c.cfg.BCC); err != nil {
		return nil, err
	}
	m := gomail.NewMsg()
	if err := c.setAddresses(m); err != nil {
		return nil, err
	}
	m.Subject(subject)
	// RFC 2046 wants the most preferred alternative last, so HTML follows text.
	m.SetBodyString(gomail.TypeTextPlain, textBody)
	m.AddAlternativeString(gomail.TypeTextHTML, htmlBody)
	m.SetGenHeader(gomail.HeaderUserAgent, "runwisp-notify/1")
	m.SetGenHeader("Auto-Submitted", "auto-generated")
	m.SetGenHeader("X-Auto-Response-Suppress", "All")
	return m, nil
}

func (c *Channel) setAddresses(m *gomail.Msg) error {
	if err := m.From(c.cfg.From); err != nil {
		return fmt.Errorf("from %q: %w", c.cfg.From, err)
	}
	if err := m.To(c.cfg.Recipients...); err != nil {
		return fmt.Errorf("to %v: %w", c.cfg.Recipients, err)
	}
	if len(c.cfg.CC) > 0 {
		if err := m.Cc(c.cfg.CC...); err != nil {
			return fmt.Errorf("cc %v: %w", c.cfg.CC, err)
		}
	}
	if len(c.cfg.BCC) > 0 {
		if err := m.Bcc(c.cfg.BCC...); err != nil {
			return fmt.Errorf("bcc %v: %w", c.cfg.BCC, err)
		}
	}
	if c.cfg.ReplyTo != "" {
		if err := m.ReplyTo(c.cfg.ReplyTo); err != nil {
			return fmt.Errorf("reply-to %q: %w", c.cfg.ReplyTo, err)
		}
	}
	return nil
}

func (c *Channel) dial() (sender, error) {
	return c.cfg.NewClient(c.cfg.Host, c.cfg.Port, c.cfg.TLSMode, c.cfg.TLSSkipVerify, c.cfg.Username, c.cfg.Password)
}

func defaultClient(host string, port int, tlsMode string, tlsSkipVerify bool, username, password string) (sender, error) {
	opts := []gomail.Option{}
	if port > 0 {
		opts = append(opts, gomail.WithPort(port))
	}
	switch tlsMode {
	case tlsModeImplicit:
		opts = append(opts, gomail.WithSSL())
	case tlsModeOff:
		opts = append(opts, gomail.WithTLSPolicy(gomail.NoTLS))
	default: // starttls
		opts = append(opts, gomail.WithTLSPolicy(gomail.TLSMandatory))
	}
	if tlsSkipVerify {
		// Only the operator's tls_skip_verify turns certificate checks off. The
		// MinVersion floor still applies then.
		opts = append(opts, gomail.WithTLSConfig(&tls.Config{ //nolint:gosec // NOSONAR S4830,S5527: operator-opted-in via tls_skip_verify
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: tlsSkipVerify,
		}))
	}
	if username != "" {
		opts = append(opts,
			gomail.WithSMTPAuth(gomail.SMTPAuthLogin),
			gomail.WithUsername(username),
			gomail.WithPassword(password),
		)
	} else {
		opts = append(opts, gomail.WithSMTPAuth(gomail.SMTPAuthNoAuth))
	}
	return gomail.NewClient(host, opts...)
}

// classify marks an error permanent or transient for the retry loop. A 4xx/5xx
// reply while go-mail dials (HELO, STARTTLS, AUTH) arrives as a textproto.Error
// without a SendError, so both are checked. Anything else is transient.
func classify(err error) error {
	if sendErr, ok := errors.AsType[*gomail.SendError](err); ok {
		if sendErr.IsTemp() {
			return err
		}
		return notify.Permanent(err)
	}
	if tpErr, ok := errors.AsType[*textproto.Error](err); ok && tpErr.Code >= 500 && tpErr.Code < 600 {
		return notify.Permanent(err)
	}
	return err
}

// normalizeTLSMode derives an empty tls setting from the port: 465 is implicit
// TLS, everything else STARTTLS.
func normalizeTLSMode(mode string, port int) string {
	mode = strings.ToLower(strings.TrimSpace(mode))
	switch mode {
	case tlsModeSTARTTLS, tlsModeImplicit, tlsModeOff:
		return mode
	}
	if port == 465 {
		return tlsModeImplicit
	}
	return tlsModeSTARTTLS
}

var tagRE = regexp.MustCompile(`<[^>]+>`)

var wsRE = regexp.MustCompile(`[ \t]+`)

var blankLineRE = regexp.MustCompile(`\n{3,}`)

// htmlToText derives the plain-text alternative for mail clients that don't
// render HTML. It is not a faithful rendering; template_path is there for more.
func htmlToText(s string) string {
	r := strings.NewReplacer(
		"<br>", "\n",
		"<br/>", "\n",
		"<br />", "\n",
		"<BR>", "\n",
		"</p>", "\n\n",
		"</P>", "\n\n",
		"</div>", "\n",
		"</DIV>", "\n",
		"</h1>", "\n\n",
		"</h2>", "\n\n",
		"</h3>", "\n\n",
		"</h4>", "\n\n",
		"</h5>", "\n\n",
		"</h6>", "\n\n",
		"</li>", "\n",
		"</LI>", "\n",
		"</pre>", "\n",
		"</PRE>", "\n",
	)
	s = r.Replace(s)
	s = tagRE.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	s = wsRE.ReplaceAllString(s, " ")
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " \t")
	}
	s = strings.Join(lines, "\n")
	s = blankLineRE.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}
