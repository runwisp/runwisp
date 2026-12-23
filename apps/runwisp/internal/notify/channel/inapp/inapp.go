// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package inapp

import (
	"context"

	"github.com/runwisp/runwisp/apps/runwisp/internal/notify"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/render"
)

// Channel is the in-app notify.Channel in front of the Coalescer.
type Channel struct {
	id        string
	renderer  render.Renderer
	coalescer *Coalescer
}

func New(id string, renderer render.Renderer, coalescer *Coalescer) *Channel {
	return &Channel{id: id, renderer: renderer, coalescer: coalescer}
}

func (c *Channel) ID() string                  { return c.id }
func (c *Channel) Close(context.Context) error { return nil }

func (c *Channel) ResetTask(_ context.Context, task string) { c.coalescer.ResetTask(task) }

func (c *Channel) Execute(ctx context.Context, ev *notify.Event) error {
	rendered, err := c.renderer.Render(ev)
	if err != nil {
		return err
	}
	title := rendered.Title
	if title == "" {
		title = render.DefaultTitle(ev)
	}
	c.coalescer.Receive(ctx, title, string(rendered.Body), ev)
	return nil
}

// IngestSynthetic takes delivery-failure events straight from the dispatcher.
// They bypass the router, so a failure can't cause another one in a cycle.
func (c *Channel) IngestSynthetic(ev *notify.Event) {
	_ = c.Execute(context.Background(), ev)
}
