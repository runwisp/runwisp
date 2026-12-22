-- SPDX-FileCopyrightText: PoppyCake, s.r.o.
-- SPDX-License-Identifier: GPL-3.0-or-later

-- Agent chats. chat_id is the ID of the run that started the chat, set on every
-- run an agent worked in; agent_session is the agent CLI's own session ID, which
-- resumes it; message is the operator's text on a reply run; waiting_since is set
-- while the agent waits for a person's answer. All NULL for runs without an agent
-- and for older rows.
ALTER TABLE runs ADD COLUMN chat_id TEXT;
ALTER TABLE runs ADD COLUMN agent_session TEXT;
ALTER TABLE runs ADD COLUMN message TEXT;
ALTER TABLE runs ADD COLUMN waiting_since DATETIME;
CREATE INDEX idx_runs_chat ON runs (chat_id, id) WHERE chat_id IS NOT NULL;
