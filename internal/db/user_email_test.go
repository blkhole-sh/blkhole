package db

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattn/go-sqlite3"
	"github.com/pressly/goose/v3"
)

func TestUserEmailMigration(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "upgrade.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	goose.SetBaseFS(migrations)
	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, "migrations", 3); err != nil {
		t.Fatal(err)
	}
	const raw = "\u00a0MÜLLER@Example.COM\t"
	if _, err := db.Exec(`INSERT INTO user (id, name, email, password_hash) VALUES
		(1, 'One', ?, 'hash1'), (2, 'Two', 'müller@example.com', 'hash2');`, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO device (name, os, hash, user_id) VALUES ('phone', 'ios', 'key', 2)`); err != nil {
		t.Fatal(err)
	}
	if err := Init(db); err == nil || !strings.Contains(err.Error(), "1 and 2") {
		t.Fatalf("migration error = %v, want conflicting account IDs", err)
	}
	if version, err := goose.GetDBVersion(db); err != nil || version != 3 {
		t.Fatalf("failed migration version = %d, %v; want 3", version, err)
	}
	assertAccountCount := func(query string, args ...any) {
		t.Helper()
		var count int
		if err := db.QueryRow(query, args...).Scan(&count); err != nil || count != 1 {
			t.Fatalf("%s: count = %d, %v; want 1", query, count, err)
		}
	}
	assertAccountCount(`SELECT COUNT(*) FROM user WHERE id=1 AND name='One' AND email=? AND password_hash='hash1'`, raw)
	assertAccountCount(`SELECT COUNT(*) FROM user JOIN device ON user.id=device.user_id WHERE user.id=2 AND user.email='müller@example.com' AND password_hash='hash2' AND device.hash='key'`)
	assertAccountCount(`SELECT COUNT(*) FROM pragma_index_list('user') WHERE name='idx_user_email' AND "unique"=0`)

	// Retry after the operator resolves the conflict, without deleting either account.
	if _, err := db.Exec(`UPDATE user SET email=' TWO@Example.COM ' WHERE id=2`); err != nil {
		t.Fatal(err)
	}
	if err := Init(db); err != nil {
		t.Fatal(err)
	}
	assertAccountCount(`SELECT COUNT(*) FROM user WHERE id=1 AND email='müller@example.com' AND timezone='UTC'`)
	assertAccountCount(`SELECT COUNT(*) FROM user WHERE id=2 AND email='two@example.com'`)
	for _, stmt := range []string{
		`INSERT INTO user (name,email,password_hash) VALUES ('new',' TWO@example.com ','hash')`,
		`UPDATE user SET email='TWO@example.com' WHERE id=1`,
	} {
		_, err := db.Exec(stmt)
		var constraint sqlite3.Error
		if !errors.As(err, &constraint) || constraint.ExtendedCode != sqlite3.ErrConstraintUnique {
			t.Fatalf("%s: got %v, want unique constraint", stmt, err)
		}
	}
	if err := goose.DownTo(db, "migrations", 3); err != nil {
		t.Fatal(err)
	}
	assertAccountCount(`SELECT COUNT(*) FROM pragma_index_list('user') WHERE name='idx_user_email' AND "unique"=0`)
	assertRelationCount(t, db, "user", 2)
	assertRelationCount(t, db, "device", 1)
}
