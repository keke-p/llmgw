-- Per-alias: when a target's provider is at its concurrency limit, try the
-- next target at once instead of queueing (the last target still queues).
ALTER TABLE aliases ADD COLUMN fallback_on_queue INTEGER; -- NULL = inherit (off)
