package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Passkey is a WebAuthn credential of an admin.
type Passkey struct {
	ID             int64
	AdminID        int64
	CredentialID   []byte
	PublicKey      []byte
	Algorithm      int64
	RPID           string
	SignCount      uint32
	Transports     []string
	BackupEligible bool
	BackedUp       bool
	Name           string
}

// PasskeyInfo is a passkey as listed in the admin UI (no key material).
type PasskeyInfo struct {
	ID             int64      `json:"id"`
	Name           string     `json:"name"`
	RPID           string     `json:"rp_id"`
	Transports     []string   `json:"transports"`
	BackupEligible bool       `json:"backup_eligible"`
	BackedUp       bool       `json:"backed_up"`
	CreatedAt      time.Time  `json:"created_at"`
	LastUsedAt     *time.Time `json:"last_used_at,omitempty"`
}

// AdminUserHandle returns the admin's WebAuthn user handle, generating it on
// first use.
func (s *Store) AdminUserHandle(ctx context.Context, adminID int64) ([]byte, error) {
	h := make([]byte, 32)
	if _, err := rand.Read(h); err != nil {
		return nil, err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE admins SET webauthn_user_id = ? WHERE id = ? AND webauthn_user_id IS NULL`,
		h, adminID); err != nil {
		return nil, err
	}
	var out []byte
	err := s.db.QueryRowContext(ctx, `SELECT webauthn_user_id FROM admins WHERE id = ?`, adminID).Scan(&out)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return out, err
}

// CreatePasskey stores a passkey. A duplicate credential ID returns ErrConflict.
func (s *Store) CreatePasskey(ctx context.Context, p *Passkey) (int64, error) {
	tr, err := json.Marshal(p.Transports)
	if err != nil {
		return 0, err
	}
	if p.Transports == nil {
		tr = []byte("[]")
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO admin_passkeys(admin_id, credential_id, public_key, algorithm, rp_id,
		sign_count, transports, backup_eligible, backed_up, name, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.AdminID, p.CredentialID, p.PublicKey, p.Algorithm, p.RPID, int64(p.SignCount), string(tr),
		boolInt(p.BackupEligible), boolInt(p.BackedUp), p.Name, time.Now().UnixMilli())
	if err != nil {
		return 0, classify(err)
	}
	return res.LastInsertId()
}

// ListPasskeys returns an admin's passkeys ordered by id.
func (s *Store) ListPasskeys(ctx context.Context, adminID int64) ([]PasskeyInfo, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, rp_id, transports, backup_eligible, backed_up, created_at, last_used_at
		FROM admin_passkeys WHERE admin_id = ? ORDER BY id`, adminID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PasskeyInfo{}
	for rows.Next() {
		var p PasskeyInfo
		var tr string
		var be, bu int
		var created int64
		var used sql.NullInt64
		if err := rows.Scan(&p.ID, &p.Name, &p.RPID, &tr, &be, &bu, &created, &used); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(tr), &p.Transports)
		if p.Transports == nil {
			p.Transports = []string{}
		}
		p.BackupEligible, p.BackedUp = be != 0, bu != 0
		p.CreatedAt = time.UnixMilli(created).UTC()
		if used.Valid {
			t := time.UnixMilli(used.Int64).UTC()
			p.LastUsedAt = &t
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// PasskeyCredentialIDs returns the credential IDs of an admin's passkeys.
func (s *Store) PasskeyCredentialIDs(ctx context.Context, adminID int64) ([][]byte, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT credential_id FROM admin_passkeys WHERE admin_id = ? ORDER BY id`, adminID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][]byte
	for rows.Next() {
		var id []byte
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// PasskeyLogin is a passkey with its owner, loaded to verify a login.
type PasskeyLogin struct {
	Passkey
	Username   string
	UserHandle []byte
}

// GetPasskeyByCredentialID loads a passkey and its admin by credential ID.
func (s *Store) GetPasskeyByCredentialID(ctx context.Context, credID []byte) (*PasskeyLogin, error) {
	var p PasskeyLogin
	var sc int64
	err := s.db.QueryRowContext(ctx, `SELECT p.id, p.admin_id, p.credential_id, p.public_key, p.algorithm, p.rp_id,
		p.sign_count, p.name, a.username, a.webauthn_user_id
		FROM admin_passkeys p JOIN admins a ON a.id = p.admin_id WHERE p.credential_id = ?`, credID).
		Scan(&p.ID, &p.AdminID, &p.CredentialID, &p.PublicKey, &p.Algorithm, &p.RPID, &sc, &p.Name, &p.Username, &p.UserHandle)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	p.SignCount = uint32(sc)
	return &p, nil
}

// UsePasskey records a successful login with a passkey. It fails with
// ErrConflict when the stored signature counter moved meanwhile (a concurrent
// login with the same credential).
func (s *Store) UsePasskey(ctx context.Context, id int64, oldCount, newCount uint32, backedUp bool) error {
	res, err := s.db.ExecContext(ctx, `UPDATE admin_passkeys SET sign_count = ?, backed_up = ?, last_used_at = ?
		WHERE id = ? AND sign_count = ?`, int64(newCount), boolInt(backedUp), time.Now().UnixMilli(), id, int64(oldCount))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrConflict
	}
	return nil
}

// DeletePasskey removes one of an admin's passkeys and returns its name.
func (s *Store) DeletePasskey(ctx context.Context, adminID, id int64) (string, error) {
	var name string
	err := s.db.QueryRowContext(ctx, `DELETE FROM admin_passkeys WHERE id = ? AND admin_id = ? RETURNING name`, id, adminID).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return name, err
}

// DeleteAdminPasskeys removes every passkey of an admin and revokes the
// admin's sessions. It returns the number of passkeys removed.
func (s *Store) DeleteAdminPasskeys(ctx context.Context, adminID int64) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM admin_passkeys WHERE admin_id = ?`, adminID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if _, err := tx.ExecContext(ctx, `DELETE FROM admin_sessions WHERE admin_id = ?`, adminID); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}
