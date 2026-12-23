// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"context"
	"encoding/base64"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/procstat"
)

const (
	// usagePollInterval is how often a follow looks for new buckets before the
	// run has any; afterwards it waits one bucket.
	usagePollInterval = 2 * time.Second
	// chunkFrameOverhead is a generous estimate of one usage chunk's JSON
	// framing beyond its data.
	chunkFrameOverhead = 128
)

// usageSubscription is one usage:subscribe: it sends a run's CPU and memory
// history from byte offset of chunk on, each byte once.
type usageSubscription struct {
	sess    *session
	replyTo string
	runID   string
	chunk   int
	offset  int
}

// streamUsage serves usage:subscribe. The history only ever grows at its end,
// so a live follow is the same read again, from where the last one stopped.
func (s *session) streamUsage(ctx context.Context, id string, req protocol.UsageSubscribe) (any, error) {
	if s.client.deps.UsageChunks == nil {
		return nil, newError(protocol.ErrorCodeUnsupported, "this daemon keeps no usage history")
	}
	if req.Chunk < 0 || req.Offset < 0 {
		return nil, newError(protocol.ErrorCodeInvalid, "chunk and offset can't be negative")
	}
	run, err := s.client.lookupRun(ctx, req.ExecutionID)
	if err != nil {
		return nil, err
	}
	ctx, done, err := s.track(ctx, id)
	if err != nil {
		return nil, err
	}
	defer done()

	finished, stop := events.RunEnded(s.client.deps.EventBus, run.ID)
	defer stop()
	// Read before the history: a run that ended has all of it stored.
	ended := s.client.runEnded(ctx, run)

	sub := &usageSubscription{sess: s, replyTo: id, runID: run.ID, chunk: req.Chunk, offset: req.Offset}
	for {
		wait, err := sub.sendNew(ctx)
		switch {
		case ctx.Err() != nil:
			return sub.end(protocol.UsageSubscribeStopCancelled), nil
		case err != nil:
			return nil, err
		case ended:
			return sub.end(protocol.UsageSubscribeStopDone), nil
		case !req.Follow:
			return sub.end(protocol.UsageSubscribeStopCaughtUp), nil
		}
		select {
		case <-ctx.Done():
			return sub.end(protocol.UsageSubscribeStopCancelled), nil
		case <-finished:
			ended = true
		case <-time.After(wait):
		}
	}
}

// sendNew sends what the history gained past the cursor, and returns how long
// its newest buckets are.
func (sub *usageSubscription) sendNew(ctx context.Context) (wait time.Duration, err error) {
	chunks, err := sub.sess.client.deps.UsageChunks(ctx, sub.runID)
	if err != nil {
		return 0, err
	}
	wait = usagePollInterval
	if n := len(chunks); n > 0 {
		if interval, ok := procstat.Interval(chunks[n-1]); ok {
			wait = interval
		}
	}
	var batch []protocol.UsageChunk
	size := 0
	for _, c := range chunks {
		next, ok := sub.take(c)
		if !ok {
			continue
		}
		nextSize := len(next.Data) + chunkFrameOverhead
		if len(batch) > 0 && size+nextSize > sub.sess.params.maxFrameBytes/2 {
			if err := sub.send(batch); err != nil {
				return 0, err
			}
			batch, size = nil, 0
		}
		batch, size = append(batch, next), size+nextSize
	}
	if len(batch) == 0 {
		return wait, nil
	}
	return wait, sub.send(batch)
}

// take returns the part of c past the cursor and moves the cursor behind it.
func (sub *usageSubscription) take(c model.UsageChunk) (out protocol.UsageChunk, ok bool) {
	from := 0
	if c.Seq == sub.chunk {
		from = sub.offset
	}
	if c.Seq < sub.chunk || from >= len(c.Data) {
		return out, false
	}
	sub.chunk, sub.offset = c.Seq, len(c.Data)
	return protocol.UsageChunk{
		Chunk:   c.Seq,
		StartAt: c.StartMs,
		Offset:  from,
		Data:    base64.StdEncoding.EncodeToString(c.Data[from:]),
	}, true
}

func (sub *usageSubscription) send(chunks []protocol.UsageChunk) error {
	return sub.sess.send(typeUsageChunks, "", sub.replyTo, protocol.UsageChunks{Chunks: chunks})
}

func (sub *usageSubscription) end(stopped protocol.UsageSubscribeStop) protocol.UsageSubscribeResult {
	return protocol.UsageSubscribeResult{Chunk: sub.chunk, Offset: sub.offset, Stopped: stopped}
}
