// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package testutil holds the fakes shared by the notify subpackages' tests.
package testutil

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/notify"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/render"
	"github.com/stretchr/testify/require"
)

func NewFastBackoff() notify.BackoffConfig {
	return notify.BackoffConfig{
		InitialInterval: 5 * time.Millisecond,
		MaxInterval:     20 * time.Millisecond,
		MaxElapsedTime:  100 * time.Millisecond,
		Multiplier:      2.0,
	}
}

func NewFastTransport() *notify.HTTPProvider {
	return &notify.HTTPProvider{
		Client:    &http.Client{Timeout: 2 * time.Second},
		Backoff:   NewFastBackoff(),
		UserAgent: "runwisp-notify/test",
	}
}

func NewTestRenderer(t *testing.T, kind string) render.Renderer {
	t.Helper()
	body, err := render.LoadDefaultTemplate(kind)
	require.NoError(t, err)
	r, err := render.NewTemplateRenderer(kind+":test", body, render.DefaultTitle, render.TemplateContext{})
	require.NoError(t, err)
	return r
}

// FakeChannel records every Execute call and can return a configured error.
type FakeChannel struct {
	IDValue string
	Err     error

	mu       sync.Mutex
	received []*notify.Event
	closed   bool
}

func NewFakeChannel(id string) *FakeChannel {
	return &FakeChannel{IDValue: id}
}

func (f *FakeChannel) ID() string { return f.IDValue }

func (f *FakeChannel) Execute(ctx context.Context, ev *notify.Event) error {
	f.mu.Lock()
	f.received = append(f.received, ev)
	err := f.Err
	f.mu.Unlock()
	if err != nil {
		return err
	}
	return ctx.Err()
}

func (f *FakeChannel) Close(context.Context) error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	return nil
}

func (f *FakeChannel) Received() []*notify.Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]*notify.Event, len(f.received))
	copy(out, f.received)
	return out
}

func (f *FakeChannel) Closed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}
