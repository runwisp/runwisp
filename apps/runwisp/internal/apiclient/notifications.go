// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package apiclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
)

// ListNotifications fetches one page, the newest when before is ""; pass the
// previous response's NextCursor for the next.
func (c *Client) ListNotifications(ctx context.Context, limit int, before string) (server.NotificationsListBody, error) {
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if before != "" {
		q.Set("before", before)
	}
	path := "/api/notifications"
	if encoded := q.Encode(); encoded != "" {
		path = path + "?" + encoded
	}
	var page server.NotificationsListBody
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &page); err != nil {
		return server.NotificationsListBody{}, err
	}
	return page, nil
}

func (c *Client) MarkAllNotificationsRead(ctx context.Context) error {
	return c.doJSON(ctx, http.MethodPost, "/api/notifications/read", nil, nil)
}

func (c *Client) MarkNotificationRead(ctx context.Context, id string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/notifications/"+url.PathEscape(id)+"/read", nil, nil)
}

func (c *Client) MarkNotificationUnread(ctx context.Context, id string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/notifications/"+url.PathEscape(id)+"/unread", nil, nil)
}

func (c *Client) UnreadNotificationCount(ctx context.Context) (int64, error) {
	var resp server.NotificationUnreadBody
	if err := c.doJSON(ctx, http.MethodGet, "/api/notifications/unread-count", nil, &resp); err != nil {
		return 0, err
	}
	return resp.Count, nil
}

// DecodeNotificationEnvelope decodes a notification.created or
// notification.updated event; both share one JSON shape.
func DecodeNotificationEnvelope(data []byte) (server.NotificationCreatedEvent, error) {
	var env server.NotificationCreatedEvent
	if err := json.Unmarshal(data, &env); err != nil {
		return server.NotificationCreatedEvent{}, fmt.Errorf("decode notification: %w", err)
	}
	return env, nil
}

func DecodeUnreadCountEnvelope(data []byte) (int64, error) {
	var env server.NotificationUnreadCountEvent
	if err := json.Unmarshal(data, &env); err != nil {
		return 0, fmt.Errorf("decode unread count: %w", err)
	}
	return env.UnreadCount, nil
}
