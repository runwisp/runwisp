// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package webhook POSTs a JSON body rendered from the event template to an
// operator-supplied URL with optional custom headers.
package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/runwisp/runwisp/apps/runwisp/internal/notify"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/render"
)

type Channel struct {
	kind      string
	id        string
	url       string
	headers   http.Header
	transport *notify.HTTPProvider
	renderer  render.Renderer
	fields    map[string]string
}

type Config struct {
	// Kind labels the channel in errors and logs, for providers built on top of
	// this one (e.g. "discord"). Empty means "webhook".
	Kind      string
	ID        string
	URL       string
	Headers   map[string]string // optional; merged into every request
	Renderer  render.Renderer
	Transport *notify.HTTPProvider // optional; default constructed when nil
	// Fields are string keys set on the rendered JSON object, over any the template
	// wrote (e.g. Pushover's credentials). Kept out of the template so a
	// template_path override can't drop them.
	Fields map[string]string
}

func New(cfg Config) (*Channel, error) {
	kind := cfg.Kind
	if kind == "" {
		kind = "webhook"
	}
	if cfg.URL == "" {
		return nil, fmt.Errorf("%s channel %q: url is required", kind, cfg.ID)
	}
	if cfg.Renderer == nil {
		return nil, fmt.Errorf("%s channel %q: renderer is required", kind, cfg.ID)
	}
	transport := cfg.Transport
	if transport == nil {
		transport = notify.NewHTTPProvider()
	}
	var h http.Header
	if len(cfg.Headers) > 0 {
		h = make(http.Header, len(cfg.Headers))
		for k, v := range cfg.Headers {
			h.Set(k, v)
		}
	}
	return &Channel{
		kind:      kind,
		id:        cfg.ID,
		url:       cfg.URL,
		headers:   h,
		transport: transport,
		renderer:  cfg.Renderer,
		fields:    cfg.Fields,
	}, nil
}

func (c *Channel) ID() string                  { return c.id }
func (c *Channel) Close(context.Context) error { return nil }

func (c *Channel) String() string { return c.kind + ":" + c.id }

func (c *Channel) Execute(ctx context.Context, ev *notify.Event) error {
	rendered, err := c.renderer.Render(ev)
	if err != nil {
		return fmt.Errorf("%s: render: %w", c, err)
	}
	body := rendered.Body
	if len(c.fields) > 0 {
		body, err = injectFields(body, c.fields)
		if err != nil {
			return fmt.Errorf("%s: inject fields: %w", c, err)
		}
	}
	if err := c.transport.Post(ctx, c.url, "application/json", body, c.headers); err != nil {
		return fmt.Errorf("%s: %w", c, notify.RedactError(err, c.url))
	}
	return nil
}

func injectFields(body []byte, fields map[string]string) ([]byte, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil {
		return nil, err
	}
	if obj == nil {
		return nil, errors.New("the template rendered null, not a JSON object")
	}
	for k, v := range fields {
		enc, _ := json.Marshal(v)
		obj[k] = enc
	}
	var buf bytes.Buffer
	e := json.NewEncoder(&buf)
	e.SetEscapeHTML(false)
	if err := e.Encode(obj); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}
