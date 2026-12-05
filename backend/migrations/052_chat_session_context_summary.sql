ALTER TABLE chat_sessions
    ADD COLUMN IF NOT EXISTS context_summary TEXT NOT NULL DEFAULT '';

ALTER TABLE chat_sessions
    ADD COLUMN IF NOT EXISTS context_summary_until_message_id UUID REFERENCES chat_messages(id) ON DELETE SET NULL;

ALTER TABLE chat_sessions
    ADD COLUMN IF NOT EXISTS context_summary_updated_at TIMESTAMPTZ;
