// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package notify

import "context"

// Channel delivers events; filtering is the Router's job.
type Channel interface {
	// ID is the notifier id from the config.
	ID() string

	// Execute sends ev. It must return promptly when ctx is done.
	Execute(ctx context.Context, ev *Event) error

	Close(ctx context.Context) error
}
