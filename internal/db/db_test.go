package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestOpenAndMigrate(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sub", "test.db")

	d, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	v, err := SchemaVersion(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	ms, _ := loadMigrations()
	if v != ms[len(ms)-1].version {
		t.Errorf("schema version = %d, want %d", v, ms[len(ms)-1].version)
	}

	var fk int
	if err := d.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Errorf("foreign_keys = %d, err = %v", fk, err)
	}
	for _, tbl := range []string{"admins", "providers", "aliases", "alias_targets", "virtual_keys", "request_logs", "audit_logs", "settings"} {
		var n int
		if err := d.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+tbl).Scan(&n); err != nil {
			t.Errorf("table %s: %v", tbl, err)
		}
	}
	d.Close()

	// Re-opening must be idempotent.
	d, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var count int
	if err := d.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != len(ms) {
		t.Errorf("schema_migrations rows = %d, want %d", count, len(ms))
	}
}

func TestForeignKeyRestrict(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, filepath.Join(t.TempDir(), "fk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := d.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	mustExec(`INSERT INTO providers(id, name, type, base_url, created_at, updated_at) VALUES (1, 'p', 'ollama', 'http://x', 0, 0)`)
	mustExec(`INSERT INTO aliases(id, name, created_at, updated_at) VALUES (1, 'a', 0, 0)`)
	mustExec(`INSERT INTO alias_targets(alias_id, provider_id, upstream_model) VALUES (1, 1, 'm')`)
	if _, err := d.ExecContext(ctx, `DELETE FROM providers WHERE id = 1`); err == nil {
		t.Error("deleting a provider referenced by a target should fail")
	}
	mustExec(`DELETE FROM aliases WHERE id = 1`)
	var n int
	d.QueryRowContext(ctx, `SELECT COUNT(*) FROM alias_targets`).Scan(&n)
	if n != 0 {
		t.Errorf("targets should cascade, got %d", n)
	}
}

// Migration 0003 rebuilds alias_targets; existing upstream targets must survive.
func TestMigrateAliasTargetsKeepsRows(t *testing.T) {
	ctx := context.Background()
	d, err := sql.Open("sqlite", dsn(filepath.Join(t.TempDir(), "m.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	ms, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		if m.version < 3 {
			if err := applyMigration(ctx, d, m); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, q := range []string{
		`INSERT INTO providers(id, name, type, base_url, created_at, updated_at) VALUES (1, 'p', 'ollama', 'http://x', 0, 0)`,
		`INSERT INTO aliases(id, name, created_at, updated_at) VALUES (1, 'a', 0, 0)`,
		`INSERT INTO alias_targets(id, alias_id, provider_id, upstream_model, priority) VALUES (7, 1, 1, 'm', 2)`,
	} {
		if _, err := d.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := Migrate(ctx, d); err != nil {
		t.Fatal(err)
	}
	var id, pid, prio int
	var model string
	if err := d.QueryRowContext(ctx, `SELECT id, provider_id, upstream_model, priority FROM alias_targets WHERE target_alias_id IS NULL`).
		Scan(&id, &pid, &model, &prio); err != nil || id != 7 || pid != 1 || model != "m" || prio != 2 {
		t.Errorf("row = %d %d %q %d, %v", id, pid, model, prio, err)
	}
	// Deleting a provider in use is still refused; an alias referenced by another alias too.
	if _, err := d.ExecContext(ctx, `DELETE FROM providers WHERE id = 1`); err == nil {
		t.Error("provider in use was deleted")
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO aliases(id, name, created_at, updated_at) VALUES (2, 'b', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO alias_targets(alias_id, target_alias_id) VALUES (2, 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `DELETE FROM aliases WHERE id = 1`); err == nil {
		t.Error("referenced alias was deleted")
	}
	// A target must be exactly one of provider or alias.
	if _, err := d.ExecContext(ctx, `INSERT INTO alias_targets(alias_id) VALUES (2)`); err == nil {
		t.Error("target without provider or alias accepted")
	}
}
