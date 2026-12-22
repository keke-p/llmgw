-- Per-provider request adjustments for OpenAI-compatible upstreams (off by default).

-- Send max_completion_tokens as max_tokens.
ALTER TABLE providers ADD COLUMN use_max_tokens INTEGER NOT NULL DEFAULT 0;
-- Add an empty reasoning_content to assistant messages that have none.
ALTER TABLE providers ADD COLUMN fill_reasoning_content INTEGER NOT NULL DEFAULT 0;
