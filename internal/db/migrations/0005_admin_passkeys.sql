-- Passkeys (WebAuthn credentials) for admin login.

-- WebAuthn user handle: random bytes, generated on first passkey registration.
ALTER TABLE admins ADD COLUMN webauthn_user_id BLOB;

CREATE TABLE admin_passkeys (
    id              INTEGER PRIMARY KEY,
    admin_id        INTEGER NOT NULL REFERENCES admins(id) ON DELETE CASCADE,
    credential_id   BLOB    NOT NULL UNIQUE,
    public_key      BLOB    NOT NULL,          -- SubjectPublicKeyInfo DER
    algorithm       INTEGER NOT NULL,          -- COSE algorithm (-7, -8, -257)
    rp_id           TEXT    NOT NULL,
    sign_count      INTEGER NOT NULL DEFAULT 0,
    transports      TEXT    NOT NULL DEFAULT '[]', -- JSON array
    backup_eligible INTEGER NOT NULL DEFAULT 0,
    backed_up       INTEGER NOT NULL DEFAULT 0,
    name            TEXT    NOT NULL,
    created_at      INTEGER NOT NULL,
    last_used_at    INTEGER
);
CREATE INDEX admin_passkeys_admin_id ON admin_passkeys(admin_id);
