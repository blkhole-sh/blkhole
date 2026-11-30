package repos

import (
	"database/sql"

	"github.com/blkhole-sh/blkhole/internal/model"
)

// ListEntry is a parsed rule before its domain has a database ID.
type ListEntry struct {
	Domain  string
	Allowed bool
}

// ReplaceRules commits the list metadata, shared rules, list-specific links and
// count together. Only this list's links are removed, never the shared rules.
func (lr *listRepo) ReplaceRules(l *model.List, entries []ListEntry, patch model.ListMetadataPatch) error {
	tx, err := lr.db.BeginTx(lr.ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	id := l.ID
	name, description := l.Name, l.Description
	if id == 0 {
		err = tx.QueryRow(`INSERT INTO list (name, description, source, user_id, is_default) VALUES (?, ?, ?, ?, ?) RETURNING id`, l.Name, l.Description, l.Source, l.UserID, l.IsDefault).Scan(&id)
	} else {
		err = tx.QueryRow(`UPDATE list SET name=COALESCE(?, name), description=COALESCE(?, description), source=?
      WHERE id=? AND user_id=? RETURNING name, COALESCE(description,'')`, patch.Name, patch.Description, l.Source, id, l.UserID).Scan(&name, &description)
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM list_rule WHERE list_id=?`, id); err != nil {
		return err
	}
	if len(entries) > 0 {
		if err := insertListEntries(tx, id, entries); err != nil {
			return err
		}
	}
	var count int
	if err := tx.QueryRow(`UPDATE list SET count=(SELECT COUNT(*) FROM list_rule WHERE list_id=?1) WHERE id=?1 RETURNING count`, id).Scan(&count); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	l.Name, l.Description = name, description
	l.ID, l.Count, l.RuleCount, l.Rules = id, count, count, nil
	return nil
}

func insertListEntries(tx *sql.Tx, id int, entries []ListEntry) error {
	if _, err := tx.Exec(`CREATE TEMP TABLE import_entries (domain TEXT, allowed INTEGER, PRIMARY KEY(domain, allowed)) WITHOUT ROWID`); err != nil {
		return err
	}
	stmt, err := tx.Prepare(`INSERT INTO import_entries VALUES (?, ?) ON CONFLICT DO NOTHING`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, e := range entries {
		if _, err := stmt.Exec(e.Domain, e.Allowed); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT INTO domain (name) SELECT domain FROM import_entries WHERE true ON CONFLICT(name) DO NOTHING`); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO rule (domain_id, allowed)
		SELECT d.id, e.allowed FROM import_entries e JOIN domain d ON d.name=e.domain
		WHERE NOT EXISTS (SELECT 1 FROM rule r WHERE r.domain_id=d.id AND r.allowed=e.allowed)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO list_rule (list_id, rule_id)
		SELECT ?, r.id FROM import_entries e JOIN domain d ON d.name=e.domain JOIN rule r ON r.domain_id=d.id AND r.allowed=e.allowed`, id); err != nil {
		return err
	}
	_, err = tx.Exec(`DROP TABLE import_entries`)
	return err
}
