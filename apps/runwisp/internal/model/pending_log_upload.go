// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package model

// PendingLogUpload is a station execution whose log still has to be archived. The
// row goes once it is uploaded or declined, and is retried after every reconnect,
// so a crash or an unreachable station never loses the log.
type PendingLogUpload struct {
	ExecutionID string
	InsertedAt  int64
}
