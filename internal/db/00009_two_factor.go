package db

import (
	"context"
	"database/sql"
	"errors"

	"github.com/pressly/goose/v3"
)

func init() { goose.AddMigrationContext(upTwoFactor, downTwoFactor) }

func upTwoFactor(ctx context.Context, tx *sql.Tx) error {
	return execStatements(ctx, tx, []string{
		`ALTER TABLE user ADD COLUMN two_factor_version INTEGER NOT NULL DEFAULT 0`,
		`CREATE TABLE user_two_factor (
			user_id INTEGER PRIMARY KEY REFERENCES user(id) ON DELETE CASCADE,
			sealed_secret BLOB NOT NULL CHECK(typeof(sealed_secret)='blob' AND length(sealed_secret)>0),
			pending_until INTEGER,
			last_step INTEGER NOT NULL DEFAULT -1 CHECK(last_step>=-1)
		)`,
		`CREATE TABLE two_factor_recovery (
			user_id INTEGER NOT NULL REFERENCES user_two_factor(user_id) ON DELETE CASCADE,
			digest BLOB NOT NULL CHECK(typeof(digest)='blob' AND length(digest)=32),
			PRIMARY KEY(user_id, digest)
		)`,
		`CREATE TABLE two_factor_attempt (
			user_id INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
			attempted_at INTEGER NOT NULL
		)`,
		`CREATE INDEX two_factor_attempt_user_time ON two_factor_attempt(user_id, attempted_at)`,
		// A seed obtained under the old password must not be confirmed under new credentials.
		`CREATE TRIGGER clear_pending_factor_on_password_change AFTER UPDATE OF password_hash ON user
		 WHEN OLD.password_hash <> NEW.password_hash BEGIN
			DELETE FROM user_two_factor WHERE user_id=NEW.id AND pending_until IS NOT NULL;
		 END`,
	})
}

func downTwoFactor(ctx context.Context, tx *sql.Tx) error {
	var enabled bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM user_two_factor WHERE pending_until IS NULL)`).Scan(&enabled); err != nil {
		return err
	}
	if enabled {
		return errors.New("disable enrolled two-factor accounts before downgrading")
	}
	return execStatements(ctx, tx, []string{
		`DROP TRIGGER clear_pending_factor_on_password_change`,
		`DROP TABLE two_factor_attempt`, `DROP TABLE two_factor_recovery`, `DROP TABLE user_two_factor`,
		`ALTER TABLE user DROP COLUMN two_factor_version`,
	})
}
