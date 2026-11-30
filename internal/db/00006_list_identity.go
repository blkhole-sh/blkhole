package db

import (
	"context"
	"database/sql"

	"github.com/pressly/goose/v3"
)

func init() {
	goose.AddMigrationContext(
		func(ctx context.Context, tx *sql.Tx) error { return rebuildListIdentity(ctx, tx, " AUTOINCREMENT") },
		func(ctx context.Context, tx *sql.Tx) error { return rebuildListIdentity(ctx, tx, "") },
	)
}

// SQLite cannot change an INTEGER PRIMARY KEY in place. DROP TABLE cascades
// to both link tables, so save and restore their rows in the goose transaction.
func rebuildListIdentity(ctx context.Context, tx *sql.Tx, increment string) error {
	return execStatements(ctx, tx, []string{
		`CREATE TEMP TABLE saved_list_rules AS SELECT list_id, rule_id FROM list_rule`,
		`CREATE TEMP TABLE saved_list_schedules AS SELECT list_id, schedule_id FROM list_schedule`,
		`CREATE TABLE list_new (
     id INTEGER PRIMARY KEY` + increment + `,
     name TEXT NOT NULL,
     description TEXT,
     source TEXT,
     user_id INTEGER NOT NULL REFERENCES user (id) ON DELETE CASCADE,
     count INTEGER NOT NULL DEFAULT 0,
     is_default INTEGER NOT NULL DEFAULT 0,
     UNIQUE(name, user_id)
  )`,
		`INSERT INTO list_new (id,name,description,source,user_id,count,is_default)
     SELECT id,name,description,source,user_id,count,is_default FROM list`,
		`DELETE FROM list_rule`,
		`DELETE FROM list_schedule`,
		`DROP TABLE list`,
		`ALTER TABLE list_new RENAME TO list`,
		`CREATE INDEX idx_list_user_id ON list(user_id)`,
		`INSERT INTO list_rule (list_id,rule_id) SELECT list_id,rule_id FROM saved_list_rules`,
		`INSERT INTO list_schedule (list_id,schedule_id) SELECT list_id,schedule_id FROM saved_list_schedules`,
		`DROP TABLE saved_list_rules`,
		`DROP TABLE saved_list_schedules`,
	})
}
