-- An alias target is either an upstream (provider_id + upstream_model) or
-- another alias (target_alias_id), which is expanded into that alias's targets
-- at request time. SQLite cannot relax NOT NULL in place, so the table is
-- rebuilt. An alias referenced by another alias cannot be deleted (RESTRICT).
CREATE TABLE alias_targets_new (
    id              INTEGER PRIMARY KEY,
    alias_id        INTEGER NOT NULL REFERENCES aliases(id) ON DELETE CASCADE,
    provider_id     INTEGER REFERENCES providers(id) ON DELETE RESTRICT,
    upstream_model  TEXT    NOT NULL DEFAULT '',
    target_alias_id INTEGER REFERENCES aliases(id) ON DELETE RESTRICT,
    priority        INTEGER NOT NULL DEFAULT 0, -- lower value is tried first
    CHECK ((provider_id IS NULL) <> (target_alias_id IS NULL))
);
INSERT INTO alias_targets_new(id, alias_id, provider_id, upstream_model, priority)
    SELECT id, alias_id, provider_id, upstream_model, priority FROM alias_targets;
DROP TABLE alias_targets;
ALTER TABLE alias_targets_new RENAME TO alias_targets;
CREATE INDEX alias_targets_alias ON alias_targets(alias_id, priority);
CREATE INDEX alias_targets_provider ON alias_targets(provider_id);
CREATE INDEX alias_targets_target_alias ON alias_targets(target_alias_id);
