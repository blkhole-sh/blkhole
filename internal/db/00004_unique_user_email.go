package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/pressly/goose/v3"
)

func init() {
	goose.AddMigrationContext(upUniqueUserEmail, downUniqueUserEmail)
}

func upUniqueUserEmail(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT id, email FROM user ORDER BY id`)
	if err != nil {
		return err
	}
	defer rows.Close()

	// SQLite's lower/trim only handle ASCII case and spaces. Use the same
	// Unicode normalization as registration before installing the SQL index.
	seen := make(map[string]int)
	changed := make(map[int]string)
	for rows.Next() {
		var id int
		var email string
		if err := rows.Scan(&id, &email); err != nil {
			return err
		}
		normalized := strings.ToLower(strings.TrimSpace(email))
		if other, ok := seen[normalized]; ok {
			return fmt.Errorf("accounts %d and %d have the same normalized email; assign distinct addresses before retrying migration", other, id)
		}
		seen[normalized] = id
		if normalized != email {
			changed[id] = normalized
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for id, email := range changed {
		if _, err := tx.ExecContext(ctx, `UPDATE user SET email=? WHERE id=?`, email, id); err != nil {
			return err
		}
	}
	return execStatements(ctx, tx, []string{
		`DROP INDEX IF EXISTS idx_user_email`,
		`CREATE UNIQUE INDEX idx_user_email ON user(trim(email) COLLATE NOCASE)`,
	})
}

func downUniqueUserEmail(ctx context.Context, tx *sql.Tx) error {
	return execStatements(ctx, tx, []string{
		`DROP INDEX idx_user_email`,
		`CREATE INDEX idx_user_email ON user(email)`,
	})
}
