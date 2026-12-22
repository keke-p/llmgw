-- The client's session (the x-opencode-session header), to find the requests of one conversation.
ALTER TABLE request_logs ADD COLUMN session_id TEXT;
CREATE INDEX request_logs_session ON request_logs(session_id, created_at) WHERE session_id IS NOT NULL;
