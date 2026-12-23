// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package sendmail pipes a plain-text mail to the host's sendmail binary, as
// crond does with MAILTO output. A box that already mailed its cron output
// needs no relay or credentials for it; queueing and retrying stay the MTA's
// job.
package sendmail

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"mime"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/notify"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/render"
)

// exTempFail is EX_TEMPFAIL from sysexits.h, a full queue or an unreachable
// relay. It is the only exit status worth a retry; anything else will fail
// again.
const exTempFail = 75

// defaultPaths are where a sendmail-compatible binary lives. Postfix, exim,
// msmtp and ssmtp all provide /usr/sbin/sendmail; the others are historical.
var defaultPaths = []string{
	"/usr/sbin/sendmail",
	"/usr/lib/sendmail",
	"/usr/bin/sendmail",
}

// maxStderr caps how much of the MTA's output goes into the error, and so into
// the log and a notify_delivery_failed event.
const maxStderr = 4 << 10

type Channel struct {
	cfg Config
}

// runner runs the binary at path with the message on stdin.
type runner func(ctx context.Context, path string, args []string, stdin []byte) error

type Config struct {
	ID string
	// Path is an explicit sendmail binary. Empty means defaultPaths, then $PATH.
	Path       string
	From       string
	ReplyTo    string
	Recipients []string
	CC         []string
	BCC        []string
	Backoff    notify.BackoffConfig
	Renderer   render.Renderer

	// Test seams; nil means the real thing.
	Now      func() time.Time
	LookPath func(string) (string, error)
	Run      runner
}

// New validates the configuration but not that the binary exists: the daemon
// may boot before the MTA is installed. A delivery failure then says what is
// missing.
func New(cfg Config) (*Channel, error) {
	if strings.TrimSpace(cfg.From) == "" {
		return nil, fmt.Errorf("sendmail channel %q: from is required", cfg.ID)
	}
	if len(cfg.Recipients) == 0 {
		return nil, fmt.Errorf("sendmail channel %q: at least one recipient is required", cfg.ID)
	}
	if cfg.Renderer == nil {
		return nil, fmt.Errorf("sendmail channel %q: renderer is required", cfg.ID)
	}

	cfg.Path = strings.TrimSpace(cfg.Path)
	cfg.From = strings.TrimSpace(cfg.From)
	cfg.ReplyTo = strings.TrimSpace(cfg.ReplyTo)
	cfg.Recipients = slices.Clone(cfg.Recipients)
	cfg.CC = slices.Clone(cfg.CC)
	cfg.BCC = slices.Clone(cfg.BCC)
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.LookPath == nil {
		cfg.LookPath = exec.LookPath
	}
	if cfg.Run == nil {
		cfg.Run = runCommand
	}
	return &Channel{cfg: cfg}, nil
}

func (c *Channel) ID() string                  { return c.cfg.ID }
func (c *Channel) Close(context.Context) error { return nil }
func (c *Channel) String() string              { return "sendmail:" + c.cfg.ID }

func (c *Channel) Execute(ctx context.Context, ev *notify.Event) error {
	rendered, err := c.cfg.Renderer.Render(ev)
	if err != nil {
		return fmt.Errorf("%s: render: %w", c, err)
	}
	subject := strings.TrimSpace(rendered.Title)
	if subject == "" {
		subject = "RunWisp notification"
	}

	msg, err := c.compose(subject, string(rendered.Body))
	if err != nil {
		return fmt.Errorf("%s: %w", c, err)
	}

	path, err := c.resolve()
	if err != nil {
		return fmt.Errorf("%s: %w", c, err)
	}

	op := func(ctx context.Context) error {
		// -t takes the recipients from the headers, so an address can never become an
		// argument or a flag. -i keeps a line with a single "." from ending the message
		// early.
		return classifyExit(c.cfg.Run(ctx, path, []string{"-t", "-i"}, msg))
	}
	if err := notify.RetryWithBackoff(ctx, c.cfg.Backoff, op); err != nil {
		return fmt.Errorf("%s: %w", c, err)
	}
	return nil
}

