// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// A writer queued behind a slow write (the shutdown goodbye) gives up with its
// context instead of waiting out the other write's timeout.
func TestChannelWrite_WaitHonoursContext(t *testing.T) {
	c := &channel{writeMu: make(chan struct{}, 1)}
	c.writeMu <- struct{}{} // another write in flight

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	assert.ErrorIs(t, c.Write(ctx, []byte("bye")), context.DeadlineExceeded)
}
