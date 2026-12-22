// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package apiclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
)

// GetChat fetches every turn of the agent chat a run belongs to.
func (c *Client) GetChat(ctx context.Context, runID string) (*server.ChatBody, error) {
	return doJSONAs[server.ChatBody](ctx, c, http.MethodGet, fmt.Sprintf("/api/runs/%s/chat", runID), nil)
}

// ReplyToChat continues a run's agent chat and returns the run that does.
func (c *Client) ReplyToChat(ctx context.Context, runID, message string) (*model.Run, error) {
	return doJSONAs[model.Run](ctx, c, http.MethodPost, fmt.Sprintf("/api/runs/%s/reply?via=ui", runID),
		map[string]string{"message": message})
}

// AnswerChat allows or refuses the call a run's agent asks about, and returns
// the run that goes on.
func (c *Client) AnswerChat(ctx context.Context, runID, blockID string, answer model.ChatAnswer) (*model.Run, error) {
	return doJSONAs[model.Run](ctx, c, http.MethodPost, fmt.Sprintf("/api/runs/%s/answer?via=ui", runID),
		map[string]string{"blockId": blockID, "answer": string(answer)})
}

// StreamChat delivers a run's chat blocks: all of them so far, then each again
// as it changes. The channel closes when the run ends or ctx does.
func (c *Client) StreamChat(ctx context.Context, runID string) (<-chan model.ChatBlock, error) {
	resp, err := c.doSSE(ctx, fmt.Sprintf("/api/runs/%s/chat/stream", runID))
	if err != nil {
		return nil, err
	}
	events := make(chan RunStreamEvent, 32)
	go simpleSSELoop(ctx, resp.Body, events)

	ch := make(chan model.ChatBlock)
	go func() {
		defer close(ch)
		for ev := range events {
			var block model.ChatBlock
			if ev.Type != "block" || json.Unmarshal(ev.Data, &block) != nil {
				continue
			}
			select {
			case ch <- block:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch, nil
}