// resolve finds the sendmail binary. A configured path is used as it is.
func (c *Channel) resolve() (string, error) {
	if c.cfg.Path != "" {
		return c.cfg.Path, nil
	}
	for _, candidate := range defaultPaths {
		if _, err := c.cfg.LookPath(candidate); err == nil {
			return candidate, nil
		}
	}
	if found, err := c.cfg.LookPath("sendmail"); err == nil {
		return found, nil
	}
	return "", notify.Permanent(fmt.Errorf(
		"no sendmail binary found in %s or $PATH; install an MTA (Postfix, exim, msmtp) "+
			"or set sendmail_path", strings.Join(defaultPaths, ", ")))
}

func (c *Channel) compose(subject, body string) ([]byte, error) {
	if err := notify.RejectMailHeaderCRLF("sendmail", subject, c.cfg.From, c.cfg.ReplyTo, c.cfg.Recipients, c.cfg.CC, c.cfg.BCC); err != nil {
		return nil, err
	}

	var b strings.Builder
	writeHeader(&b, "From", c.cfg.From)
	if c.cfg.ReplyTo != "" {
		writeHeader(&b, "Reply-To", c.cfg.ReplyTo)
	}
	writeHeader(&b, "To", strings.Join(c.cfg.Recipients, ", "))
	if len(c.cfg.CC) > 0 {
		writeHeader(&b, "Cc", strings.Join(c.cfg.CC, ", "))
	}
	if len(c.cfg.BCC) > 0 {
		// sendmail -t reads Bcc from here and strips it before delivery.
		writeHeader(&b, "Bcc", strings.Join(c.cfg.BCC, ", "))
	}
	writeHeader(&b, "Subject", mime.QEncoding.Encode("utf-8", subject))
	writeHeader(&b, "Date", c.cfg.Now().Format(time.RFC1123Z))
	writeHeader(&b, "MIME-Version", "1.0")
	writeHeader(&b, "Content-Type", "text/plain; charset=utf-8")
	// Keeps a failing task from starting a conversation with an autoresponder.
	writeHeader(&b, "Auto-Submitted", "auto-generated")
	writeHeader(&b, "X-Auto-Response-Suppress", "All")
	writeHeader(&b, "User-Agent", "runwisp-notify/1")
	b.WriteString("\n")
	b.WriteString(body)
	if !strings.HasSuffix(body, "\n") {
		b.WriteString("\n")
	}
	return []byte(b.String()), nil
}

func writeHeader(b *strings.Builder, name, value string) {
	b.WriteString(name)
	b.WriteString(": ")
	b.WriteString(value)
	b.WriteString("\n")
}

// runCommand is the production runner.
func runCommand(ctx context.Context, path string, args []string, stdin []byte) error {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Stdin = bytes.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return &ExitError{Code: exitErr.ExitCode(), Stderr: trimStderr(stderr.String())}
	}
	// It could not be started at all, which a retry won't change.
	return notify.Permanent(fmt.Errorf("run %s: %w", path, err))
}

// ExitError is a sendmail binary that exited non-zero. Exported so a test
// runner can return one: *exec.ExitError has no usable constructor.
type ExitError struct {
	Code   int
	Stderr string
}

func (e *ExitError) Error() string {
	msg := fmt.Sprintf("sendmail exited %d", e.Code)
	if e.Code == exTempFail {
		msg += " (EX_TEMPFAIL)"
	}
	if e.Stderr != "" {
		msg += ": " + e.Stderr
	}
	return msg
}

func (e *ExitError) Permanent() bool { return e.Code != exTempFail }

// classifyExit decides whether to retry. It is not part of the runner so that a
// fake runner gets the same decision.
func classifyExit(err error) error {
	if exitErr, ok := errors.AsType[*ExitError](err); ok && exitErr.Permanent() {
		return notify.Permanent(exitErr)
	}
	return err
}

func trimStderr(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > maxStderr {
		s = s[:maxStderr] + "…"
	}
	return s
}
